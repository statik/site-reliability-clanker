package setup

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// PlanSummary counts what one plan of a stack does, as OpenTofu counts it: a replacement is
// one to add and one to destroy.
type PlanSummary struct {
	Title   string `json:"title"`
	Add     int    `json:"add"`
	Change  int    `json:"change"`
	Destroy int    `json:"destroy"`
}

func (p PlanSummary) String() string { return p.Describe("the home stack") }

// Describe says what the plan of stack does, for example of "layer 00-bootstrap".
func (p PlanSummary) Describe(stack string) string {
	return fmt.Sprintf("The plan of %s (%s): %d to add, %d to change, %d to destroy.", stack,
		p.Title, p.Add, p.Change, p.Destroy)
}

// The resource types of the home stack, by where they keep the tag of the environment.
// TestEveryTypeOfTheHomeStackIsKnownToTheGuard keeps the lists complete. The guard refuses
// to change a resource of a type that is in no list.
var (
	// taggedTypes carry the tag in tags_all, which holds the default tags of the provider.
	taggedTypes = []string{"aws_acm_certificate", "aws_cloudwatch_log_group",
		"aws_cloudwatch_metric_alarm", "aws_db_instance", "aws_db_parameter_group",
		"aws_db_subnet_group", "aws_ecr_repository", "aws_ecs_cluster",
		"aws_ecs_service", "aws_ecs_task_definition", "aws_iam_instance_profile",
		"aws_iam_role", "aws_kms_key", "aws_launch_template", "aws_lb", "aws_lb_listener",
		"aws_lb_listener_rule", "aws_lb_target_group", "aws_security_group",
		"aws_ssm_parameter", "aws_vpc_security_group_egress_rule",
		"aws_vpc_security_group_ingress_rule"}
	// tagBlockTypes carry the tag in tag blocks: the provider gives them no default tags.
	tagBlockTypes = []string{"aws_autoscaling_group"}
	// untaggedTypes carry no tag. A resource of one of them is in the state only because
	// this environment created it: the guard refuses every import.
	untaggedTypes = []string{"aws_acm_certificate_validation", "aws_ecr_lifecycle_policy",
		"aws_iam_role_policy", "aws_kms_alias", "aws_route53_record", "random_password",
		"tls_private_key"}
)

// homeRules guard the home stack. Only the person applies it, from a state on this machine.
var homeRules = planRules{mark: "tag", tagged: taggedTypes, tagBlocks: tagBlockTypes,
	trusted: untaggedTypes, database: []string{"aws_db_instance"}}

// The resource types of the home stack on Google Cloud, by where they keep the label of the
// environment. TestEveryTypeOfTheGCPHomeStackIsKnownToTheGuard keeps the lists complete.
var (
	// gcpHomeLabeledTypes carry the label in effective_labels: the default labels of the
	// provider and any other label of the resource in Google Cloud.
	gcpHomeLabeledTypes = []string{"google_artifact_registry_repository",
		"google_certificate_manager_certificate", "google_certificate_manager_dns_authorization",
		"google_cloud_run_v2_job", "google_compute_address", "google_compute_disk",
		"google_compute_forwarding_rule", "google_compute_instance",
		"google_compute_region_instance_template", "google_dns_managed_zone",
		"google_secret_manager_secret", "google_storage_bucket"}
	// gcpHomeUserLabeledTypes carry the label in settings.user_labels.
	gcpHomeUserLabeledTypes = []string{"google_sql_database_instance"}
	// gcpHomeUnlabeledTypes have no labels. A resource of one of them is in the state only
	// because this environment created it: the guard refuses every import.
	gcpHomeUnlabeledTypes = []string{"google_artifact_registry_repository_iam_member",
		"google_cloud_run_v2_job_iam_member", "google_compute_firewall",
		"google_compute_instance_group", "google_compute_instance_group_manager",
		"google_compute_region_backend_service", "google_compute_region_health_check",
		"google_compute_region_ssl_policy", "google_compute_region_target_https_proxy",
		"google_compute_region_url_map",
		"google_compute_router", "google_compute_router_nat", "google_compute_subnetwork",
		"google_dns_record_set", "google_project_iam_custom_role", "google_project_iam_member",
		"google_project_service",
		"google_secret_manager_secret_iam_member", "google_secret_manager_secret_version",
		"google_service_account", "google_sql_database", "google_sql_user", "random_password",
		"tls_private_key"}
)

