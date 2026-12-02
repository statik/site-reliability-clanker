package awstest

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	logs "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

const testCluster = "arn:aws:ecs:us-west-2:111122223333:cluster/env"

func TestTheSDKStopsTheTasksAndDeletesTheTaskDefinitions(t *testing.T) {
	Start(t, &Account{Clusters: []string{testCluster},
		Tasks: []Task{{Cluster: testCluster, ARN: testCluster + "/task-1", Family: "env-runner"}},
		TaskDefinitions: []TaskDefinition{
			{ARN: "arn:aws:ecs:us-west-2:111122223333:task-definition/env-runner:1",
				Status: "INACTIVE"},
			{ARN: "arn:aws:ecs:us-west-2:111122223333:task-definition/env-runner:2"}}})
	ctx := context.Background()
	client := ecs.NewFromConfig(config("us-west-2"), func(o *ecs.Options) {
		o.BaseEndpoint = endpoint()
	})
	clusters, err := client.DescribeClusters(ctx, &ecs.DescribeClustersInput{
		Clusters: []string{"env", "gone"}})
	if err != nil || len(clusters.Clusters) != 1 || len(clusters.Failures) != 1 ||
		aws.ToString(clusters.Clusters[0].Status) != "ACTIVE" {
		t.Fatalf("clusters = %+v, %v", clusters, err)
	}
	tasks, err := client.ListTasks(ctx, &ecs.ListTasksInput{Cluster: aws.String("env"),
		Family: aws.String("env-runner")})
	if err != nil || len(tasks.TaskArns) != 1 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	if _, err := client.StopTask(ctx, &ecs.StopTaskInput{Cluster: aws.String("env"),
		Task: aws.String(tasks.TaskArns[0]), Reason: aws.String("removal")}); err != nil {
		t.Fatal(err)
	}
	running, err := client.ListTasks(ctx, &ecs.ListTasksInput{Cluster: aws.String("env"),
		DesiredStatus: ecstypes.DesiredStatusRunning})
	described, describeErr := client.DescribeTasks(ctx, &ecs.DescribeTasksInput{
		Cluster: aws.String("env"), Tasks: tasks.TaskArns})
	if err != nil || describeErr != nil || len(running.TaskArns) != 0 ||
		aws.ToString(described.Tasks[0].LastStatus) != "STOPPED" {
		t.Fatalf("running = %+v, described = %+v, %v, %v", running, described, err,
			describeErr)
	}
	inactive, err := client.ListTaskDefinitions(ctx, &ecs.ListTaskDefinitionsInput{
		FamilyPrefix: aws.String("env-"), Status: ecstypes.TaskDefinitionStatusInactive})
	if err != nil || len(inactive.TaskDefinitionArns) != 1 {
		t.Fatalf("inactive = %+v, %v", inactive, err)
	}
	deleted, err := client.DeleteTaskDefinitions(ctx, &ecs.DeleteTaskDefinitionsInput{
		TaskDefinitions: inactive.TaskDefinitionArns})
	if err != nil || len(deleted.TaskDefinitions) != 1 {
		t.Fatalf("deleted = %+v, %v", deleted, err)
	}
}

func TestTheSDKListsWhatAnEnvironmentLeaves(t *testing.T) {
	Start(t, &Account{
		Policies: []Policy{{Name: "env-boundary"}, {Name: "pods", Path: "/clanker-workload/",
			Tags: map[string]string{"clanker_env": "env"}}},
		InstanceProfiles: []string{"env-core"}, LogGroups: []string{"/clanker/env/runner",
			"/other"}, Aliases: []string{"alias/env-settings"},
		Parameters:   map[string]string{"/src/env/A": "1", "/src/env/deep/B": "2", "/x": "3"},
		Repositories: map[string][]RepositoryImage{"env/runner": nil},
		Keys:         map[string]string{"arn:aws:kms:us-west-2:1:key/k": "PendingDeletion"},
		Tagged: map[string]map[string]string{"arn:aws:rds:us-west-2:1:db:d": {
			"clanker_env": "env"}, "arn:aws:rds:us-west-2:1:db:o": {"clanker_env": "other"}}})
	ctx := context.Background()
	identity := iam.NewFromConfig(config("us-east-1"), func(o *iam.Options) {
		o.BaseEndpoint = endpoint()
	})
	policies, err := identity.ListPolicies(ctx, &iam.ListPoliciesInput{
		Scope: iamtypes.PolicyScopeTypeLocal, PathPrefix: aws.String("/clanker-workload/")})
	if err != nil || len(policies.Policies) != 1 {
		t.Fatalf("policies = %+v, %v", policies, err)
	}
	tags, err := identity.ListPolicyTags(ctx, &iam.ListPolicyTagsInput{
		PolicyArn: policies.Policies[0].Arn})
	profiles, profileErr := identity.ListInstanceProfiles(ctx, &iam.ListInstanceProfilesInput{})
	if err != nil || profileErr != nil || len(tags.Tags) != 1 ||
		len(profiles.InstanceProfiles) != 1 {
		t.Fatalf("tags = %+v, profiles = %+v, %v, %v", tags, profiles, err, profileErr)
	}
	groups, err := logs.NewFromConfig(config("us-west-2"), func(o *logs.Options) {
		o.BaseEndpoint = endpoint()
	}).DescribeLogGroups(ctx, &logs.DescribeLogGroupsInput{
		LogGroupNamePrefix: aws.String("/clanker/env/")})
	if err != nil || len(groups.LogGroups) != 1 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	parameters, err := ssm.NewFromConfig(config("us-west-2"), func(o *ssm.Options) {
		o.BaseEndpoint = endpoint()
	}).GetParametersByPath(ctx, &ssm.GetParametersByPathInput{Path: aws.String("/src/env"),
		Recursive: aws.Bool(true)})
	if err != nil || len(parameters.Parameters) != 2 {
		t.Fatalf("parameters = %+v, %v", parameters, err)
	}
	repositories, err := ecr.NewFromConfig(config("us-west-2"), func(o *ecr.Options) {
		o.BaseEndpoint = endpoint()
	}).DescribeRepositories(ctx, &ecr.DescribeRepositoriesInput{})
	if err != nil || aws.ToString(repositories.Repositories[0].RepositoryName) != "env/runner" {
		t.Fatalf("repositories = %+v, %v", repositories, err)
	}
	keys := kms.NewFromConfig(config("us-west-2"), func(o *kms.Options) {
		o.BaseEndpoint = endpoint()
	})
	key, err := keys.DescribeKey(ctx, &kms.DescribeKeyInput{
		KeyId: aws.String("arn:aws:kms:us-west-2:1:key/k")})
	aliases, aliasErr := keys.ListAliases(ctx, &kms.ListAliasesInput{})
	if err != nil || aliasErr != nil || string(key.KeyMetadata.KeyState) != "PendingDeletion" ||
		len(aliases.Aliases) != 1 {
		t.Fatalf("key = %+v, aliases = %+v, %v, %v", key, aliases, err, aliasErr)
	}
	resources, err := tagging.NewFromConfig(config("us-west-2"), func(o *tagging.Options) {
		o.BaseEndpoint = endpoint()
	}).GetResources(ctx, &tagging.GetResourcesInput{TagFilters: []taggingtypes.TagFilter{{
		Key: aws.String("clanker_env"), Values: []string{"env"}}}})
	if err != nil || len(resources.ResourceTagMappingList) != 1 ||
		aws.ToString(resources.ResourceTagMappingList[0].ResourceARN) !=
			"arn:aws:rds:us-west-2:1:db:d" {
		t.Fatalf("resources = %+v, %v", resources, err)
	}
}

