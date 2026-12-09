package setup

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// proofRun is a run of the removal of the environment fixture in the network vpc-1.
func proofRun() *installRun {
	return &installRun{in: InstallInput{Env: "fixture"}, account: "111122223333",
		vars: HomeVars{Network: "vpc-1", ZoneID: "Z1"},
		aws:  AWS{Profile: "p", Region: "us-west-2", Env: "fixture", SDK: NewSDK(&fakeClients{})},
		out:  &lineWriter{send: func(string) {}}}
}

func TestTheProofFindsWhatTheClusterAndTheAgentsLeft(t *testing.T) {
	workload := "/clanker-workload/"
	account := awstest.Start(t, &awstest.Account{
		Zones: []awstest.Zone{{ID: "Z1", Name: "example.org.",
			Records: []string{"example.org.", "src-other.example.org."}}},
		Roles: []awstest.Role{
			{Name: "paperboat-pods", Path: workload,
				Tags: map[string]string{"clanker_env": "fixture"}},
			{Name: "clanker-fixture-node", Path: workload},
			{Name: "other-pods", Path: workload, Tags: map[string]string{"clanker_env": "other"}}},
		Interfaces: []awstest.Interface{{ID: "eni-0eks", VPC: "vpc-1",
			Description: "Amazon EKS clanker-fixture", Status: "in-use"},
			{ID: "eni-other", VPC: "vpc-2", Description: "Amazon EKS clanker-fixture"}}})
	r := proofRun()
	var lines []string
	r.out = &lineWriter{send: func(line string) { lines = append(lines, line) }}
	err := r.prove(context.Background())
	r.out.Flush()
	// The role with the name of the environment is left by its name, not by its tag.
	if err == nil || !strings.Contains(err.Error(), "3 parts are left") {
		t.Fatalf("err = %v, want three parts left", err)
	}
	for _, want := range []string{"Left: IAM role under /clanker-workload/ with the tag: " +
		"paperboat-pods", "Left: IAM roles: clanker-fixture-node",
		"Left: network interfaces of EKS: eni-0eks"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the proof did not print %q: %q", want, lines)
		}
	}
	for _, call := range account.Calls("iam ListRoleTags") {
		if name := call.Params.Get("RoleName"); name != "paperboat-pods" && name != "other-pods" {
			t.Errorf("the proof read the tags of a role with the name of the environment: %s",
				name)
		}
	}
	for _, call := range account.Calls("ec2 DescribeNetworkInterfaces") {
		if call.Params.Get("Filter.1.Name") != "vpc-id" ||
			call.Params.Get("Filter.1.Value.1") != "vpc-1" {
			t.Errorf("a list of network interfaces outside the network: %v", call.Params)
		}
	}
}

