package setup

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

func zoneCLI() *fakeCLI {
	cli := &fakeCLI{answers: map[string]string{
		"route53 list-hosted-zones": `[{"id":"/hostedzone/ZLIVE","name":"example.org."},
			{"id":"/hostedzone/ZORPHAN","name":"example.org."}]`,
	}}
	servers := map[string]string{"ZLIVE": `["ns-1.example.net.","NS-2.example.net"]`,
		"ZORPHAN": `["ns-9.example.net"]`}
	cli.onCall = func(args []string) {
		cli.answers["route53 get-hosted-zone"] = servers[argumentAfter(args, "--id")]
	}
	return cli
}

func TestZonesOffersOnlyTheZoneThatTheParentDelegates(t *testing.T) {
	lookup := LookupNS
	t.Cleanup(func() { LookupNS = lookup })
	LookupNS = func(_ context.Context, name string) ([]*net.NS, error) {
		if name != "example.org" {
			return nil, errors.New("no such host")
		}
		return []*net.NS{{Host: "ns-2.example.net."}, {Host: "ns-1.example.net."}}, nil
	}
	zones, err := AWS{Profile: "p", Region: "us-east-1", Run: zoneCLI().run}.Zones(
		context.Background())
	if err != nil {
		t.Fatal(err)
	}
	delegated := map[string]bool{}
	for _, zone := range zones {
		delegated[zone.ID] = zone.Delegated
		if !zone.Delegated && !strings.Contains(zone.Reason, "other name servers") {
			t.Errorf("zone %s: reason %q", zone.ID, zone.Reason)
		}
	}
	if !delegated["ZLIVE"] || delegated["ZORPHAN"] || len(zones) != 2 {
		t.Errorf("zones = %+v", zones)
	}
}

// launchCLI answers the reads of a dry run: the subnet is in vpc-1, and the account owns
// the security groups of groups there.
func launchCLI(groups string) *fakeCLI {
	return &fakeCLI{answers: map[string]string{"ssm get-parameter": `"ami-0123"`,
		"ec2 describe-subnets": `[{"vpc":"vpc-1"}]`, "ec2 describe-security-groups": groups},
		errors: map[string]error{"ec2 run-instances": &CLIError{Command: "aws ec2 run-instances",
			Err: errors.New("exit 254"), Stderr: "An error occurred (DryRunOperation)"}}}
}

func TestTheDryRunOfALaunchUsesAGroupThatTheAccountOwns(t *testing.T) {
	cli := launchCLI(`[{"id":"sg-2","name":"web"},{"id":"sg-9","name":"default"}]`)
	account := AWS{Profile: "p", Region: "us-east-1", Run: cli.run}
	check, err := account.CheckLaunch(context.Background(), "111122223333", "subnet-1", nil)
	if err != nil || !check.Allowed {
		t.Fatalf("check = %+v, %v", check, err)
	}
	var launch, groups string
	for _, call := range cli.calls {
		switch call[1] {
		case "run-instances":
			launch = strings.Join(call, " ")
		case "describe-security-groups":
			groups = strings.Join(call, " ")
		}
	}
	if !strings.Contains(groups, "Name=vpc-id,Values=vpc-1 Name=owner-id,Values=111122223333") ||
		!strings.Contains(launch, "--subnet-id subnet-1 --security-group-ids sg-9") {
		t.Fatalf("groups: %s\nlaunch: %s", groups, launch)
	}
}

func TestTheDryRunInANetworkOfAnotherAccountNeedsNotItsDefaultGroup(t *testing.T) {
	cli := launchCLI(`[]`)
	account := AWS{Profile: "p", Region: "us-east-1", Run: cli.run}
	check, err := account.CheckLaunch(context.Background(), "111122223333", "subnet-1", nil)
	if err != nil || !check.Allowed {
		t.Fatalf("check = %+v, %v", check, err)
	}
	for _, call := range cli.calls {
		launch := strings.Join(call, " ")
		if call[1] == "run-instances" && (strings.Contains(launch, "--subnet-id") ||
			strings.Contains(launch, "--security-group-ids")) {
			t.Fatalf("the dry run names a subnet without a group of this account: %s", launch)
		}
	}
	cli.errors["ec2 run-instances"] = &CLIError{Command: "aws ec2 run-instances",
		Err: errors.New("exit 254"), Stderr: "An error occurred (VPCIdNotSpecified) when " +
			"calling the RunInstances operation: No default VPC for this user"}
	if _, err := account.CheckLaunch(context.Background(), "111122223333", "subnet-1",
		nil); err == nil || !strings.Contains(err.Error(), "owns no security group in the "+
		"network of subnet-1 and has no default network") {
		t.Fatalf("err = %v, want why the dry run has no place", err)
	}
}

func TestCheckLaunchGivesAReasonWhenTheMessageCannotBeDecoded(t *testing.T) {
	cli := launchCLI(`[{"id":"sg-9","name":"default"}]`)
	cli.errors = map[string]error{
		"ec2 run-instances": &CLIError{Command: "aws ec2 run-instances", Err: errors.New("exit 254"),
			Stderr: "(UnauthorizedOperation) Encoded authorization failure message: " +
				strings.Repeat("x", 1000)},
		"sts decode-authorization-message": errors.New("AccessDenied"),
	}
	check, err := AWS{Profile: "p", Region: "us-east-1", Run: cli.run}.CheckLaunch(
		context.Background(), "111122223333", "subnet-1", nil)
	if err != nil || check.Allowed || !strings.Contains(check.Reason, "could not be decoded") {
		t.Errorf("check = %+v, %v", check, err)
	}
}