// gcpHomeRules guard the home stack on Google Cloud. The instance of Cloud SQL and its
// database hold the state of the control plane: a new one would be empty.
var gcpHomeRules = planRules{mark: "label", labeled: gcpHomeLabeledTypes,
	userLabeled: gcpHomeUserLabeledTypes, trusted: gcpHomeUnlabeledTypes,
	database: []string{"google_sql_database_instance", "google_sql_database"}}

// planRules say how the guard of a stack knows that a resource of a plan belongs to the
// environment. The guard refuses to change a resource of a type that is in no list.
type planRules struct {
	// mark names what carries the environment in the messages: a tag on AWS, a label on
	// Google Cloud.
	mark string
	// tagged carry the tag in tags_all, which holds the default tags of the provider.
	tagged []string
	// tagBlocks carry the tag in tag blocks: the provider gives them no default tags.
	tagBlocks []string
	// labeled carry the label in effective_labels, which holds the default labels of the
	// provider. userLabeled carry it in settings.user_labels, as Cloud SQL does.
	labeled, userLabeled []string
	// trusted carry no tag. A resource of one of them is in the state only because this
	// environment created it: only the person writes the state, and the guard refuses
	// every import.
	trusted []string
	// parts carry no tag. Each belongs to a resource of the same plan that carries it.
	parts map[string]partOf
	// named carry no tag and are of the environment by their name.
	named map[string]namedBy
	// kept carry no tag, and their state alone says whether the guard may change them.
	kept map[string]func(change plannedChange, verb string) (string, error)
	// outside have no object in the account, or are objects in the cluster of the
	// environment, which the layer reaches by the name of that cluster.
	outside func(kind string) bool
	// database are the types that hold the state of the control plane, which only the
	// removal may replace or delete.
	database []string
}

// partOf names the resource that a resource without a tag belongs to: the attribute of
// the state that holds its ID, and its type.
type partOf struct {
	field, owner string
}

// plannedChange is one entry of resource_changes in `tofu show -json` of a plan.
type plannedChange struct {
	Address string `json:"address"`
	Mode    string `json:"mode"`
	Type    string `json:"type"`
	Change  struct {
		Actions   []string        `json:"actions"`
		Before    json.RawMessage `json:"before"`
		Importing json.RawMessage `json:"importing"`
	} `json:"change"`
}

// priorResource is what the guard reads of the state of a resource before the change.
// Tags, Tag and Settings are read only for the types that keep the mark there: the same
// attribute has another form on another type. Tags is a map on AWS and a list of network
// tags on Google Cloud.
type priorResource struct {
	ID              string            `json:"id"`
	TagsAll         map[string]string `json:"tags_all"`
	Tags            json.RawMessage   `json:"tags"`
	Tag             json.RawMessage   `json:"tag"`
	EffectiveLabels map[string]string `json:"effective_labels"`
	Settings        json.RawMessage   `json:"settings"`
}

// tagsMap returns the tags of a resource whose tags are a map, or nil when they are not.
func (prior priorResource) tagsMap() map[string]string {
	var tags map[string]string
	if err := json.Unmarshal(prior.Tags, &tags); err != nil {
		return nil
	}
	return tags
}

// removalTitle names the plan of the removal, the only plan that may delete the database.
const removalTitle = "removal"

