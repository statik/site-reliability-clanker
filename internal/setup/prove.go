package setup

import (
	"context"
	"fmt"
	"slices"
	"strings"

	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// leftoverList is one list of the account that must be empty after the removal.
type leftoverList struct {
	what string
	list func(context.Context) ([]string, error)
}

// leftoverLists are the lists of the README of the home stack: the parts that the tag of
// the environment does not find, and the parts outside the state.
func (r *installRun) leftoverLists() []leftoverList {
	a, env := r.aws, r.in.Env
	name := "clanker-" + env
	tagged := ec2Filter("tag:"+planTagKey, env)
	lists := []leftoverList{
		{"IAM roles", func(ctx context.Context) ([]string, error) {
			return a.roleNames(ctx, name+"-")
		}},
		{"IAM policies", func(ctx context.Context) ([]string, error) {
			policies, err := a.policiesOnPath(ctx, "/")
			return withPrefix(policies, name+"-"), err
		}},
		{"instance profiles", func(ctx context.Context) ([]string, error) {
			return a.instanceProfileNames(ctx, name+"-")
		}},
		{"log groups", func(ctx context.Context) ([]string, error) {
			return a.logGroupNames(ctx, "/clanker/"+env+"/")
		}},
		{"parameters", func(ctx context.Context) ([]string, error) {
			return a.parameterNames(ctx, parameterPath(env))
		}},
		{"repositories", func(ctx context.Context) ([]string, error) {
			return a.repositoryNames(ctx, name+"/")
		}},
		{"key aliases", func(ctx context.Context) ([]string, error) {
			return a.aliasNames(ctx, "alias/"+name+"-settings")
		}},
		{"log groups of EKS", func(ctx context.Context) ([]string, error) {
			return a.logGroupNames(ctx, "/aws/eks/"+name+"/")
		}},
	}
	lists = append(lists, r.imageLeftovers(name, tagged)...)
	if networkIDPattern.MatchString(r.vars.Network) {
		lists = append(lists, clusterLeftovers(a, r.vars.Network, name)...)
	}
	if r.vars.ZoneID != "" {
		lists = append(lists, leftoverList{"records of the zone",
			func(ctx context.Context) ([]string, error) {
				return r.recordsLeft(ctx, env)
			}})
	}
	return lists
}

// imageLeftovers are the lists of the machine images, their snapshots and the task
// definitions of the environment.
func (r *installRun) imageLeftovers(name string, tagged ec2types.Filter) []leftoverList {
	a := r.aws
	return []leftoverList{
		{"machine images", func(ctx context.Context) ([]string, error) {
			return a.ownImageIDs(ctx, tagged)
		}},
		// ops names an image clanker-<env>-<release> and gives its snapshot that tag Name.
		// A build that stopped before the installer tagged them leaves only the name. An
		// image or a snapshot with the tag of another environment, such as <env>-eu, is not
		// listed.
		{"machine images by name", func(ctx context.Context) ([]string, error) {
			return a.ownImageIDs(ctx, ec2Filter("name", name+"-*"))
		}},
		{"snapshots", func(ctx context.Context) ([]string, error) {
			return a.ownSnapshotIDs(ctx, tagged)
		}},
		{"snapshots by name", func(ctx context.Context) ([]string, error) {
			return a.ownSnapshotIDs(ctx, ec2Filter("tag:Name", name+"-*"))
		}},
		{"active task definitions", func(ctx context.Context) ([]string, error) {
			return a.taskDefinitionARNs(ctx, name+"-", ecstypes.TaskDefinitionStatusActive)
		}},
		{"inactive task definitions", func(ctx context.Context) ([]string, error) {
			return a.taskDefinitionARNs(ctx, name+"-", ecstypes.TaskDefinitionStatusInactive)
		}},
	}
}

// recordsLeft lists the records of the zone with the names of the core and Keycloak.
func (r *installRun) recordsLeft(ctx context.Context, env string) ([]string, error) {
	names, err := r.aws.recordNames(ctx, r.vars.ZoneID)
	if err != nil {
		return nil, err
	}
	left := []string{}
	for _, name := range names {
		if strings.Contains(name, "src-"+env+".") || strings.Contains(name, "src-"+env+"-idp.") {
			left = append(left, name)
		}
	}
	return left, nil
}

// clusterLeftovers are the lists of what EKS, its VPC CNI and the service controller of
// the cluster leave in the network outside the state of a layer: security groups, network
// interfaces, load balancers and target groups that they tag for the cluster, and the
// interfaces of the control plane, which EKS names after the cluster.
func clusterLeftovers(a AWS, network, cluster string) []leftoverList {
	vpc := ec2Filter("vpc-id", network)
	owned := ec2Filter("tag-key", "kubernetes.io/cluster/"+cluster)
	return []leftoverList{
		{"load balancers and target groups of the cluster", func(ctx context.Context) (
			[]string, error) {
			return a.clusterBalancers(ctx, network, cluster)
		}},
		{"security groups of the cluster", func(ctx context.Context) ([]string, error) {
			return a.groupIDs(ctx, vpc, owned)
		}},
		{"security groups of EKS", func(ctx context.Context) ([]string, error) {
			return a.groupIDs(ctx, vpc, ec2Filter("tag:aws:eks:cluster-name", cluster))
		}},
		{"network interfaces of the cluster", func(ctx context.Context) ([]string, error) {
			return a.interfaceIDs(ctx, vpc, owned)
		}},
		{"network interfaces of the VPC CNI", func(ctx context.Context) ([]string, error) {
			return a.interfaceIDs(ctx, vpc, ec2Filter("tag:cluster.k8s.amazonaws.com/name",
				cluster))
		}},
		{"network interfaces of EKS", func(ctx context.Context) ([]string, error) {
			return a.interfaceIDs(ctx, vpc, ec2Filter("description", "Amazon EKS "+cluster))
		}},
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
		"environment; and no security group, network interface, load balancer or target "+
		"group of its cluster in %s.",
		planTagKey, r.in.Env, r.vars.Network)
	return nil
}

// listedLeft runs the lists of leftoverLists.
func (r *installRun) listedLeft(ctx context.Context) ([]string, error) {
	left := []string{}
	for _, list := range r.leftoverLists() {
		found, err := list.list(ctx)
		if err != nil {
			return nil, fmt.Errorf("list the %s: %w", list.what, err)
		}
		for _, item := range found {
			left = append(left, list.what+": "+item)
		}
	}
	return left, nil
}

// bucketsLeft lists the buckets of 00-bootstrap that exist.
func (r *installRun) bucketsLeft(ctx context.Context) ([]string, error) {
	left := []string{}
	for _, bucket := range []string{"state", "evidence"} {
		name := "clanker-" + r.in.Env + "-" + bucket + "-" + r.account
		_, err := r.aws.headBucket(ctx, name)
		if err == nil {
			left = append(left, "bucket: "+name)
		} else if httpStatus(err) != 404 {
			return nil, fmt.Errorf("check the bucket %s: %w", name, err)
		}
	}
	return left, nil
}

// sourcePaths are the IAM paths of the roles and the policies of S.R.C.: the agent roles
// and the workload roles that the agents make. Other environments share them.
var sourcePaths = []string{"/clanker/", "/clanker-workload/"}

// iamKind is a kind of IAM resource that the proof lists under the paths of S.R.C.: the
// list of a path, and the read of the tag of the environment on one of them.
type iamKind struct {
	what string
	list func(AWS, context.Context, string) ([]named, error)
	tag  func(AWS, context.Context, string) (string, error)
}

var iamKinds = []iamKind{
	{"IAM role", AWS.rolesOnPath, AWS.roleTag},
	{"IAM policy", AWS.policiesOnPath, AWS.policyTag},
}

// iamLeft lists the roles and the policies under the paths of S.R.C. whose name lacks the
// prefix of the environment and that carry its tag. The lists of leftoverLists find the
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
	found, err := kind.list(r.aws, ctx, path)
	if err != nil {
		return nil, fmt.Errorf("list each %s under %s: %w", kind.what, path, err)
	}
	left := []string{}
	for _, item := range found {
		if strings.HasPrefix(item.name, "clanker-"+r.in.Env+"-") {
			continue
		}
		tag, err := kind.tag(r.aws, ctx, item.key)
		if err != nil {
			return nil, fmt.Errorf("read the tags of the %s %s: %w", kind.what, item.name, err)
		}
		if tag == r.in.Env {
			left = append(left, kind.what+" under "+path+" with the tag: "+item.name)
		}
	}
	return left, nil
}

