package setup

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// The resource types of the layers of an environment on AWS (platform/stacks/aws, with the
// modules that they use), by how the guard knows that a resource is of the environment.
// TestEveryTypeOfTheLayersIsKnownToTheGuard keeps the lists complete.
//
// The guard takes no resource without a tag on trust: the agents of the core write the
// states of the layers 10 to 50, and an approved plan could have imported a resource of
// another owner. 00-bootstrap gets the same rules.
var (
	// layerTaggedTypes carry the tag in tags_all: each layer has clanker_env in the default
	// tags of its provider.
	layerTaggedTypes = []string{"aws_db_instance", "aws_db_subnet_group", "aws_ebs_volume",
		"aws_efs_file_system", "aws_eip", "aws_eks_access_entry", "aws_eks_addon",
		"aws_eks_cluster", "aws_eks_node_group", "aws_iam_instance_profile", "aws_iam_policy",
		"aws_iam_role", "aws_instance", "aws_internet_gateway", "aws_launch_template",
		"aws_nat_gateway", "aws_route_table", "aws_s3_bucket", "aws_security_group",
		"aws_ssm_document", "aws_ssm_parameter", "aws_subnet", "aws_vpc",
		"aws_vpc_security_group_egress_rule", "aws_vpc_security_group_ingress_rule"}
	// layerParts carry no tag. Each names, in an attribute of its state, the ID of the
	// resource that it belongs to, which carries the tag and is in the same plan.
	layerParts = map[string]partOf{
		"aws_efs_mount_target":              {field: "file_system_id", owner: "aws_efs_file_system"},
		"aws_eks_access_policy_association": {field: "cluster_name", owner: "aws_eks_cluster"},
		"aws_iam_role_policy":               {field: "role", owner: "aws_iam_role"},
		"aws_iam_role_policy_attachment":    {field: "role", owner: "aws_iam_role"},
		"aws_route_table_association":       {field: "route_table_id", owner: "aws_route_table"},
		"aws_s3_bucket_policy":              {field: "bucket", owner: "aws_s3_bucket"},
		"aws_s3_bucket_public_access_block": {field: "bucket", owner: "aws_s3_bucket"},
		"aws_s3_bucket_server_side_encryption_configuration": {field: "bucket",
			owner: "aws_s3_bucket"},
		"aws_s3_bucket_versioning": {field: "bucket", owner: "aws_s3_bucket"},
		"aws_volume_attachment":    {field: "volume_id", owner: "aws_ebs_volume"},
	}
	// layerNamedTypes carry no tag and belong to no resource of the plan. Each is of the
	// environment by an attribute that starts with a name of the environment, where %s
	// stands for the environment. 40-platform names the record of the host names of the
	// packs *.<app_domain>, and app_domain is src-<env>.<zone>.
	layerNamedTypes = map[string]namedBy{
		"aws_route53_record": {field: "name", prefix: "*.src-%s."},
	}
	// layerOutsideTypes have no object in the account. The resources of Kubernetes and Helm
	// are in the cluster of the environment, which each layer reaches by its name
	// clanker-<env>, so they are of the environment.
	layerOutsideTypes = []string{"helm_release", "random_password", "terraform_data"}
)

// layerRules guard the plans of the layers on AWS.
var layerRules = planRules{mark: "tag", tagged: layerTaggedTypes, parts: layerParts,
	named: layerNamedTypes,
	outside: func(kind string) bool {
		return strings.HasPrefix(kind, "kubernetes_") || slices.Contains(layerOutsideTypes, kind)
	}}

// namedBy is the attribute of the state that names a resource, and the start of the name
// of a resource of the environment, with %s for the environment.
type namedBy struct {
	field, prefix string
	// base compares the last part of a path, such as the email in
	// projects/<project>/serviceAccounts/<email>.
	base bool
	// underscores writes the environment with underscores, as the ID of a custom role has it.
	underscores bool
	// home is the start of the names of the home of the control plane, with %s for the
	// environment. A layer never changes the home, although its names start with prefix.
	home string
}