// guardPlan reads a plan of the home stack in the JSON of `tofu show -json`, counts what
// it does, and refuses it when it imports a resource, or when it updates, replaces or
// deletes a resource that does not carry the tag clanker_env=<env>. A plan other than the
// removal may not replace or delete the database: a new one would be empty. The person's
// session applies the home stack, and no permission boundary of S.R.C. limits it, so the
// plan is the last place that keeps the installer to what it created.
func guardPlan(data []byte, env, title string) (PlanSummary, error) {
	return checkPlan(data, env, "the home stack", title, homeRules)
}

// checkPlan counts a plan of stack and refuses it when it imports a resource, or when it
// updates, replaces or deletes a resource that rules do not find to be of the environment.
func checkPlan(data []byte, env, stack, title string, rules planRules) (PlanSummary, error) {
	summary := PlanSummary{Title: title}
	var plan struct {
		Changes []plannedChange `json:"resource_changes"`
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		return summary, fmt.Errorf("read the plan of %s (%s): %w", stack, title, err)
	}
	owners, err := ownersOf(plan.Changes, rules)
	if err != nil {
		return summary, err
	}
	refused := []string{}
	for _, change := range plan.Changes {
		if change.Mode != "managed" {
			continue
		}
		reason, err := countChange(&summary, change, env, rules, owners)
		if err != nil {
			return summary, err
		}
		if reason != "" {
			refused = append(refused, reason)
		}
		if reason := databaseLoss(change, title, rules); reason != "" {
			refused = append(refused, reason)
		}
	}
	if len(refused) > 0 {
		return summary, fmt.Errorf("the installer refused the plan of %s (%s), and nothing "+
			"of it was applied: %s. The installer changes only resources that this "+
			"environment created, which carry the %s %s=%s or belong to one that does",
			stack, title, strings.Join(refused, "; "), rules.mark, planTagKey, env)
	}
	return summary, nil
}

// databaseLoss returns why the guard refuses a change of the database outside the removal,
// or "": a replacement or a deletion would lose all state of the control plane.
func databaseLoss(change plannedChange, title string, rules planRules) string {
	if title == removalTitle || !slices.Contains(rules.database, change.Type) {
		return ""
	}
	verb := actionEffects[strings.Join(change.Change.Actions, ",")].verb
	if verb != "replace" && verb != "delete" {
		return ""
	}
	return fmt.Sprintf("it would %s the database %s, which holds all state of the control "+
		"plane. Only the removal deletes it", verb, change.Address)
}

// actionEffect is what one list of actions of a plan adds to the summary, and the verb of
// a change that the guard checks. An action that is not in actionEffects is refused.
type actionEffect struct {
	add, change, destroy int
	verb                 string
}

var actionEffects = map[string]actionEffect{
	"no-op":         {},
	"read":          {},
	"create":        {add: 1},
	"update":        {change: 1, verb: "update"},
	"delete":        {destroy: 1, verb: "delete"},
	"delete,create": {add: 1, destroy: 1, verb: "replace"},
	"create,delete": {add: 1, destroy: 1, verb: "replace"},
}

// countChange adds one change to the summary and returns why the guard refuses it, or "".
func countChange(summary *PlanSummary, change plannedChange, env string, rules planRules,
	owners planOwners) (string, error) {
	if len(change.Change.Importing) > 0 && string(change.Change.Importing) != "null" {
		var importing struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(change.Change.Importing, &importing); err != nil {
			return "", fmt.Errorf("read the import of %s in the plan: %w", change.Address, err)
		}
		return fmt.Sprintf("it imports %s (%s), a resource that this environment did not "+
			"create", change.Address, importing.ID), nil
	}
	effect, known := actionEffects[strings.Join(change.Change.Actions, ",")]
	if !known {
		return fmt.Sprintf("it would %s %s, an action that the guard does not know",
			strings.Join(change.Change.Actions, " and "), change.Address), nil
	}
	summary.Add += effect.add
	summary.Change += effect.change
	summary.Destroy += effect.destroy
	if effect.verb == "" {
		return "", nil
	}
	return ownership(change, env, effect.verb, rules, owners)
}

