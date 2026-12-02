package awstest

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/smithy-go"
)

// config is a configuration of the SDK with fixed keys in a region.
func config(region string) aws.Config {
	return aws.Config{Region: region, Credentials: credentials.NewStaticCredentialsProvider(
		"AKIAFIXTURE000000001", "fixture-secret", "")}
}

func endpoint() *string { return aws.String(os.Getenv("AWS_ENDPOINT_URL")) }

func ec2Client(region string) *ec2.Client {
	return ec2.NewFromConfig(config(region), func(o *ec2.Options) { o.BaseEndpoint = endpoint() })
}

// filter is one filter of an EC2 call.
func filter(name, value string) []ec2types.Filter {
	return []ec2types.Filter{{Name: aws.String(name), Values: []string{value}}}
}

func TestTheSDKReadsTheNetworksPageByPage(t *testing.T) {
	account := Start(t, &Account{
		VPCs: []VPC{{ID: "vpc-1", CIDR: "10.2.0.0/16", CIDRs: []string{"100.64.0.0/16"},
			Owner: "444455556666", Tags: map[string]string{"Name": "apps"}},
			{ID: "vpc-2", CIDR: "10.3.0.0/16"}, {ID: "vpc-3", CIDR: "10.4.0.0/16",
				Region: "eu-west-1"}}})
	pages := ec2.NewDescribeVpcsPaginator(ec2Client("us-west-2"), &ec2.DescribeVpcsInput{})
	ids := []string{}
	for pages.HasMorePages() {
		page, err := pages.NextPage(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, vpc := range page.Vpcs {
			ids = append(ids, aws.ToString(vpc.VpcId))
			if aws.ToString(vpc.VpcId) == "vpc-1" && (aws.ToString(vpc.OwnerId) != "444455556666" ||
				len(vpc.CidrBlockAssociationSet) != 2 || len(vpc.Tags) != 1) {
				t.Fatalf("vpc = %+v", vpc)
			}
		}
	}
	if !slices.Equal(ids, []string{"vpc-1", "vpc-2"}) {
		t.Fatalf("ids = %v, want the two networks of us-west-2", ids)
	}
	if calls := account.Calls("ec2 DescribeVpcs"); len(calls) != 1 || calls[0].Key !=
		"AKIAFIXTURE000000001" || calls[0].Region != "us-west-2" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestARefusalOfEC2ReachesTheSDKWithItsCode(t *testing.T) {
	account := Start(t, &Account{})
	account.FailOnce("ec2 DescribeRegions", Error{Status: 403, Code: "UnauthorizedOperation",
		Message: "You are not authorized. Encoded authorization failure message: ABC"})
	client := ec2Client("us-east-1")
	_, err := client.DescribeRegions(context.Background(), &ec2.DescribeRegionsInput{})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "UnauthorizedOperation" ||
		apiErr.ErrorMessage() != "You are not authorized. Encoded authorization failure "+
			"message: ABC" {
		t.Fatalf("err = %v", err)
	}
	if _, err := client.DescribeRegions(context.Background(),
		&ec2.DescribeRegionsInput{}); err != nil {
		t.Fatalf("the second call failed: %v", err)
	}
}

func TestTheSDKReadsRoutesInstancesAndInterfaces(t *testing.T) {
	Start(t, &Account{
		VPCs: []VPC{{ID: "vpc-1", CIDR: "10.2.0.0/16"}},
		RouteTables: []RouteTable{{ID: "rtb-1", VPC: "vpc-1", Main: true,
			Subnets: []string{"subnet-a"}, Default: &Route{Transit: "tgw-1"}}},
		Instances: []Instance{{ID: "i-1", VPC: "vpc-1", State: "running"},
			{ID: "i-2", VPC: "vpc-1", State: "stopped"}},
		Interfaces: []Interface{{ID: "eni-1", VPC: "vpc-1", Subnet: "subnet-a", IP: "10.2.0.9",
			Type: "vpc_endpoint", Status: "in-use"}}})
	client := ec2Client("us-west-2")
	ctx := context.Background()
	tables, err := client.DescribeRouteTables(ctx, &ec2.DescribeRouteTablesInput{})
	if err != nil || len(tables.RouteTables) != 1 || len(tables.RouteTables[0].Routes) != 2 ||
		aws.ToString(tables.RouteTables[0].Routes[1].TransitGatewayId) != "tgw-1" ||
		!aws.ToBool(tables.RouteTables[0].Associations[0].Main) {
		t.Fatalf("tables = %+v, %v", tables, err)
	}
	running, err := client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
		Filters: filter("instance-state-name", "running")})
	if err != nil || len(running.Reservations) != 1 ||
		aws.ToString(running.Reservations[0].Instances[0].InstanceId) != "i-1" {
		t.Fatalf("running = %+v, %v", running, err)
	}
	found, err := client.DescribeNetworkInterfaces(ctx, &ec2.DescribeNetworkInterfacesInput{
		Filters: append(filter("vpc-id", "vpc-1"), filter("status", "in-use")...)})
	if err != nil || len(found.NetworkInterfaces) != 1 ||
		string(found.NetworkInterfaces[0].InterfaceType) != "vpc_endpoint" {
		t.Fatalf("interfaces = %+v, %v", found, err)
	}
	_, err = client.DescribeNetworkInterfaces(ctx, &ec2.DescribeNetworkInterfacesInput{
		Filters: filter("owner-id", "1")})
	if err == nil {
		t.Fatal("a filter that the stand-in does not apply passed")
	}
}