func TestTheSDKFindsImagesSnapshotsAndObjectsAndStopsTheGroup(t *testing.T) {
	Start(t, &Account{
		Images: []Image{{ID: "ami-1", Name: "env-v1", SnapshotID: "snap-1",
			Tags: map[string]string{"clanker_env": "env", "Name": "env-v1"}},
			{ID: "ami-2", Name: "other-v1", SnapshotID: "snap-2"}},
		Snapshots: []Snapshot{{ID: "snap-1", Tags: map[string]string{"Name": "env-v1"}},
			{ID: "snap-2"}},
		Buckets: []Bucket{{Name: "state", Objects: []string{"env/00-bootstrap.tfstate"}}},
		Groups: []Group{{Name: "env-core", Min: 1, Desired: 1, Instances: []GroupInstance{
			{ID: "i-1"}}}}})
	ctx := context.Background()
	client := ec2Client("us-west-2")
	byName, err := client.DescribeImages(ctx, &ec2.DescribeImagesInput{Owners: []string{"self"},
		Filters: filter("name", "env-*")})
	byTag, tagErr := client.DescribeImages(ctx, &ec2.DescribeImagesInput{
		Owners: []string{"self"}, Filters: filter("tag:clanker_env", "env")})
	if err != nil || tagErr != nil || len(byName.Images) != 1 || len(byTag.Images) != 1 ||
		aws.ToString(byTag.Images[0].BlockDeviceMappings[0].Ebs.SnapshotId) != "snap-1" {
		t.Fatalf("by name = %+v, by tag = %+v, %v, %v", byName, byTag, err, tagErr)
	}
	snapshots, err := client.DescribeSnapshots(ctx, &ec2.DescribeSnapshotsInput{
		OwnerIds: []string{"self"}, Filters: filter("tag:Name", "env-*")})
	if err != nil || len(snapshots.Snapshots) != 1 {
		t.Fatalf("snapshots = %+v, %v", snapshots, err)
	}
	objects := s3.NewFromConfig(config("us-west-2"), func(o *s3.Options) {
		o.BaseEndpoint, o.UsePathStyle = endpoint(), true
	})
	if _, err := objects.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("state"),
		Key: aws.String("env/00-bootstrap.tfstate")}); err != nil {
		t.Fatal(err)
	}
	_, err = objects.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("state"),
		Key: aws.String("env/10-network.tfstate")})
	if status(err) != 404 {
		t.Fatalf("err = %v, want 404", err)
	}
	scaling := autoscaling.NewFromConfig(config("us-west-2"), func(o *autoscaling.Options) {
		o.BaseEndpoint = endpoint()
	})
	if _, err := scaling.UpdateAutoScalingGroup(ctx, &autoscaling.UpdateAutoScalingGroupInput{
		AutoScalingGroupName: aws.String("env-core"), MinSize: aws.Int32(0),
		DesiredCapacity: aws.Int32(0)}); err != nil {
		t.Fatal(err)
	}
	groups, err := scaling.DescribeAutoScalingGroups(ctx,
		&autoscaling.DescribeAutoScalingGroupsInput{AutoScalingGroupNames: []string{"env-core"}})
	if err != nil || len(groups.AutoScalingGroups[0].Instances) != 0 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	put, err := ssm.NewFromConfig(config("us-west-2"), func(o *ssm.Options) {
		o.BaseEndpoint = endpoint()
	}).PutParameter(ctx, &ssm.PutParameterInput{Name: aws.String("/src/env/X"),
		Value: aws.String("{}"), Type: ssmtypes.ParameterTypeSecureString,
		KeyId: aws.String("alias/k"), Overwrite: aws.Bool(true)})
	if err != nil || put.Version != 1 {
		t.Fatalf("put = %+v, %v", put, err)
	}
}
