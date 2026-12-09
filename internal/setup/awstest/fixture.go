package awstest

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The names of the fixture account.
const (
	// FixtureVPC is the one network of the fixture account, in us-west-2.
	FixtureVPC = "vpc-f1c7e001"
	// FixtureOwner owns the network when another account shares it (SRC_FIXTURE_SHARED=1).
	FixtureOwner = "444455556666"
	// fixtureRouterGroup is the security group of the Tailscale router of the network.
	fixtureRouterGroup = "sg-0f1c7e02"
	fixtureRegion      = "us-west-2"
	// fixtureTagPolicy is the effective tag policy of the account: the value of the tag
	// example:owner ends in @example.com on a launch and on a KMS key.
	fixtureTagPolicy = `{"tags":{"example:owner":{"tag_key":"example:owner",` +
		`"tag_value":["*@example.com"],"enforced_for":["ec2:instance","kms:ALL_SUPPORTED"]}}}`
)

// Fixture returns the account of the stand-ins of web/scripts/fixtures/aws-account: one
// network in us-west-2 that a Tailscale subnet router serves. A dry run of a launch needs
// the tag example:owner, and the tag policy allows values that end in @example.com for it.
// It reads the variables of the stand-ins at each call, as they do:
//
//   - SRC_FIXTURE_SHARED=1: another account owns the network and shares its subnets. This
//     account sees no route table and no router of it, owns no security group in it, and
//     sees one interface endpoint at 192.0.2.10, an address of the documentation range that
//     answers nothing.
//   - SRC_FIXTURE_LOG: a file that gets one line for each call.
//   - SRC_FIXTURE_STATE: the directory of the state of the stand-ins. The tofu stand-in
//     marks there what the home stack holds (home-applied, home.tfvars), and the layers
//     their buckets (buckets).
//   - SRC_FIXTURE_FAIL: the first call whose text ("aws " and its Operation) starts with
//     this text fails once, as a refusal of AWS with the authorization ID of
//     SRC_FIXTURE_DENIED when that is set. SRC_FIXTURE_EXPIRE fails it once as for
//     credentials that have ended. Both need SRC_FIXTURE_STATE, where the stand-ins mark
//     that they failed once.
//   - SRC_FIXTURE_SMALL_SUBNET: a subnet that has 10 free addresses in the first preflight,
//     so that a walk sees Create blocked, and 180 after.
//   - SRC_FIXTURE_NAME_SERVERS: the name servers of example.com on the internet, which the
//     delegated zone of the account has. Without it the account asks DNS for them.
func Fixture() *Account {
	a := &Account{Regions: []string{fixtureRegion, "us-east-1"},
		RequiredTags: []string{"example:owner"}, TagPolicy: fixtureTagPolicy,
		EncodedRefusal: "ENCODED-FIXTURE-MESSAGE-" + strings.Repeat("0", 900)}
	a.OnCall = func(call Call) error {
		state := os.Getenv("SRC_FIXTURE_STATE")
		err := a.arrange(os.Getenv("SRC_FIXTURE_SHARED") == "1", state,
			strings.HasPrefix(call.Operation, "route53 "))
		if err != nil {
			return err
		}
		a.countSmall(call, state)
		if state != "" {
			a.watched(call, state)
		}
		if err := appendLog(os.Getenv("SRC_FIXTURE_LOG"), call); err != nil {
			return err
		}
		if err := failOnce(state, "aws "+call.Operation); err != nil || state == "" {
			return err
		}
		removed(call, state)
		return nil
	}
	a.network(false)
	a.services()
	return a
}

// arrange sets the resources of the fixture account: its own network, or one that another
// account shares with it, and what the home stack and the layers made in state. Only a call
// of Route 53 needs the zones, whose name servers can come from DNS.
func (a *Account) arrange(shared bool, state string, zones bool) error {
	a.network(shared)
	a.services()
	a.Zones = nil
	if zones {
		if err := a.zones(); err != nil {
			return err
		}
	}
	a.made(state)
	return nil
}

