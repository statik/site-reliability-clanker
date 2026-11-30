package setup

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// leftoverQuery is one list of the account that must be empty after the removal.
type leftoverQuery struct {
	what string
	args []string
}

// leftoverQueries are the lists of the README of the home stack: the parts that the tag of
// the environment does not find, and the parts outside the state.
func (r *installRun) leftoverQueries() []leftoverQuery {
	env := r.in.Env
	name := "clanker-" + env
	tag := "Name=tag:" + planTagKey + ",Values=" + env
	queries := []leftoverQuery{
		{"IAM roles", []string{"iam", "list-roles", "--query",
			"Roles[?starts_with(RoleName, '" + name + "-')].RoleName"}},
		{"IAM policies", []string{"iam", "list-policies", "--scope", "Local", "--query",
			"Policies[?starts_with(PolicyName, '" + name + "-')].PolicyName"}},
		{"instance profiles", []string{"iam", "list-instance-profiles", "--query",
			"InstanceProfiles[?starts_with(InstanceProfileName, '" + name +
				"-')].InstanceProfileName"}},
		{"log groups", []string{"logs", "describe-log-groups", "--log-group-name-prefix",
			"/clanker/" + env + "/", "--query", "logGroups[].logGroupName"}},
		{"parameters", []string{"ssm", "get-parameters-by-path", "--path",
			parameterPath(env), "--recursive", "--query", "Parameters[].Name"}},
		{"repositories", []string{"ecr", "describe-repositories", "--query",
			"repositories[?starts_with(repositoryName, '" + name + "/')].repositoryName"}},
		{"key aliases", []string{"kms", "list-aliases", "--query",
			"Aliases[?AliasName=='alias/" + name + "-settings'].AliasName"}},
		{"log groups of EKS", []string{"logs", "describe-log-groups",
			"--log-group-name-prefix", "/aws/eks/" + name + "/", "--query",
			"logGroups[].logGroupName"}},
		{"machine images", []string{"ec2", "describe-images", "--owners", "self",
			"--filters", tag, "--query", "Images[].ImageId"}},
		// ops names an image clanker-<env>-<release> and gives its snapshot that tag Name.
		// A build that stopped before the installer tagged them leaves only the name.
		{"machine images by name", []string{"ec2", "describe-images", "--owners", "self",
			"--filters", "Name=name,Values=" + name + "-*", "--query", "Images[].ImageId"}},
		{"snapshots", []string{"ec2", "describe-snapshots", "--owner-ids", "self",
			"--filters", tag, "--query", "Snapshots[].SnapshotId"}},
		{"snapshots by name", []string{"ec2", "describe-snapshots", "--owner-ids", "self",
			"--filters", "Name=tag:Name,Values=" + name + "-*", "--query",
			"Snapshots[].SnapshotId"}},
		{"active task definitions", []string{"ecs", "list-task-definitions",
			"--family-prefix", name + "-", "--query", "taskDefinitionArns"}},
		{"inactive task definitions", []string{"ecs", "list-task-definitions",
			"--family-prefix", name + "-", "--status", "INACTIVE", "--query",
			"taskDefinitionArns"}},
	}
	if networkIDPattern.MatchString(r.vars.Network) {
		queries = append(queries, clusterLeftovers(r.vars.Network, name)...)
	}
	if r.vars.ZoneID != "" {
		queries = append(queries, leftoverQuery{"records of the zone", []string{"route53",
			"list-resource-record-sets", "--hosted-zone-id", r.vars.ZoneID, "--query",
			"ResourceRecordSets[?contains(Name, 'src-" + env + ".') || contains(Name, 'src-" +
				env + "-idp.')].Name"}})
	}
	return queries
}

// clusterLeftovers are the lists of what EKS, its VPC CNI and the service controller of
// the cluster leave in the network outside the state of a layer: security groups and
// network interfaces that they tag for the cluster, and the interfaces of the control plane,
// which EKS names after the cluster.
func clusterLeftovers(network, cluster string) []leftoverQuery {
	vpc := "Name=vpc-id,Values=" + network
	groups := "SecurityGroups[].GroupId"
	interfaces := "NetworkInterfaces[].NetworkInterfaceId"
	return []leftoverQuery{
		{"security groups of the cluster", []string{"ec2", "describe-security-groups",
			"--filters", vpc, "Name=tag-key,Values=kubernetes.io/cluster/" + cluster,
			"--query", groups}},
		{"security groups of EKS", []string{"ec2", "describe-security-groups", "--filters",
			vpc, "Name=tag:aws:eks:cluster-name,Values=" + cluster, "--query", groups}},
		{"network interfaces of the cluster", []string{"ec2", "describe-network-interfaces",
			"--filters", vpc, "Name=tag-key,Values=kubernetes.io/cluster/" + cluster,
			"--query", interfaces}},
		{"network interfaces of the VPC CNI", []string{"ec2", "describe-network-interfaces",
			"--filters", vpc, "Name=tag:cluster.k8s.amazonaws.com/name,Values=" + cluster,
			"--query", interfaces}},
		{"network interfaces of EKS", []string{"ec2", "describe-network-interfaces",
			"--filters", vpc, "Name=description,Values=Amazon EKS " + cluster, "--query",
			interfaces}},
	}
}