// taggedLeft lists the resources that the tagging API finds with the tag of the
// environment, except the final snapshot of the database that the person chose to keep.
func (r *installRun) taggedLeft(ctx context.Context) ([]string, error) {
	arns, err := r.aws.taggedARNs(ctx, r.in.Env)
	if err != nil {
		return nil, fmt.Errorf("list the resources with the tag %s=%s: %w", planTagKey,
			r.in.Env, err)
	}
	left := []string{}
	for _, arn := range arns {
		if r.record.FinalSnapshot != "" &&
			strings.HasSuffix(arn, ":snapshot:"+r.record.FinalSnapshot) {
			continue
		}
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
	switch {
	case isECSClusterOrService(arn):
		return r.ecsGoingAway(ctx, arn)
	case strings.Contains(arn, ":ec2:") && strings.Contains(arn, ":instance/"):
		return r.instanceGoingAway(ctx, arn)
	case strings.Contains(arn, ":kms:") && strings.Contains(arn, ":key/"):
		return r.keyGoingAway(ctx, arn)
	case strings.Contains(arn, ":task-definition/"):
		return r.taskDefinitionGoingAway(ctx, arn)
	}
	return false, nil
}

// isECSClusterOrService reports whether the ARN names an ECS cluster or an ECS service.
func isECSClusterOrService(arn string) bool {
	return strings.Contains(arn, ":ecs:") && (strings.Contains(arn, ":cluster/") ||
		strings.Contains(arn, ":service/"))
}

// instanceGoingAway reports whether an EC2 instance is terminated.
func (r *installRun) instanceGoingAway(ctx context.Context, arn string) (bool, error) {
	states, err := r.aws.instanceStates(ctx, []string{arn[strings.LastIndex(arn, "/")+1:]})
	if err != nil {
		return false, fmt.Errorf("read the state of the instance %s: %w", arn, err)
	}
	return len(states) == 1 && states[0].State == "terminated", nil
}

// keyGoingAway reports whether a KMS key is in its waiting period before deletion.
func (r *installRun) keyGoingAway(ctx context.Context, arn string) (bool, error) {
	state, err := r.aws.keyState(ctx, arn)
	if err != nil {
		return false, fmt.Errorf("read the state of the key %s: %w", arn, err)
	}
	return state == "PendingDeletion", nil
}

// taskDefinitionGoingAway reports whether ECS deletes a task definition. One that ECS no
// longer knows is gone.
func (r *installRun) taskDefinitionGoingAway(ctx context.Context, arn string) (bool, error) {
	status, err := r.aws.taskDefinitionStatus(ctx, arn)
	if apiCode(err) == "ClientException" {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the state of %s: %w", arn, err)
	}
	return status == "DELETE_IN_PROGRESS", nil
}

// ecsGoingAway reports whether an ECS cluster or service is deleted. ECS keeps a deleted
// cluster discoverable as INACTIVE for some time, and a deleted service drains and then is
// INACTIVE. One that ECS does not describe at all is gone.
func (r *installRun) ecsGoingAway(ctx context.Context, arn string) (bool, error) {
	states, err := r.aws.ecsStates(ctx, arn)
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
