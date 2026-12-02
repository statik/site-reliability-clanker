package setup

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

func TestZonesOffersOnlyTheZoneThatTheParentDelegates(t *testing.T) {
	lookup := LookupNS
	t.Cleanup(func() { LookupNS = lookup })
	LookupNS = func(_ context.Context, name string) ([]*net.NS, error) {
		if name != "example.org" {
			return nil, errors.New("no such host")
		}
		return []*net.NS{{Host: "ns-2.example.net."}, {Host: "ns-1.example.net."}}, nil
	}
	awstest.Start(t, &awstest.Account{Zones: []awstest.Zone{
		{ID: "ZLIVE", Name: "example.org.",
			NameServers: []string{"ns-1.example.net.", "NS-2.example.net"}},
		{ID: "ZORPHAN", Name: "example.org.", NameServers: []string{"ns-9.example.net"}},
		{ID: "ZINSIDE", Name: "example.org.", Private: true}}})
	zones, err := AWS{Profile: "p", Region: "us-east-1", SDK: NewSDK(&fakeClients{})}.Zones(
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

// launchAccount is an account whose subnet-1 is in vpc-1, with security groups there.
func launchAccount(groups ...awstest.SecurityGroup) *awstest.Account {
	return &awstest.Account{Parameters: map[string]string{dryRunImage: "ami-0123"},
		VPCs: []awstest.VPC{{ID: "vpc-1"}}, Subnets: []awstest.Subnet{{ID: "subnet-1",
			VPC: "vpc-1"}}, SecurityGroups: groups}
}

func launchSession() AWS {
	return AWS{Profile: "p", Region: "us-east-1", SDK: NewSDK(&fakeClients{})}
}

func TestTheDryRunOfALaunchUsesAGroupThatTheAccountOwns(t *testing.T) {
	account := awstest.Start(t, launchAccount(
		awstest.SecurityGroup{ID: "sg-2", Name: "web", VPC: "vpc-1"},
		awstest.SecurityGroup{ID: "sg-9", Name: "default", VPC: "vpc-1"},
		awstest.SecurityGroup{ID: "sg-0", Name: "default", VPC: "vpc-1", Owner: "444455556666"},
		awstest.SecurityGroup{ID: "sg-1", Name: "default", VPC: "vpc-2"}))
	check, err := launchSession().CheckLaunch(context.Background(), "111122223333", "subnet-1",
		nil)
	if err != nil || !check.Allowed {
		t.Fatalf("check = %+v, %v", check, err)
	}
	launch := account.Calls("ec2 RunInstances")
	if len(launch) != 1 || launch[0].Params.Get("SubnetId") != "subnet-1" ||
		launch[0].Params.Get("SecurityGroupId.1") != "sg-9" ||
		launch[0].Params.Get("DryRun") != "true" {
		t.Fatalf("launch = %+v", launch)
	}
}

func TestTheDryRunInANetworkOfAnotherAccountNeedsNotItsDefaultGroup(t *testing.T) {
	account := awstest.Start(t, launchAccount(awstest.SecurityGroup{ID: "sg-0",
		Name: "default", VPC: "vpc-1", Owner: "444455556666"}))
	check, err := launchSession().CheckLaunch(context.Background(), "111122223333", "subnet-1",
		nil)
	if err != nil || !check.Allowed {
		t.Fatalf("check = %+v, %v", check, err)
	}
	for _, call := range account.Calls("ec2 RunInstances") {
		if call.Params.Has("SubnetId") || call.Params.Has("SecurityGroupId.1") {
			t.Fatalf("the dry run names a subnet without a group of this account: %v",
				call.Params)
		}
	}
	account.Update(func(a *awstest.Account) { a.NoDefaultVPC = true })
	if _, err := launchSession().CheckLaunch(context.Background(), "111122223333", "subnet-1",
		nil); err == nil || !strings.Contains(err.Error(), "owns no security group in the "+
		"network of subnet-1 and has no default network") {
		t.Fatalf("err = %v, want why the dry run has no place", err)
	}
}

// refusedLaunch is a session whose dry run of a launch AWS refuses with the encoded message
// of encoded, unless the launch has the tag team, and whose SDK decodes it with the
// stand-in.
func refusedLaunch(t *testing.T, encoded string) (AWS, *awstest.Account, *denialtest.Server) {
	t.Helper()
	account := launchAccount(awstest.SecurityGroup{ID: "sg-9", Name: "default", VPC: "vpc-1"})
	account.RequiredTags, account.EncodedRefusal = []string{"team"}, encoded
	standIn := denialtest.New(t)
	return AWS{Profile: "p", Region: "us-west-2", SDK: NewSDK(&fakeClients{denials: standIn})},
		awstest.Start(t, account), standIn
}

func TestCheckLaunchFindsTheTagsThatTheDecodedMessageNames(t *testing.T) {
	account, _, standIn := refusedLaunch(t, denialtest.Encoded)
	check, err := account.CheckLaunch(context.Background(), "111122223333", "subnet-1", nil)
	if err != nil || check.Allowed || !slices.Equal(check.RequiredTags,
		[]string{"example:owner", "team"}) || check.Reason != "" {
		t.Fatalf("check = %+v, %v; want the tags that the decoded message names", check, err)
	}
	if len(check.Denial) != 1 || !strings.Contains(check.Denial[0],
		"statement DenyLaunchWithoutOwner (deny), with conditions on "+
			"aws:RequestTag/example:owner") {
		t.Errorf("denial = %q, want the decoded reason", check.Denial)
	}
	if calls := standIn.Recorded(); !slices.Equal(calls, []string{"decode us-west-2"}) {
		t.Errorf("calls %q, want one decode in the region of the session", calls)
	}
	// The page gets the check as JSON: the reason, with the values of the tags, stays out.
	page, err := json.Marshal(check)
	if err != nil || strings.Contains(string(page), "platform") ||
		strings.Contains(string(page), "DenyLaunchWithoutOwner") {
		t.Errorf("the page gets %s, %v", page, err)
	}
}

func TestCheckLaunchGivesAReasonWhenTheMessageCannotBeDecoded(t *testing.T) {
	account, _, standIn := refusedLaunch(t, strings.Repeat("x", 1000))
	standIn.Change(func(s *denialtest.Server) { s.Denied = true })
	check, err := account.CheckLaunch(context.Background(), "111122223333", "subnet-1", nil)
	if err != nil || check.Allowed || !strings.Contains(check.Reason, "could not be decoded") ||
		len(check.RequiredTags) != 0 {
		t.Errorf("check = %+v, %v", check, err)
	}
}

func TestCheckLaunchWithoutAnEncodedMessageExplainsAnAuthorizationID(t *testing.T) {
	account, stand, _ := refusedLaunch(t, denialtest.Encoded)
	stand.Fail("ec2 RunInstances", awstest.Error{Status: 403, Code: "UnauthorizedOperation",
		Message: "not authorized. call the GetRequestAuthorizationDetails API with the " +
			"following authorization id: " + denialtest.ChecksID})
	check, err := account.CheckLaunch(context.Background(), "111122223333", "subnet-1", nil)
	if err != nil || check.Allowed || !strings.Contains(check.Reason, "gave no encoded "+
		"message") || len(check.Denial) != 1 ||
		!strings.Contains(check.Denial[0], "in us-west-2):") {
		t.Errorf("check = %+v, %v; want the reason of the authorization ID", check, err)
	}
}

func TestAZoneThatRoute53DoesNotFindIsRefused(t *testing.T) {
	awstest.Start(t, &awstest.Account{Zones: []awstest.Zone{{ID: "ZLIVE",
		Name: "example.org."}}})
	_, err := launchSession().PublicZone(context.Background(), "ZNONE")
	if err == nil || !strings.Contains(err.Error(), "read the zone ZNONE") ||
		!strings.Contains(err.Error(), "NoSuchHostedZone") {
		t.Fatalf("err = %v, want the zone that Route 53 does not find", err)
	}
}