// prove lists what is left with the name or the tag of the environment, prints each part,
// and fails when one is left. A key that waits for its deletion and a task definition that
// is being deleted are not left.
func (r *installRun) prove(ctx context.Context) error {
	left, err := r.listedLeft(ctx)
	if err != nil {
		return err
	}
	tagged, err := r.taggedLeft(ctx)
	if err != nil {
		return err
	}
	left = append(left, tagged...)
	onPaths, err := r.iamLeft(ctx)
	if err != nil {
		return err
	}
	left = append(left, onPaths...)
	buckets, err := r.bucketsLeft(ctx)
	if err != nil {
		return err
	}
	left = append(left, buckets...)
	slices.Sort(left)
	left = slices.Compact(left)
	for _, item := range left {
		r.log("Left: %s", item)
	}
	if len(left) > 0 {
		return fmt.Errorf("%d parts are left: %s. The tagging API can lag behind a delete by "+
			"some minutes: run the removal again to check again", len(left),
			strings.Join(left, "; "))
	}
	r.log("Nothing is left: no resource with the tag %s=%s; no role or policy of the "+
		"environment under the paths of S.R.C.; no log group, parameter, repository, key "+
		"alias, image, snapshot, task definition, record or bucket with the name of the "+
		"environment; and no security group or network interface of its cluster in %s.",
		planTagKey, r.in.Env, r.vars.Network)
	return nil
}

// listedLeft runs the lists of leftoverQueries.
func (r *installRun) listedLeft(ctx context.Context) ([]string, error) {
	left := []string{}
	for _, query := range r.leftoverQueries() {
		var found []string
		if err := r.aws.query(ctx, r.aws.Region, &found, query.args...); err != nil {
			return nil, fmt.Errorf("list the %s: %w", query.what, err)
		}
		for _, item := range found {
			left = append(left, query.what+": "+item)
		}
	}
	return left, nil
}

// bucketsLeft lists the buckets of 00-bootstrap that exist.
func (r *installRun) bucketsLeft(ctx context.Context) ([]string, error) {
	left := []string{}
	for _, bucket := range []string{"state", "evidence"} {
		name := "clanker-" + r.in.Env + "-" + bucket + "-" + r.account
		_, err := r.aws.cli(ctx, "s3api", "head-bucket", "--bucket", name)
		if err == nil {
			left = append(left, "bucket: "+name)
		} else if !strings.Contains(stderrOf(err), "(404)") {
			return nil, fmt.Errorf("check the bucket %s: %w", name, err)
		}
	}
	return left, nil
}

// sourcePaths are the IAM paths of the roles and the policies of S.R.C.: the agent roles
// and the workload roles that the agents make. Other environments share them.
var sourcePaths = []string{"/clanker/", "/clanker-workload/"}

// iamKind is a kind of IAM resource that the proof lists under the paths of S.R.C.
type iamKind struct {
	what string
	// list is the command and the query that give the name and the key of each one; tags
	// and key read its tags.
	list []string
	tags string
	key  string
}

var iamKinds = []iamKind{
	{"IAM role", []string{"list-roles", "--query", "Roles[].[RoleName, RoleName]"},
		"list-role-tags", "--role-name"},
	{"IAM policy", []string{"list-policies", "--scope", "Local", "--query",
		"Policies[].[PolicyName, Arn]"}, "list-policy-tags", "--policy-arn"},
}

// iamLeft lists the roles and the policies under the paths of S.R.C. whose name lacks the
// prefix of the environment and that carry its tag. The lists of leftoverQueries find the
// names with the prefix, on every path. The tagging API does not find IAM.
func (r *installRun) iamLeft(ctx context.Context) ([]string, error) {
	left := []string{}
	for _, kind := range iamKinds {
		for _, path := range sourcePaths {
			found, err := r.iamOnPath(ctx, kind, path)
			if err != nil {
				return nil, err
			}
			left = append(left, found...)
		}
	}
	return left, nil
}

