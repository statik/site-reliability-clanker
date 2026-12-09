package setup

import (
	"context"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	logs "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	taggingtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// describeSubnets reads subnets of the region of the session by their IDs.
func (a AWS) describeSubnets(ctx context.Context, ids []string) ([]ec2types.Subnet, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	found := []ec2types.Subnet{}
	pages := ec2.NewDescribeSubnetsPaginator(client, &ec2.DescribeSubnetsInput{SubnetIds: ids})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		found = append(found, page.Subnets...)
	}
	return found, nil
}

// describeGroups reads the security groups of the region of the session that pass the
// filters, or that have the IDs.
func (a AWS) describeGroups(ctx context.Context, ids []string,
	filters ...ec2types.Filter) ([]ec2types.SecurityGroup, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	found := []ec2types.SecurityGroup{}
	pages := ec2.NewDescribeSecurityGroupsPaginator(client, &ec2.DescribeSecurityGroupsInput{
		GroupIds: ids, Filters: filters})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		found = append(found, page.SecurityGroups...)
	}
	return found, nil
}

// ec2Filter is one filter of a call of EC2.
func ec2Filter(name string, values ...string) ec2types.Filter {
	return ec2types.Filter{Name: aws.String(name), Values: values}
}

// recordNames lists the names of the records of a hosted zone, each with its final dot.
func (a AWS) recordNames(ctx context.Context, zoneID string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newRoute53)
	if err != nil {
		return nil, err
	}
	names := []string{}
	pages := route53.NewListResourceRecordSetsPaginator(client,
		&route53.ListResourceRecordSetsInput{HostedZoneId: aws.String(zoneID)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, record := range page.ResourceRecordSets {
			names = append(names, aws.ToString(record.Name))
		}
	}
	return names, nil
}

// roleNames lists the IAM roles whose names start with a prefix.
func (a AWS) roleNames(ctx context.Context, prefix string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return nil, err
	}
	names := []string{}
	pages := iam.NewListRolesPaginator(client, &iam.ListRolesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, role := range page.Roles {
			if name := aws.ToString(role.RoleName); strings.HasPrefix(name, prefix) {
				names = append(names, name)
			}
		}
	}
	return names, nil
}

// roleTag returns the value of the tag of the environments on an IAM role, or "".
func (a AWS) roleTag(ctx context.Context, name string) (string, error) {
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return "", err
	}
	pages := iam.NewListRoleTagsPaginator(client, &iam.ListRoleTagsInput{
		RoleName: aws.String(name)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return "", a.sdkFailure(err)
		}
		for _, tag := range page.Tags {
			if aws.ToString(tag.Key) == planTagKey {
				return aws.ToString(tag.Value), nil
			}
		}
	}
	return "", nil
}

// named is an IAM role or policy: its name and the key that reads its tags, the name of a
// role or the ARN of a policy.
type named struct{ name, key string }

// rolesOnPath lists the IAM roles under a path.
func (a AWS) rolesOnPath(ctx context.Context, path string) ([]named, error) {
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return nil, err
	}
	found := []named{}
	pages := iam.NewListRolesPaginator(client, &iam.ListRolesInput{PathPrefix: aws.String(path)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, role := range page.Roles {
			found = append(found, named{aws.ToString(role.RoleName), aws.ToString(role.RoleName)})
		}
	}
	return found, nil
}

// policiesOnPath lists the customer managed IAM policies under a path.
func (a AWS) policiesOnPath(ctx context.Context, path string) ([]named, error) {
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return nil, err
	}
	found := []named{}
	pages := iam.NewListPoliciesPaginator(client, &iam.ListPoliciesInput{
		Scope: iamtypes.PolicyScopeTypeLocal, PathPrefix: aws.String(path)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, policy := range page.Policies {
			found = append(found, named{aws.ToString(policy.PolicyName),
				aws.ToString(policy.Arn)})
		}
	}
	return found, nil
}

// policyTag returns the value of the tag of the environments on an IAM policy, or "".
func (a AWS) policyTag(ctx context.Context, arn string) (string, error) {
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return "", err
	}
	pages := iam.NewListPolicyTagsPaginator(client, &iam.ListPolicyTagsInput{
		PolicyArn: aws.String(arn)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return "", a.sdkFailure(err)
		}
		for _, tag := range page.Tags {
			if aws.ToString(tag.Key) == planTagKey {
				return aws.ToString(tag.Value), nil
			}
		}
	}
	return "", nil
}

// withPrefix keeps the names that start with a prefix.
func withPrefix(names []named, prefix string) []string {
	kept := []string{}
	for _, one := range names {
		if strings.HasPrefix(one.name, prefix) {
			kept = append(kept, one.name)
		}
	}
	return kept
}

