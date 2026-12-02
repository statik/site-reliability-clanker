package setup

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// PlanSummary counts what one plan of the home stack does, as OpenTofu counts it: a
// replacement is one to add and one to destroy.
type PlanSummary struct {
	Title   string `json:"title"`
	Add     int    `json:"add"`
	Change  int    `json:"change"`
	Destroy int    `json:"destroy"`
}

func (p PlanSummary) String() string {
	return fmt.Sprintf("The plan of the home stack (%s): %d to add, %d to change, %d to "+
		"destroy.", p.Title, p.Add, p.Change, p.Destroy)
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
	untaggedTypes = []string{"aws_acm_certificate_validation", "aws_iam_role_policy",
		"aws_kms_alias", "aws_route53_record", "random_password", "tls_private_key"}
)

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
type priorResource struct {
	ID      string            `json:"id"`
	TagsAll map[string]string `json:"tags_all"`
	Tags    map[string]string `json:"tags"`
	Tag     []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"tag"`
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
	summary := PlanSummary{Title: title}
	var plan struct {
		Changes []plannedChange `json:"resource_changes"`
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		return summary, fmt.Errorf("read the plan of the home stack (%s): %w", title, err)
	}
	refused := []string{}
	for _, change := range plan.Changes {
		if change.Mode != "managed" {
			continue
		}
		reason, err := countChange(&summary, change, env)
		if err != nil {
			return summary, err
		}
		if reason != "" {
			refused = append(refused, reason)
		}
		if reason := databaseLoss(change, title); reason != "" {
			refused = append(refused, reason)
		}
	}
	if len(refused) > 0 {
		return summary, fmt.Errorf("the installer refused the plan of the home stack (%s), "+
			"and nothing of it was applied: %s. The installer changes only resources that "+
			"this environment created, which carry the tag %s=%s", title,
			strings.Join(refused, "; "), planTagKey, env)
	}
	return summary, nil
}

// databaseLoss returns why the guard refuses a change of the database outside the removal,
// or "": a replacement or a deletion would lose all state of the control plane.
func databaseLoss(change plannedChange, title string) string {
	if title == removalTitle || change.Type != "aws_db_instance" {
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
func countChange(summary *PlanSummary, change plannedChange, env string) (string, error) {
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
	return ownership(change, env, effect.verb)
}

// ownership returns why the guard refuses to change a resource that the state knows, or ""
// when the resource carries the tag of the environment.
func ownership(change plannedChange, env, verb string) (string, error) {
	if slices.Contains(untaggedTypes, change.Type) {
		return "", nil
	}
	var prior priorResource
	if err := json.Unmarshal(change.Change.Before, &prior); err != nil {
		return "", fmt.Errorf("read the state of %s in the plan: %w", change.Address, err)
	}
	name := change.Address
	if prior.ID != "" {
		name += " (" + prior.ID + ")"
	}
	value, found, known := prior.tag(change.Type)
	switch {
	case !known:
		return fmt.Sprintf("it would %s %s, a resource of the type %s, for which the guard "+
			"does not know where the tag is", verb, name, change.Type), nil
	case !found:
		return fmt.Sprintf("it would %s %s, which does not carry the tag %s", verb, name,
			planTagKey), nil
	case value != env:
		return fmt.Sprintf("it would %s %s, which carries %s=%s", verb, name, planTagKey,
			value), nil
	}
	return "", nil
}

// tag returns the value of the tag of the environment in the state of a resource, whether
// the resource has it, and whether the guard knows where a resource of the type keeps it.
func (prior priorResource) tag(kind string) (value string, found, known bool) {
	switch {
	case slices.Contains(taggedTypes, kind):
		value, found = prior.TagsAll[planTagKey]
		if !found {
			value, found = prior.Tags[planTagKey]
		}
		return value, found, true
	case slices.Contains(tagBlockTypes, kind):
		for _, tag := range prior.Tag {
			if tag.Key == planTagKey {
				return tag.Value, true, true
			}
		}
		return "", false, true
	}
	return "", false, false
}