// iamOnPath lists the resources of one kind under one path that carry the tag of the
// environment and whose name lacks its prefix.
func (r *installRun) iamOnPath(ctx context.Context, kind iamKind, path string) ([]string,
	error) {
	var found [][2]string
	args := append([]string{"iam", kind.list[0], "--path-prefix", path}, kind.list[1:]...)
	if err := r.aws.query(ctx, r.aws.Region, &found, args...); err != nil {
		return nil, fmt.Errorf("list each %s under %s: %w", kind.what, path, err)
	}
	left := []string{}
	for _, item := range found {
		if strings.HasPrefix(item[0], "clanker-"+r.in.Env+"-") {
			continue
		}
		var tag *string
		if err := r.aws.query(ctx, r.aws.Region, &tag, "iam", kind.tags, kind.key, item[1],
			"--query", "Tags[?Key=='"+planTagKey+"'].Value | [0]"); err != nil {
			return nil, fmt.Errorf("read the tags of the %s %s: %w", kind.what, item[0], err)
		}
		if tag != nil && *tag == r.in.Env {
			left = append(left, kind.what+" under "+path+" with the tag: "+item[0])
		}
	}
	return left, nil
}

// taggedLeft lists the resources that the tagging API finds with the tag of the
// environment.
func (r *installRun) taggedLeft(ctx context.Context) ([]string, error) {
	var arns []string
	if err := r.aws.query(ctx, r.aws.Region, &arns, "resourcegroupstaggingapi",
		"get-resources", "--tag-filters", "Key="+planTagKey+",Values="+r.in.Env, "--query",
		"ResourceTagMappingList[].ResourceARN"); err != nil {
		return nil, fmt.Errorf("list the resources with the tag %s=%s: %w", planTagKey,
			r.in.Env, err)
	}
	left := []string{}
	for _, arn := range arns {
		gone, err := r.goingAway(ctx, arn)
		if err != nil {
			return nil, err
		}
		if !gone {
			left = append(left, "tagged: "+arn)
		}
	}
	return left, nil
}

// goingAway reports whether a tagged resource waits for its deletion: a KMS key in its
// waiting period, a task definition that ECS deletes, an ECS cluster or service that is
// deleted, or an instance that is terminated, which EC2 shows for about an hour.
func (r *installRun) goingAway(ctx context.Context, arn string) (bool, error) {
	var state string
	switch {
	case strings.Contains(arn, ":ecs:") && (strings.Contains(arn, ":cluster/") ||
		strings.Contains(arn, ":service/")):
		return r.ecsGoingAway(ctx, arn)
	case strings.Contains(arn, ":ec2:") && strings.Contains(arn, ":instance/"):
		var states []string
		if err := r.aws.query(ctx, r.aws.Region, &states, "ec2", "describe-instances",
			"--instance-ids", arn[strings.LastIndex(arn, "/")+1:], "--query",
			"Reservations[].Instances[].State.Name"); err != nil {
			return false, fmt.Errorf("read the state of the instance %s: %w", arn, err)
		}
		return len(states) == 1 && states[0] == "terminated", nil
	case strings.Contains(arn, ":kms:") && strings.Contains(arn, ":key/"):
		if err := r.aws.query(ctx, r.aws.Region, &state, "kms", "describe-key", "--key-id",
			arn, "--query", "KeyMetadata.KeyState"); err != nil {
			return false, fmt.Errorf("read the state of the key %s: %w", arn, err)
		}
		return state == "PendingDeletion", nil
	case strings.Contains(arn, ":task-definition/"):
		err := r.aws.query(ctx, r.aws.Region, &state, "ecs", "describe-task-definition",
			"--task-definition", arn, "--query", "taskDefinition.status")
		if err != nil && strings.Contains(stderrOf(err), "ClientException") {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read the state of %s: %w", arn, err)
		}
		return state == "DELETE_IN_PROGRESS", nil
	}
	return false, nil
}

// ecsGoingAway reports whether an ECS cluster or service is deleted. ECS keeps a deleted
// cluster discoverable as INACTIVE for some time, and a deleted service drains and then is
// INACTIVE. One that ECS does not describe at all is gone.
func (r *installRun) ecsGoingAway(ctx context.Context, arn string) (bool, error) {
	var states []string
	var err error
	if _, service, found := strings.Cut(arn, ":service/"); found {
		cluster, _, _ := strings.Cut(service, "/")
		err = r.aws.query(ctx, r.aws.Region, &states, "ecs", "describe-services", "--cluster",
			cluster, "--services", arn, "--query", "services[].status")
	} else {
		err = r.aws.query(ctx, r.aws.Region, &states, "ecs", "describe-clusters",
			"--clusters", arn, "--query", "clusters[].status")
	}
	if err != nil {
		return false, fmt.Errorf("read the state of %s: %w", arn, err)
	}
	if len(states) == 0 {
		return true, nil
	}
	switch states[0] {
	case "INACTIVE", "DEPROVISIONING", "DRAINING":
		return true, nil
	}
	return false, nil
}