func TestTheProofFindsEachListOfTheEnvironment(t *testing.T) {
	tags := map[string]string{"clanker_env": "fixture"}
	awstest.Start(t, &awstest.Account{
		Zones: []awstest.Zone{{ID: "Z1", Name: "example.org.",
			Records: []string{"src-fixture.example.org.", "src-fixture-idp.example.org."}}},
		Roles:            []awstest.Role{{Name: "clanker-fixture-core"}},
		Policies:         []awstest.Policy{{Name: "clanker-fixture-boundary"}},
		InstanceProfiles: []string{"clanker-fixture-core", "other"},
		LogGroups:        []string{"/clanker/fixture/runner", "/aws/eks/clanker-fixture/cluster"},
		Parameters:       map[string]string{"/src/fixture/A": "1"},
		Repositories:     map[string][]awstest.RepositoryImage{"clanker-fixture/runner": nil},
		Aliases:          []string{"alias/clanker-fixture-settings"},
		Images: []awstest.Image{{ID: "ami-1", Name: "clanker-fixture-v1", Tags: tags},
			{ID: "ami-2", Name: "clanker-fixture-v2"}},
		Snapshots: []awstest.Snapshot{{ID: "snap-1", Tags: tags},
			{ID: "snap-2", Tags: map[string]string{"Name": "clanker-fixture-v2"}}},
		TaskDefinitions: []awstest.TaskDefinition{
			{ARN: "arn:aws:ecs:us-west-2:1:task-definition/clanker-fixture-runner:1"},
			{ARN: "arn:aws:ecs:us-west-2:1:task-definition/clanker-fixture-keycloak:1",
				Status: "INACTIVE"}},
		SecurityGroups: []awstest.SecurityGroup{{ID: "sg-1", VPC: "vpc-1",
			Tags: map[string]string{"kubernetes.io/cluster/clanker-fixture": "owned"}}},
		LoadBalancers:   clusterBalancersFixture(),
		TargetGroupList: clusterTargetGroupsFixture(),
		Buckets:         []awstest.Bucket{{Name: "clanker-fixture-state-111122223333"}}})
	left, err := proofRun().listedLeft(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"IAM roles: clanker-fixture-core",
		"IAM policies: clanker-fixture-boundary", "instance profiles: clanker-fixture-core",
		"log groups: /clanker/fixture/runner", "parameters: /src/fixture/A",
		"repositories: clanker-fixture/runner", "key aliases: alias/clanker-fixture-settings",
		"log groups of EKS: /aws/eks/clanker-fixture/cluster", "machine images: ami-1",
		"machine images by name: ami-1", "machine images by name: ami-2", "snapshots: snap-1",
		"snapshots by name: snap-2", "active task definitions: arn:aws:ecs:us-west-2:1:" +
			"task-definition/clanker-fixture-runner:1", "inactive task definitions: " +
			"arn:aws:ecs:us-west-2:1:task-definition/clanker-fixture-keycloak:1",
		"security groups of the cluster: sg-1",
		"load balancers and target groups of the cluster: " + clusterNLB,
		"load balancers and target groups of the cluster: " + clusterTargets,
		"records of the zone: src-fixture.example.org.",
		"records of the zone: src-fixture-idp.example.org."} {
		if !slices.Contains(left, want) {
			t.Errorf("the lists lack %q: %q", want, left)
		}
	}
	buckets, err := proofRun().bucketsLeft(context.Background())
	want := []string{"bucket: clanker-fixture-state-111122223333"}
	if err != nil || !slices.Equal(buckets, want) {
		t.Errorf("buckets = %q, %v", buckets, err)
	}
}

// The lists by name find an image and a snapshot that a stopped build left without the tag,
// and leave out those of the environment fixture-eu, whose names start the same.
func TestTheProofListsTheImagesOfTheEnvironmentAndNotOfAnother(t *testing.T) {
	other := map[string]string{"Name": "clanker-fixture-eu-v1", "clanker_env": "fixture-eu"}
	awstest.Start(t, &awstest.Account{
		Zones: []awstest.Zone{{ID: "Z1", Name: "example.org."}},
		Images: []awstest.Image{{ID: "ami-1", Name: "clanker-fixture-v1",
			Tags: map[string]string{"Name": "clanker-fixture-v1"}},
			{ID: "ami-2", Name: "clanker-fixture-eu-v1", Tags: other},
			{ID: "ami-3", Name: "clanker-fixture-v2", Owner: "444455556666",
				Tags: map[string]string{"clanker_env": "fixture"}}},
		Snapshots: []awstest.Snapshot{{ID: "snap-1",
			Tags: map[string]string{"Name": "clanker-fixture-v1"}},
			{ID: "snap-2", Tags: other}}})
	left, err := proofRun().listedLeft(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"machine images by name: ami-1", "snapshots by name: snap-1"}
	if !slices.Equal(left, want) {
		t.Errorf("left = %q, want %q", left, want)
	}
}

const (
	balancerARN    = "arn:aws:elasticloadbalancing:us-west-2:111122223333:"
	clusterNLB     = balancerARN + "loadbalancer/net/a1b2/1"
	clusterTargets = balancerARN + "targetgroup/k8s-envoy/2"
)

// clusterBalancersFixture are the NLB that the service controller of the cluster made for
// the Service of the gateway, which outlived the cluster, an NLB of another cluster in the
// network, and one of the cluster in another network.
func clusterBalancersFixture() []awstest.LoadBalancer {
	owned := map[string]string{"kubernetes.io/cluster/clanker-fixture": "owned"}
	return []awstest.LoadBalancer{
		{Name: "a1b2", Type: "network", ARN: clusterNLB, VPC: "vpc-1", Tags: owned},
		{Name: "other", Type: "network", ARN: balancerARN + "loadbalancer/net/other/3",
			VPC: "vpc-1", Tags: map[string]string{"kubernetes.io/cluster/other": "owned"}},
		{Name: "far", Type: "network", ARN: balancerARN + "loadbalancer/net/far/4",
			VPC: "vpc-2", Tags: owned},
	}
}