// network sets the network, its subnets, routes, instances, interfaces and groups.
func (a *Account) network(shared bool) {
	owner := ""
	if shared {
		owner = FixtureOwner
	}
	a.VPCs = []VPC{{Region: fixtureRegion, ID: FixtureVPC, CIDR: "10.2.0.0/16", Owner: owner,
		Tags: map[string]string{"Name": "apps"}}}
	a.Subnets = []Subnet{
		{Region: fixtureRegion, ID: "subnet-0a", VPC: FixtureVPC, CIDR: "10.2.0.0/24",
			Zone: "us-west-2a", Free: 200},
		{Region: fixtureRegion, ID: "subnet-0b", VPC: FixtureVPC, CIDR: "10.2.1.0/24",
			Zone: "us-west-2b", Free: 180},
		{Region: fixtureRegion, ID: "subnet-0c", VPC: FixtureVPC, CIDR: "10.2.2.0/24",
			Zone: "us-west-2a", Free: 180}}
	a.Instances = []Instance{
		{Region: fixtureRegion, ID: "i-f1c7e0a1", VPC: FixtureVPC, State: "running"},
		{Region: fixtureRegion, ID: "i-f1c7e0a2", VPC: FixtureVPC, State: "running"}}
	a.RouteTables, a.Services, a.TaskDefinitions, a.Interfaces = nil, nil, nil, nil
	if shared {
		a.Interfaces = []Interface{{Region: fixtureRegion, ID: "eni-f1c7e0a1",
			VPC: FixtureVPC, Subnet: "subnet-0a", IP: "192.0.2.10", Type: "vpc_endpoint",
			Description: "VPC Endpoint Interface", Status: "in-use"}}
		a.SecurityGroups = []SecurityGroup{{Region: fixtureRegion, ID: "sg-0f1c7e0d",
			Name: "default", VPC: FixtureVPC, Owner: FixtureOwner}}
		return
	}
	a.SecurityGroups = []SecurityGroup{
		{Region: fixtureRegion, ID: "sg-0f1c7e0d", Name: "default", VPC: FixtureVPC},
		{Region: fixtureRegion, ID: fixtureRouterGroup, Name: "router", VPC: FixtureVPC}}
	a.RouteTables = []RouteTable{
		{Region: fixtureRegion, ID: "rtb-f1c7e0a1", VPC: FixtureVPC, Main: true,
			Default: &Route{Gateway: "igw-1"}},
		{Region: fixtureRegion, ID: "rtb-f1c7e0a2", VPC: FixtureVPC,
			Subnets: []string{"subnet-0a", "subnet-0b"}, Default: &Route{NAT: "nat-1"}}}
	a.Services = []Service{{Region: fixtureRegion,
		Cluster: "arn:aws:ecs:us-west-2:" + DefaultID + ":cluster/routers", Name: "router",
		TaskDefinition: "task-router", Running: 1, Subnets: []string{"subnet-0a"},
		Groups: []string{fixtureRouterGroup}}}
	a.TaskDefinitions = []TaskDefinition{{ARN: "task-router", Containers: []Container{{
		Image:       "tailscale/tailscale:stable",
		Environment: map[string]string{"TS_ROUTES": "10.2.0.0/16"}}}}}
}

// services sets the quotas of the region and their usage, the parameters and Bedrock.
func (a *Account) services() {
	a.Parameters = map[string]string{
		"/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64": "ami-f1c7e0aa"}
	a.Quotas = map[string]float64{"L-53DA6B97": 50, "L-69A177A2": 50, "L-1194D53C": 100,
		"L-3032A538": 6, "L-E79EC296": 2500}
	a.LoadBalancers = []LoadBalancer{{Region: fixtureRegion, Name: "web", Type: "application"},
		{Region: fixtureRegion, Name: "edge", Type: "network"}}
	a.Maximums = map[string][]float64{"ResourceCount": {1}}
	a.InferenceProfiles = []InferenceProfile{
		{ID: "global.anthropic.claude-sonnet-5-5", Name: "Global Anthropic Claude Sonnet 5.5"},
		{ID: "us.anthropic.claude-haiku-5-5", Name: "US Anthropic Claude Haiku 5.5"},
		{ID: "us.anthropic.claude-sonnet-5-5", Name: "US Anthropic Claude Sonnet 5.5"},
		{ID: "us.moonshotai.kimi-k3.1", Name: "US Moonshot AI Kimi K3.1"}}
}

// zones sets the two public zones of example.com: the one that the parent zone delegates
// to, with the name servers of example.com on the internet, and another.
func (a *Account) zones() error {
	servers := strings.Fields(os.Getenv("SRC_FIXTURE_NAME_SERVERS"))
	if len(servers) == 0 {
		found, err := net.DefaultResolver.LookupNS(context.Background(), "example.com")
		if err != nil {
			return fmt.Errorf("the stand-in found no name server of example.com: it needs "+
				"DNS or SRC_FIXTURE_NAME_SERVERS: %w", err)
		}
		for _, server := range found {
			servers = append(servers, server.Host)
		}
	}
	a.Zones = []Zone{{ID: "Z0F1C7E1", Name: "example.com.", NameServers: servers},
		{ID: "Z0F1C7E2", Name: "example.com.",
			NameServers: []string{"ns-1.awsdns-01.org", "ns-2.awsdns-02.net"}}}
	return nil
}

// envName matches the name of the environment of the last plan of the home stack.
var envName = regexp.MustCompile(`(?m)^env_name = "(.*)"$`)