// instanceProfileNames lists the IAM instance profiles whose names start with a prefix.
func (a AWS) instanceProfileNames(ctx context.Context, prefix string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return nil, err
	}
	names := []string{}
	pages := iam.NewListInstanceProfilesPaginator(client, &iam.ListInstanceProfilesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, profile := range page.InstanceProfiles {
			if name := aws.ToString(profile.InstanceProfileName); strings.HasPrefix(name,
				prefix) {
				names = append(names, name)
			}
		}
	}
	return names, nil
}

// logGroupNames lists the log groups whose names start with a prefix.
func (a AWS) logGroupNames(ctx context.Context, prefix string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newLogs)
	if err != nil {
		return nil, err
	}
	names := []string{}
	pages := logs.NewDescribeLogGroupsPaginator(client, &logs.DescribeLogGroupsInput{
		LogGroupNamePrefix: aws.String(prefix)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, group := range page.LogGroups {
			names = append(names, aws.ToString(group.LogGroupName))
		}
	}
	return names, nil
}

// parameterNames lists the names of the parameters below a path, at every level. The call
// does not decrypt the values.
func (a AWS) parameterNames(ctx context.Context, path string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newSSM)
	if err != nil {
		return nil, err
	}
	names := []string{}
	pages := ssm.NewGetParametersByPathPaginator(client, &ssm.GetParametersByPathInput{
		Path: aws.String(path), Recursive: aws.Bool(true)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, parameter := range page.Parameters {
			names = append(names, aws.ToString(parameter.Name))
		}
	}
	return names, nil
}

// repositoryNames lists the ECR repositories whose names start with a prefix.
func (a AWS) repositoryNames(ctx context.Context, prefix string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newECR)
	if err != nil {
		return nil, err
	}
	names := []string{}
	pages := ecr.NewDescribeRepositoriesPaginator(client, &ecr.DescribeRepositoriesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, repository := range page.Repositories {
			if name := aws.ToString(repository.RepositoryName); strings.HasPrefix(name,
				prefix) {
				names = append(names, name)
			}
		}
	}
	return names, nil
}

// aliasNames lists the KMS aliases with a name.
func (a AWS) aliasNames(ctx context.Context, name string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newKMS)
	if err != nil {
		return nil, err
	}
	names := []string{}
	pages := kms.NewListAliasesPaginator(client, &kms.ListAliasesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, alias := range page.Aliases {
			if aws.ToString(alias.AliasName) == name {
				names = append(names, name)
			}
		}
	}
	return names, nil
}

// ofAnotherEnv reports whether the tags name another environment than env: the name
// clanker-prod- also starts the names of the environment prod-eu.
func ofAnotherEnv(tags map[string]string, env string) bool {
	value, found := tags[planTagKey]
	return found && value != env
}

// ownImageIDs lists the IDs of the machine images of this account that pass a filter,
// except those with the tag of another environment.
func (a AWS) ownImageIDs(ctx context.Context, filter ec2types.Filter) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	pages := ec2.NewDescribeImagesPaginator(client, &ec2.DescribeImagesInput{
		Owners: []string{"self"}, Filters: []ec2types.Filter{filter}})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, image := range page.Images {
			if !ofAnotherEnv(tagsOf(image.Tags), a.Env) {
				ids = append(ids, aws.ToString(image.ImageId))
			}
		}
	}
	return ids, nil
}

// ownSnapshotIDs lists the IDs of the snapshots of this account that pass a filter, except
// those with the tag of another environment.
func (a AWS) ownSnapshotIDs(ctx context.Context, filter ec2types.Filter) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	pages := ec2.NewDescribeSnapshotsPaginator(client, &ec2.DescribeSnapshotsInput{
		OwnerIds: []string{"self"}, Filters: []ec2types.Filter{filter}})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, snapshot := range page.Snapshots {
			if !ofAnotherEnv(tagsOf(snapshot.Tags), a.Env) {
				ids = append(ids, aws.ToString(snapshot.SnapshotId))
			}
		}
	}
	return ids, nil
}

// taskDefinitionARNs lists the task definitions whose families start with a prefix, with a
// status.
func (a AWS) taskDefinitionARNs(ctx context.Context, prefix string,
	status ecstypes.TaskDefinitionStatus) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newECS)
	if err != nil {
		return nil, err
	}
	arns := []string{}
	pages := ecs.NewListTaskDefinitionsPaginator(client, &ecs.ListTaskDefinitionsInput{
		FamilyPrefix: aws.String(prefix), Status: status})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		arns = append(arns, page.TaskDefinitionArns...)
	}
	return arns, nil
}

// groupIDs lists the IDs of the security groups that pass the filters.
func (a AWS) groupIDs(ctx context.Context, filters ...ec2types.Filter) ([]string, error) {
	groups, err := a.describeGroups(ctx, nil, filters...)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, group := range groups {
		ids = append(ids, aws.ToString(group.GroupId))
	}
	return ids, nil
}