func clusterTargetGroupsFixture() []awstest.TargetGroup {
	return []awstest.TargetGroup{{ARN: clusterTargets, VPC: "vpc-1",
		Tags: map[string]string{"kubernetes.io/cluster/clanker-fixture": "owned"}},
		{ARN: balancerARN + "targetgroup/core/5", VPC: "vpc-1"}}
}

func TestTheProofListsOnlyTheLoadBalancersOfTheClusterInItsNetwork(t *testing.T) {
	awstest.Start(t, &awstest.Account{LoadBalancers: clusterBalancersFixture(),
		TargetGroupList: clusterTargetGroupsFixture()})
	found, err := proofRun().aws.clusterBalancers(context.Background(), "vpc-1",
		"clanker-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{clusterNLB, clusterTargets}; !slices.Equal(found, want) {
		t.Errorf("found %q, want %q", found, want)
	}
}

func TestTaggedLeftSkipsWhatWaitsForItsDeletion(t *testing.T) {
	instance := "arn:aws:ec2:us-west-2:111122223333:instance/i-0123"
	key := "arn:aws:kms:us-west-2:111122223333:key/0f1c"
	database := "arn:aws:rds:us-west-2:111122223333:db:clanker"
	tags := map[string]string{"clanker_env": "fixture"}
	account := awstest.Start(t, &awstest.Account{
		Tagged: map[string]map[string]string{instance: tags, key: tags, database: tags,
			"arn:aws:rds:us-west-2:111122223333:db:other": {"clanker_env": "other"}},
		Instances: []awstest.Instance{{ID: "i-0123", State: "terminated"}},
		Keys:      map[string]string{key: "PendingDeletion"}})
	r := proofRun()
	left, err := r.taggedLeft(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || !strings.Contains(left[0], database) {
		t.Errorf("left = %q, want only the database", left)
	}
	account.Update(func(a *awstest.Account) { a.Instances[0].State = "running" })
	if left, _ := r.taggedLeft(context.Background()); len(left) != 2 {
		t.Errorf("left = %q, want the running instance and the database", left)
	}
}

func TestTaggedLeftSkipsADeletedECSClusterAndService(t *testing.T) {
	cluster := "arn:aws:ecs:us-west-2:111122223333:cluster/clanker-fixture"
	service := "arn:aws:ecs:us-west-2:111122223333:service/clanker-fixture/clanker-fixture-idp"
	tags := map[string]string{"clanker_env": "fixture"}
	account := awstest.Start(t, &awstest.Account{
		Tagged:        map[string]map[string]string{cluster: tags, service: tags},
		Clusters:      []string{cluster},
		ClusterStatus: map[string]string{cluster: "INACTIVE"},
		Services: []awstest.Service{{Cluster: cluster, Name: "clanker-fixture-idp",
			Status: "DRAINING"}}})
	r := proofRun()
	left, err := r.taggedLeft(context.Background())
	if err != nil || len(left) != 0 {
		t.Fatalf("left = %q, error %v; want nothing left", left, err)
	}
	for _, call := range account.Calls("ecs DescribeServices") {
		if call.Params.Get("cluster") != "clanker-fixture" {
			t.Errorf("DescribeServices %v does not name the cluster of the service", call.Params)
		}
	}
	account.Update(func(a *awstest.Account) {
		a.ClusterStatus[cluster], a.Services[0].Status = "ACTIVE", "ACTIVE"
	})
	if left, _ := r.taggedLeft(context.Background()); len(left) != 2 {
		t.Errorf("left = %q, want the active cluster and service", left)
	}
	account.Update(func(a *awstest.Account) { a.Clusters, a.Services = nil, nil })
	if left, _ := r.taggedLeft(context.Background()); len(left) != 0 {
		t.Errorf("left = %q, want nothing: ECS no longer knows the cluster", left)
	}
}
