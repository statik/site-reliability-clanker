package setup

import (
	"context"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/route53"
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
