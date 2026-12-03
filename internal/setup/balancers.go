package setup

import (
	"context"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
)

// tagsPerCall is the most resources that one DescribeTags of Elastic Load Balancing reads.
const tagsPerCall = 20

// clusterBalancers lists the ARNs of the load balancers and the target groups in the
// network that carry the tag kubernetes.io/cluster/<cluster>. The service controller of
// the cluster makes them for each Service of type LoadBalancer and deletes them with the
// Service. One that is left outlived its cluster.
func (a AWS) clusterBalancers(ctx context.Context, network, cluster string) ([]string,
	error) {
	client, err := sdkClient(ctx, a, "", newELB)
	if err != nil {
		return nil, err
	}
	balancers, err := a.balancersIn(ctx, client, network)
	if err != nil {
		return nil, err
	}
	groups, err := a.targetGroupsIn(ctx, client, network)
	if err != nil {
		return nil, err
	}
	return a.balancersWithTag(ctx, client, append(balancers, groups...),
		"kubernetes.io/cluster/"+cluster)
}

// balancersIn lists the ARNs of the load balancers in the network.
func (a AWS) balancersIn(ctx context.Context, client *elb.Client, network string) ([]string,
	error) {
	found := []string{}
	pages := elb.NewDescribeLoadBalancersPaginator(client, &elb.DescribeLoadBalancersInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, one := range page.LoadBalancers {
			if aws.ToString(one.VpcId) == network {
				found = append(found, aws.ToString(one.LoadBalancerArn))
			}
		}
	}
	return found, nil
}

// targetGroupsIn lists the ARNs of the target groups in the network.
func (a AWS) targetGroupsIn(ctx context.Context, client *elb.Client, network string) (
	[]string, error) {
	found := []string{}
	pages := elb.NewDescribeTargetGroupsPaginator(client, &elb.DescribeTargetGroupsInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, one := range page.TargetGroups {
			if aws.ToString(one.VpcId) == network {
				found = append(found, aws.ToString(one.TargetGroupArn))
			}
		}
	}
	return found, nil
}

// balancersWithTag keeps the ARNs of load balancers and target groups that have the tag key.
func (a AWS) balancersWithTag(ctx context.Context, client *elb.Client, arns []string,
	key string) ([]string, error) {
	kept := []string{}
	for chunk := range slices.Chunk(arns, tagsPerCall) {
		answer, err := client.DescribeTags(ctx, &elb.DescribeTagsInput{ResourceArns: chunk})
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, description := range answer.TagDescriptions {
			for _, tag := range description.Tags {
				if aws.ToString(tag.Key) == key {
					kept = append(kept, aws.ToString(description.ResourceArn))
					break
				}
			}
		}
	}
	return kept, nil
}