// interfaceIDs lists the IDs of the network interfaces that pass the filters.
func (a AWS) interfaceIDs(ctx context.Context, filters ...ec2types.Filter) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	pages := ec2.NewDescribeNetworkInterfacesPaginator(client,
		&ec2.DescribeNetworkInterfacesInput{Filters: filters})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, one := range page.NetworkInterfaces {
			ids = append(ids, aws.ToString(one.NetworkInterfaceId))
		}
	}
	return ids, nil
}

// taggedARNs lists the resources that the tagging API finds with the tag of an environment.
func (a AWS) taggedARNs(ctx context.Context, env string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newTagging)
	if err != nil {
		return nil, err
	}
	arns := []string{}
	pages := tagging.NewGetResourcesPaginator(client, &tagging.GetResourcesInput{
		TagFilters: []taggingtypes.TagFilter{{Key: aws.String(planTagKey),
			Values: []string{env}}}})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, mapping := range page.ResourceTagMappingList {
			arns = append(arns, aws.ToString(mapping.ResourceARN))
		}
	}
	return arns, nil
}

// keyState reads the state of a KMS key.
func (a AWS) keyState(ctx context.Context, arn string) (string, error) {
	client, err := sdkClient(ctx, a, "", newKMS)
	if err != nil {
		return "", err
	}
	answer, err := client.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: aws.String(arn)})
	if err != nil {
		return "", a.sdkFailure(err)
	}
	if answer.KeyMetadata == nil {
		return "", nil
	}
	return string(answer.KeyMetadata.KeyState), nil
}

// taskDefinitionStatus reads the status of a task definition. ECS refuses one that it
// deleted with a ClientException.
func (a AWS) taskDefinitionStatus(ctx context.Context, arn string) (string, error) {
	client, err := sdkClient(ctx, a, "", newECS)
	if err != nil {
		return "", err
	}
	answer, err := client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
		TaskDefinition: aws.String(arn)})
	if err != nil {
		return "", a.sdkFailure(err)
	}
	if answer.TaskDefinition == nil {
		return "", nil
	}
	return string(answer.TaskDefinition.Status), nil
}

// ecsStates reads the status of an ECS service or cluster by its ARN. ECS does not
// describe one that is gone, so the list is empty then.
func (a AWS) ecsStates(ctx context.Context, arn string) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newECS)
	if err != nil {
		return nil, err
	}
	states := []string{}
	if _, service, found := strings.Cut(arn, ":service/"); found {
		cluster, _, _ := strings.Cut(service, "/")
		answer, err := client.DescribeServices(ctx, &ecs.DescribeServicesInput{
			Cluster: aws.String(cluster), Services: []string{arn}})
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, one := range answer.Services {
			states = append(states, aws.ToString(one.Status))
		}
		return states, nil
	}
	answer, err := client.DescribeClusters(ctx, &ecs.DescribeClustersInput{
		Clusters: []string{arn}})
	if err != nil {
		return nil, a.sdkFailure(err)
	}
	for _, one := range answer.Clusters {
		states = append(states, aws.ToString(one.Status))
	}
	return states, nil
}

// taskARNs lists the tasks of a family in an ECS cluster with a desired status, RUNNING
// when status is "".
func (a AWS) taskARNs(ctx context.Context, cluster, family string,
	status ecstypes.DesiredStatus) ([]string, error) {
	client, err := sdkClient(ctx, a, "", newECS)
	if err != nil {
		return nil, err
	}
	arns := []string{}
	pages := ecs.NewListTasksPaginator(client, &ecs.ListTasksInput{Cluster: aws.String(cluster),
		Family: aws.String(family), DesiredStatus: status})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		arns = append(arns, page.TaskArns...)
	}
	return arns, nil
}

// ObjectExists reports whether a bucket holds an object. A bucket that does not exist holds
// none.
func (a AWS) ObjectExists(ctx context.Context, bucket, key string) (bool, error) {
	client, err := sdkClient(ctx, a, "", newS3)
	if err != nil {
		return false, err
	}
	_, err = client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket),
		Key: aws.String(key)})
	switch {
	case err == nil:
		return true, nil
	case httpStatus(err) == 404:
		return false, nil
	}
	return false, a.sdkFailure(err)
}

// PutSecureParameter writes a parameter of Parameter Store as a SecureString with a KMS key,
// over the value that it has.
func (a AWS) PutSecureParameter(ctx context.Context, name, keyID string, value []byte) error {
	client, err := sdkClient(ctx, a, "", newSSM)
	if err != nil {
		return err
	}
	_, err = client.PutParameter(ctx, &ssm.PutParameterInput{Name: aws.String(name),
		Type: ssmtypes.ParameterTypeSecureString, KeyId: aws.String(keyID),
		Value: aws.String(string(value)), Overwrite: aws.Bool(true)})
	return a.sdkFailure(err)
}