// namedOwnership returns why the guard refuses to change a resource whose name is not of
// the environment, or "". Route 53 writes * as \052.
func namedOwnership(change plannedChange, by namedBy, env, verb string) (string, error) {
	name, err := stringAttribute(change, by.field)
	if err != nil {
		return "", err
	}
	compared := strings.ToLower(strings.Replace(name, `\052`, "*", 1))
	if by.base {
		compared = path.Base(compared)
	}
	form := strings.ToLower(env)
	if by.underscores {
		form = strings.ReplaceAll(form, "-", "_")
	}
	want := fmt.Sprintf(by.prefix, form)
	if by.home != "" && strings.HasPrefix(compared, fmt.Sprintf(by.home, form)) {
		return fmt.Sprintf("it would %s %s (%s), which is a part of the home of the control "+
			"plane, not of a layer", verb, change.Address, name), nil
	}
	if strings.HasPrefix(compared, want) {
		return "", nil
	}
	return fmt.Sprintf("it would %s %s (%s), whose %s does not start with %s", verb,
		change.Address, name, by.field, want), nil
}

// stringAttribute returns an attribute of the state of a resource before the change, or ""
// when the state has none.
func stringAttribute(change plannedChange, field string) (string, error) {
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal(change.Change.Before, &attributes); err != nil {
		return "", fmt.Errorf("read the state of %s in the plan: %w", change.Address, err)
	}
	var value string
	if raw, found := attributes[field]; found {
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", fmt.Errorf("read %s of %s in the plan: %w", field, change.Address, err)
		}
	}
	return value, nil
}

// GuardLayerPlan reads a plan of a layer of an environment on AWS in the JSON of `tofu show
// -json` and counts what it does. It refuses the plan when it imports a resource, or when it
// updates, replaces or deletes a resource that does not carry the tag clanker_env=<env> and
// does not belong to one in the plan that carries it. The installer applies 00-bootstrap and
// destroys the layers with the person's session, where no permission boundary of S.R.C.
// applies, so the plan is the last place that keeps it to the resources of the environment.
// title names the plan: "apply" or "removal".
func GuardLayerPlan(data []byte, env, layer, title string) (PlanSummary, error) {
	return checkPlan(data, env, "layer "+layer, title, layerRules)
}

// planOwners holds the state of each resource in a plan that a part can belong to, by type
// and ID.
type planOwners map[string]map[string]priorResource

// ownersOf reads the state of each resource of a plan whose type owns a part of rules, by
// its ID and by the last part of its ID: a part of a resource of Google Cloud can name it
// by its name or by its path, such as a node pool its cluster.
func ownersOf(changes []plannedChange, rules planRules) (planOwners, error) {
	kinds := map[string]bool{}
	for _, part := range rules.parts {
		kinds[part.owner] = true
	}
	owners := planOwners{}
	for _, change := range changes {
		if change.Mode != "managed" || !kinds[change.Type] || isNull(change.Change.Before) {
			continue
		}
		var prior priorResource
		if err := json.Unmarshal(change.Change.Before, &prior); err != nil {
			return nil, fmt.Errorf("read the state of %s in the plan: %w", change.Address, err)
		}
		if owners[change.Type] == nil {
			owners[change.Type] = map[string]priorResource{}
		}
		owners[change.Type][prior.ID] = prior
		owners[change.Type][path.Base(prior.ID)] = prior
	}
	return owners, nil
}

func isNull(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// check returns why the guard refuses to change a part, or "" when the resource that it
// belongs to is in the plan and carries the tag or the label (mark) of the environment.
func (owners planOwners) check(change plannedChange, part partOf, env, verb, mark string) (
	string, error) {
	id, err := stringAttribute(change, part.field)
	if err != nil {
		return "", err
	}
	owner, found := owners[part.owner][id]
	if !found {
		owner, found = owners[part.owner][path.Base(id)]
	}
	if id == "" || !found {
		return fmt.Sprintf("it would %s %s, which belongs to the %s %q, and the plan holds no "+
			"%s with that ID", verb, change.Address, part.owner, id, part.owner), nil
	}
	value, tagged := owner.envMark()
	switch {
	case !tagged:
		return fmt.Sprintf("it would %s %s, which belongs to the %s %s, which does not "+
			"carry the %s %s", verb, change.Address, part.owner, id, mark, planTagKey), nil
	case value != env:
		return fmt.Sprintf("it would %s %s, which belongs to the %s %s, which carries %s=%s",
			verb, change.Address, part.owner, id, planTagKey, value), nil
	}
	return "", nil
}

// envMark returns the tag or the label of the environment of an owner of parts, and
// whether it has one.
func (prior priorResource) envMark() (string, bool) {
	for _, marks := range []map[string]string{prior.TagsAll, prior.tagsMap(), prior.EffectiveLabels} {
		if value, found := marks[planTagKey]; found {
			return value, true
		}
	}
	return "", false
}