func TestTheSDKReadsTheRoutersOfECS(t *testing.T) {
	Start(t, &Account{
		Services: []Service{{Cluster: "arn:aws:ecs:us-west-2:111122223333:cluster/routers",
			Name: "router", TaskDefinition: "task-router", Running: 1,
			Subnets: []string{"subnet-a"}, Groups: []string{"sg-1"}}},
		TaskDefinitions: []TaskDefinition{{ARN: "task-router", Containers: []Container{{
			Image: "tailscale/tailscale", Environment: map[string]string{
				"TS_ROUTES": "10.2.0.0/16"}}}}}})
	client := ecs.NewFromConfig(config("us-west-2"), func(o *ecs.Options) {
		o.BaseEndpoint = endpoint()
	})
	ctx := context.Background()
	clusters, err := client.ListClusters(ctx, &ecs.ListClustersInput{})
	if err != nil || len(clusters.ClusterArns) != 1 {
		t.Fatalf("clusters = %+v, %v", clusters, err)
	}
	services, err := client.ListServices(ctx, &ecs.ListServicesInput{
		Cluster: aws.String(clusters.ClusterArns[0])})
	if err != nil || len(services.ServiceArns) != 1 {
		t.Fatalf("services = %+v, %v", services, err)
	}
	described, err := client.DescribeServices(ctx, &ecs.DescribeServicesInput{
		Cluster: aws.String("routers"), Services: services.ServiceArns})
	if err != nil || len(described.Services) != 1 || described.Services[0].RunningCount != 1 ||
		described.Services[0].NetworkConfiguration.AwsvpcConfiguration.Subnets[0] != "subnet-a" {
		t.Fatalf("described = %+v, %v", described, err)
	}
	definition, err := client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
		TaskDefinition: aws.String("task-router")})
	if err != nil || aws.ToString(definition.TaskDefinition.ContainerDefinitions[0].
		Environment[0].Value) != "10.2.0.0/16" {
		t.Fatalf("definition = %+v, %v", definition, err)
	}
	_, err = client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
		TaskDefinition: aws.String("other")})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "ClientException" {
		t.Fatalf("err = %v, want ClientException", err)
	}
}

func TestTheSDKSimulatesPoliciesPageByPage(t *testing.T) {
	Start(t, &Account{Roles: []Role{{Name: "Operator"}},
		Decisions: map[string]string{"iam:PassRole": "implicitDeny"}})
	client := iam.NewFromConfig(config("us-east-1"), func(o *iam.Options) {
		o.BaseEndpoint = endpoint()
	})
	ctx := context.Background()
	role, err := client.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String("Operator")})
	if err != nil || aws.ToString(role.Role.Arn) != "arn:aws:iam::111122223333:role/Operator" {
		t.Fatalf("role = %+v, %v", role, err)
	}
	pages := iam.NewSimulatePrincipalPolicyPaginator(client, &iam.SimulatePrincipalPolicyInput{
		PolicySourceArn: role.Role.Arn,
		ActionNames:     []string{"iam:CreateRole", "iam:PassRole", "ec2:RunInstances"}})
	decisions := map[string]string{}
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, result := range page.EvaluationResults {
			decisions[aws.ToString(result.EvalActionName)] = string(result.EvalDecision)
		}
	}
	if len(decisions) != 3 || decisions["iam:PassRole"] != "implicitDeny" ||
		decisions["ec2:RunInstances"] != "allowed" {
		t.Fatalf("decisions = %v", decisions)
	}
	_, err = client.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String("Other")})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "NoSuchEntity" {
		t.Fatalf("err = %v, want NoSuchEntity", err)
	}
}