// ownership returns why the guard refuses to change a resource that the state knows, or ""
// when the resource is of the environment.
func ownership(change plannedChange, env, verb string, rules planRules,
	owners planOwners) (string, error) {
	if rules.passes(change.Type) {
		return "", nil
	}
	if keep, isKept := rules.kept[change.Type]; isKept {
		return keep(change, verb)
	}
	if part, isPart := rules.parts[change.Type]; isPart {
		return owners.check(change, part, env, verb, rules.mark)
	}
	if by, isNamed := rules.named[change.Type]; isNamed {
		return namedOwnership(change, by, env, verb)
	}
	return tagOwnership(change, env, verb, rules)
}

// passes says whether rules let every change of a resource of the type pass.
func (rules planRules) passes(kind string) bool {
	return slices.Contains(rules.trusted, kind) || (rules.outside != nil && rules.outside(kind))
}

// tagOwnership returns why the guard refuses to change a resource whose state does not
// carry the tag of the environment, or "".
func tagOwnership(change plannedChange, env, verb string, rules planRules) (string, error) {
	var prior priorResource
	if err := json.Unmarshal(change.Change.Before, &prior); err != nil {
		return "", fmt.Errorf("read the state of %s in the plan: %w", change.Address, err)
	}
	name := change.Address
	if prior.ID != "" {
		name += " (" + prior.ID + ")"
	}
	value, found, known := prior.tag(change.Type, rules)
	switch {
	case !known:
		return fmt.Sprintf("it would %s %s, a resource of the type %s, for which the guard "+
			"does not know where the %s is", verb, name, change.Type, rules.mark), nil
	case !found:
		return fmt.Sprintf("it would %s %s, which does not carry the %s %s", verb, name,
			rules.mark, planTagKey), nil
	case value != env:
		return fmt.Sprintf("it would %s %s, which carries %s=%s", verb, name, planTagKey,
			value), nil
	}
	return "", nil
}

// tag returns the value of the tag of the environment in the state of a resource, whether
// the resource has it, and whether the guard knows where a resource of the type keeps it.
func (prior priorResource) tag(kind string, rules planRules) (value string, found, known bool) {
	switch {
	case slices.Contains(rules.tagged, kind):
		value, found = prior.TagsAll[planTagKey]
		if !found {
			value, found = prior.tagsMap()[planTagKey]
		}
		return value, found, true
	case slices.Contains(rules.tagBlocks, kind):
		var blocks []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		if err := json.Unmarshal(prior.Tag, &blocks); err != nil {
			return "", false, true
		}
		for _, tag := range blocks {
			if tag.Key == planTagKey {
				return tag.Value, true, true
			}
		}
		return "", false, true
	case slices.Contains(rules.labeled, kind):
		value, found = prior.EffectiveLabels[planTagKey]
		return value, found, true
	case slices.Contains(rules.userLabeled, kind):
		value, found = prior.userLabel()
		return value, found, true
	}
	return "", false, false
}

// userLabel returns the label of the environment in settings.user_labels, where Cloud SQL
// keeps the labels of an instance, and whether the state has it.
func (prior priorResource) userLabel() (string, bool) {
	var settings []struct {
		UserLabels map[string]string `json:"user_labels"`
	}
	if err := json.Unmarshal(prior.Settings, &settings); err != nil || len(settings) != 1 {
		return "", false
	}
	value, found := settings[0].UserLabels[planTagKey]
	return value, found
}

// guardGCPPlan reads a plan of the home stack on Google Cloud as guardPlan reads one on
// AWS, with the labels of Google Cloud.
func guardGCPPlan(data []byte, env, title string) (PlanSummary, error) {
	return checkPlan(data, env, "the home stack", title, gcpHomeRules)
}