// made sets what the home stack and the layers made, as the stand-ins mark it in the state
// directory: the role of the core and the record of the core in the delegated zone when
// the home stack holds resources, with its database, whose parameter group is in sync and
// which has deletion protection until the removal turns it off (database-unprotected), the
// two buckets of 00-bootstrap, the core and the images of the registry. They carry the tag
// of the environment of the last plan of the home stack.
func (a *Account) made(state string) {
	a.Roles, a.Buckets, a.DBInstances = []Role{{Name: "Operator"}}, nil, nil
	if state == "" {
		return
	}
	env := ""
	if vars, err := os.ReadFile(filepath.Join(state, "home.tfvars")); err == nil {
		if found := envName.FindSubmatch(vars); found != nil {
			env = string(found[1])
		}
	}
	tags := map[string]string{"clanker_env": env}
	if exists(filepath.Join(state, "home-applied")) {
		a.Roles = append(a.Roles, Role{Name: "clanker-fixture-core", Path: "/clanker/",
			Tags: tags})
		if len(a.Zones) > 0 {
			a.Zones[0].Records = []string{"src-fixture.example.com."}
		}
		a.DBInstances = []DBInstance{{Region: fixtureRegion, ID: "clanker-" + env + "-core",
			Status: "available", ParameterGroup: "clanker-" + env + "-core-pg18-fixture",
			ApplyStatus: "in-sync", Storage: 20,
			DeletionProtection: !exists(filepath.Join(state, "database-unprotected"))}}
	}
	if exists(filepath.Join(state, "buckets")) {
		for _, kind := range []string{"state", "evidence"} {
			a.Buckets = append(a.Buckets, Bucket{Name: "clanker-" + env + "-" + kind + "-" +
				DefaultID, Region: fixtureRegion, Tags: tags})
		}
	}
	a.core(state, env)
	a.repositories(state)
	a.held(state, env)
	a.stored(state, env)
}

// countSmall gives the small subnet of SRC_FIXTURE_SMALL_SUBNET 10 free addresses until the
// first read of a service quota after a read of it by ID: the preflight reads the subnets
// and then the quotas, so the first preflight finds the subnet small and the next one does
// not. The check of the subnets of the installer reads no quota.
func (a *Account) countSmall(call Call, state string) {
	small := os.Getenv("SRC_FIXTURE_SMALL_SUBNET")
	if small == "" || state == "" || exists(filepath.Join(state, "small-subnet-counted")) {
		return
	}
	read := filepath.Join(state, "small-subnet-read")
	if call.Operation == "servicequotas GetServiceQuota" && exists(read) {
		mark(state, "small-subnet-counted")
		return
	}
	if call.Operation != "ec2 DescribeSubnets" ||
		!slices.Contains(list(call.Params, "SubnetId"), small) {
		return
	}
	mark(state, "small-subnet-read")
	for index := range a.Subnets {
		if a.Subnets[index].ID == small {
			a.Subnets[index].Free = 10
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// appendLog appends a call to the log file of the stand-ins, if one is set.
func appendLog(path string, call Call) error {
	if path == "" {
		return nil
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open the log of the stand-ins: %w", err)
	}
	defer file.Close()
	_, err = fmt.Fprintln(file, logLine(call))
	return err
}

// failOnce fails a call once when its text starts with SRC_FIXTURE_FAIL, as fail_once of
// fixture-lib.sh does, or with SRC_FIXTURE_EXPIRE: a marker in the state directory makes it
// once for all the stand-ins.
func failOnce(state, text string) error {
	if state == "" {
		return nil
	}
	if matches(os.Getenv("SRC_FIXTURE_FAIL"), text) && mark(state, "failed-once") {
		return onceFailure(text, os.Getenv("SRC_FIXTURE_DENIED"))
	}
	if matches(os.Getenv("SRC_FIXTURE_EXPIRE"), text) && mark(state, "expired-once") {
		return &Error{Code: "ExpiredToken",
			Message: "The security token included in the request is expired"}
	}
	return nil
}

func matches(prefix, text string) bool { return prefix != "" && strings.HasPrefix(text, prefix) }

// mark creates a marker in the state directory, and reports false when it existed.
func mark(state, name string) bool {
	file, err := os.OpenFile(filepath.Join(state, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY,
		0o600)
	if err != nil {
		return false
	}
	file.Close()
	return true
}

// onceFailure is the refusal of a call that fails once: an access denial with an
// authorization ID, or a plain failure.
func onceFailure(text, denied string) error {
	if denied == "" {
		return &Error{Code: "FixtureFailure", Message: "the stand-in fails once: " + text}
	}
	link := "https://us-east-1.console.aws.amazon.com/iam/home?region=us-east-1"
	return &Error{Status: 403, Code: "AccessDenied", Message: "User: arn:aws:sts::" +
		DefaultID + ":assumed-role/Operator/fixture is not authorized to perform: " +
		"iam:PassRole on resource: arn:aws:iam::" + DefaultID + ":role/vmimport with an " +
		"explicit deny in a service control policy. Go to " + link +
		"#/authorization-details/" + denied + " for complete details, or call the " +
		"GetRequestAuthorizationDetails API with the following authorization id: " + denied}
}
