package awstest

import (
	"fmt"
	"os"
	"path/filepath"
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
)

// Fixture returns the account of the stand-ins of web/scripts/fixtures/aws-account: one
// network in us-west-2 that a Tailscale subnet router serves. It reads the variables of the
// stand-ins at each call, as they do:
//
//   - SRC_FIXTURE_SHARED=1: another account owns the network and shares its subnets. This
//     account sees no route table and no router of it, and one interface endpoint at
//     192.0.2.10, an address of the documentation range that answers nothing.
//   - SRC_FIXTURE_LOG: a file that gets one line for each call.
//   - SRC_FIXTURE_STATE: the directory of the state of the stand-ins.
//   - SRC_FIXTURE_FAIL: the first call whose text ("aws " and its Operation) starts with
//     this text fails once, as a refusal of AWS with the authorization ID of
//     SRC_FIXTURE_DENIED when that is set. SRC_FIXTURE_EXPIRE fails it once as for
//     credentials that have ended. Both need SRC_FIXTURE_STATE, where the stand-ins mark
//     that they failed once.
func Fixture() *Account {
	a := &Account{Regions: []string{fixtureRegion, "us-east-1"}}
	a.OnCall = func(call Call) error {
		a.arrange(os.Getenv("SRC_FIXTURE_SHARED") == "1")
		if err := appendLog(os.Getenv("SRC_FIXTURE_LOG"), call); err != nil {
			return err
		}
		return failOnce(os.Getenv("SRC_FIXTURE_STATE"), "aws "+call.Operation)
	}
	a.arrange(false)
	return a
}

// arrange sets the resources of the fixture account: its own network, or one that another
// account shares with it.
func (a *Account) arrange(shared bool) {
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
	a.Roles = []Role{{Name: "Operator"}}
	a.RouteTables, a.Services, a.TaskDefinitions, a.Interfaces = nil, nil, nil, nil
	if shared {
		a.Interfaces = []Interface{{Region: fixtureRegion, ID: "eni-f1c7e0a1",
			VPC: FixtureVPC, Subnet: "subnet-0a", IP: "192.0.2.10", Type: "vpc_endpoint",
			Description: "VPC Endpoint Interface", Status: "in-use"}}
		return
	}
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

// failOnce fails a call once when its text starts with SRC_FIXTURE_FAIL or
// SRC_FIXTURE_EXPIRE, as the fail_once and expire_once of fixture-lib.sh do: a marker in
// the state directory makes it once for all the stand-ins.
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

// onceFailure is the refusal of a call that fails once: an access denial with an authorization
// ID, or a plain failure.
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
