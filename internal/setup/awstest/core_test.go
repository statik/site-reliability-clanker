package awstest

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
)

func TestTheSDKReadsTheGroupOfTheCoreAndItsHealth(t *testing.T) {
	Start(t, &Account{
		Groups: []Group{{Name: "core", Version: "3", Instances: []GroupInstance{
			{ID: "i-1", Lifecycle: "InService", Health: "Healthy", Version: "2"}},
			Refreshes: []Refresh{{ID: "r-2", Status: "InProgress", Percent: 50,
				Start: "2026-11-30T12:00:00Z"}, {ID: "r-1", Status: "Successful",
				Percent: 100, Start: "2026-11-29T12:00:00Z", End: "2026-11-29T12:03:00Z"}}}},
		TargetGroups: map[string][]Target{"arn:tg": {{ID: "i-1", State: "unhealthy",
			Reason: "Target.Timeout", Description: "Request timed out"}}},
		Instances: []Instance{{ID: "i-1", State: "running"}},
		Consoles:  map[string]string{"i-1": "booting\r\nready\r\n"}})
	ctx := context.Background()
	scaling := autoscaling.NewFromConfig(config("us-west-2"), func(o *autoscaling.Options) {
		o.BaseEndpoint = endpoint()
	})
	groups, err := scaling.DescribeAutoScalingGroups(ctx, &autoscaling.DescribeAutoScalingGroupsInput{
		AutoScalingGroupNames: []string{"core"}})
	if err != nil || len(groups.AutoScalingGroups) != 1 ||
		aws.ToString(groups.AutoScalingGroups[0].LaunchTemplate.Version) != "3" ||
		aws.ToString(groups.AutoScalingGroups[0].Instances[0].LaunchTemplate.Version) != "2" {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	refreshes, err := scaling.DescribeInstanceRefreshes(ctx,
		&autoscaling.DescribeInstanceRefreshesInput{AutoScalingGroupName: aws.String("core")})
	if err != nil || len(refreshes.InstanceRefreshes) != 2 ||
		aws.ToString(refreshes.InstanceRefreshes[0].InstanceRefreshId) != "r-2" ||
		refreshes.InstanceRefreshes[0].EndTime != nil ||
		refreshes.InstanceRefreshes[1].EndTime == nil {
		t.Fatalf("refreshes = %+v, %v", refreshes, err)
	}
	health, err := elb.NewFromConfig(config("us-west-2"), func(o *elb.Options) {
		o.BaseEndpoint = endpoint()
	}).DescribeTargetHealth(ctx, &elb.DescribeTargetHealthInput{
		TargetGroupArn: aws.String("arn:tg")})
	if err != nil || string(health.TargetHealthDescriptions[0].TargetHealth.State) !=
		"unhealthy" {
		t.Fatalf("health = %+v, %v", health, err)
	}
	console, err := ec2Client("us-west-2").GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{
		InstanceId: aws.String("i-1"), Latest: aws.Bool(true)})
	if err != nil {
		t.Fatal(err)
	}
	text, err := base64.StdEncoding.DecodeString(aws.ToString(console.Output))
	if err != nil || string(text) != "booting\r\nready\r\n" {
		t.Fatalf("console = %q, %v", text, err)
	}
	_, err = ec2Client("us-west-2").DescribeInstances(ctx, &ec2.DescribeInstancesInput{
		InstanceIds: []string{"i-gone"}})
	if code(err) != "InvalidInstanceID.NotFound" {
		t.Fatalf("err = %v", err)
	}
}

func TestTheSDKReadsTheRegistryOfTheAccount(t *testing.T) {
	Start(t, &Account{RegistryToken: "token-1", Repositories: map[string][]RepositoryImage{
		"env/runner": {{Tag: "v1", Digest: "sha256:aa"}, {Tag: "v2", Digest: "sha256:bb"},
			{Digest: "sha256:cc"}}}})
	ctx := context.Background()
	client := ecr.NewFromConfig(config("us-west-2"), func(o *ecr.Options) {
		o.BaseEndpoint = endpoint()
	})
	token, err := client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(aws.ToString(
		token.AuthorizationData[0].AuthorizationToken))
	if err != nil || string(decoded) != "AWS:token-1" {
		t.Fatalf("token = %q, %v", decoded, err)
	}
	images, err := client.DescribeImages(ctx, &ecr.DescribeImagesInput{
		RepositoryName: aws.String("env/runner"),
		ImageIds:       []ecrtypes.ImageIdentifier{{ImageTag: aws.String("v2")}}})
	if err != nil || aws.ToString(images.ImageDetails[0].ImageDigest) != "sha256:bb" {
		t.Fatalf("images = %+v, %v", images, err)
	}
	_, err = client.DescribeImages(ctx, &ecr.DescribeImagesInput{
		RepositoryName: aws.String("env/runner"),
		ImageIds:       []ecrtypes.ImageIdentifier{{ImageDigest: aws.String("sha256:dd")}}})
	if code(err) != "ImageNotFoundException" {
		t.Fatalf("err = %v", err)
	}
	count := 0
	pages := ecr.NewListImagesPaginator(client, &ecr.ListImagesInput{
		RepositoryName: aws.String("env/runner")})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		count += len(page.ImageIds)
	}
	if count != 3 {
		t.Fatalf("count = %d", count)
	}
}
