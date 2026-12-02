package setup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

func private(id, zone string) Subnet {
	return Subnet{ID: id, CIDR: "10.0.0.0/24", Zone: zone, Outbound: outboundNAT}
}

// fitNetwork is a network with private subnets in two zones.
func fitNetwork(id, cidr string, instances int, router *Router) Network {
	return Network{ID: id, Name: id, CIDR: cidr, Instances: instances, Router: router,
		Subnets: []Subnet{private(id+"-a", "zone-a"), private(id+"-a2", "zone-a"),
			private(id+"-b", "zone-b"),
			{ID: id + "-public", Zone: "zone-a", Outbound: outboundInternet}}}
}

func TestPlacePrefersANetworkThatATailscaleRouterServes(t *testing.T) {
	served := &Router{Service: "router", Routes: []string{"10.2.0.0/16"}, Covers: true}
	placement := Place([]Network{
		fitNetwork("quiet", "10.1.0.0/16", 0, nil),
		fitNetwork("served", "10.2.0.0/16", 40, served),
	})
	if placement.Mode != PlaceExisting || placement.NetworkID != "served" ||
		placement.Access != AccessTailscale {
		t.Fatalf("placement = %+v", placement)
	}
	if !slices.Equal(placement.Subnets, []string{"served-a", "served-b"}) {
		t.Fatalf("subnets = %v, want one private subnet in each of two zones", placement.Subnets)
	}
}

func TestPlaceTakesTheNetworkWithTheFewestInstances(t *testing.T) {
	partly := &Router{Service: "router", Routes: []string{"10.9.0.0/24"}, Covers: false}
	placement := Place([]Network{
		fitNetwork("busy", "10.1.0.0/16", 30, partly),
		fitNetwork("quiet", "10.2.0.0/16", 2, nil),
	})
	if placement.NetworkID != "quiet" || placement.Access != AccessNone {
		t.Fatalf("placement = %+v", placement)
	}
	if !strings.Contains(strings.Join(placement.Reasons, " "), "found no router in it. That "+
		"is fine") {
		t.Fatalf("reasons = %v, want the router as a hint", placement.Reasons)
	}
}

func TestPlacePrefersSubnetsWhoseOutboundRouteTheSurveySees(t *testing.T) {
	unseen := fitNetwork("unseen", "10.1.0.0/16", 0, nil)
	for index := range unseen.Subnets {
		if unseen.Subnets[index].private() {
			unseen.Subnets[index].Outbound = outboundUnknown
		}
	}
	transit := fitNetwork("transit", "10.2.0.0/16", 9, nil)
	transit.Subnets[0].Outbound, transit.Subnets[0].Route = outboundRouted, "tgw-1"
	placement := Place([]Network{unseen, transit})
	if placement.NetworkID != "transit" ||
		!slices.Equal(placement.Subnets, []string{"transit-a2", "transit-b"}) {
		t.Fatalf("placement = %+v, want the NAT subnets of the network whose routes it sees",
			placement)
	}
}

func TestPlaceProposesANewNetworkWhenNoneFits(t *testing.T) {
	oneZone := Network{ID: "one-zone", CIDR: "10.64.0.0/16",
		Subnets: []Subnet{private("s1", "zone-a")}}
	fallback := Network{ID: "default", CIDR: "172.31.0.0/16", Default: true,
		Subnets: []Subnet{private("s2", "zone-a"), private("s3", "zone-b")}}
	placement := Place([]Network{oneZone, fallback})
	if placement.Mode != PlaceNew || placement.NetworkID != "" {
		t.Fatalf("placement = %+v", placement)
	}
	if placement.CIDR != "10.65.0.0/22" {
		t.Fatalf("CIDR = %q, want the first range that overlaps no network", placement.CIDR)
	}
	if len(placement.Rejected) != 2 ||
		!strings.Contains(placement.Rejected[0].Reason, "1 availability") ||
		!strings.Contains(placement.Rejected[1].Reason, "default network") {
		t.Fatalf("rejected = %+v", placement.Rejected)
	}
}

func TestPlaceInAnEmptyRegionProposesANewNetwork(t *testing.T) {
	placement := Place(nil)
	if placement.Mode != PlaceNew || placement.CIDR != "10.64.0.0/22" {
		t.Fatalf("placement = %+v", placement)
	}
}

func TestPlaceSaysSoWhenNoAddressRangeIsFree(t *testing.T) {
	placement := Place([]Network{{ID: "all", CIDR: "10.0.0.0/8"}})
	if placement.Mode != PlaceNew || placement.CIDR != "" ||
		!strings.Contains(strings.Join(placement.Reasons, " "), "choose one by hand") {
		t.Fatalf("placement = %+v", placement)
	}
}

func TestASubnetWithoutARouteTableUsesTheMainTable(t *testing.T) {
	subnets := []awsSubnet{{ID: "own", VPC: "v"}, {ID: "inherits", VPC: "v"},
		{ID: "other-network", VPC: "w"}}
	tables := []awsRouteTable{
		{VPC: "v", Main: true, Gateway: "igw-1"},
		{VPC: "v", Subnets: []string{"own"}, NAT: "nat-1"},
		{VPC: "w", Main: true, Gateway: "local"},
	}
	got := outboundOf(subnets, tables)
	want := map[string]defaultRoute{"own": {outboundNAT, "nat-1"},
		"inherits": {outboundInternet, "igw-1"}, "other-network": {outboundNone, ""}}
	if !maps.Equal(got, want) {
		t.Fatalf("routes = %v, want %v", got, want)
	}
}

func TestADefaultRouteToAnEquivalentOfANATGatewayIsOutbound(t *testing.T) {
	subnets := []awsSubnet{{ID: "transit", VPC: "v"}, {ID: "instance", VPC: "v"},
		{ID: "vpn", VPC: "v"}, {ID: "firewall", VPC: "v"}, {ID: "dropped", VPC: "v"},
		{ID: "shared", VPC: "s"}}
	tables := []awsRouteTable{
		{VPC: "v", Main: true},
		{VPC: "v", Subnets: []string{"transit"}, Others: []string{"tgw-1", "", "", "", ""}},
		{VPC: "v", Subnets: []string{"instance"}, Others: []string{"", "eni-1", "i-1", "", ""}},
		{VPC: "v", Subnets: []string{"vpn"}, Gateway: "vgw-1"},
		{VPC: "v", Subnets: []string{"firewall"}, Gateway: "vpce-1"},
		{VPC: "v", Subnets: []string{"dropped"}, NAT: "nat-gone", State: "blackhole"},
	}
	got := outboundOf(subnets, tables)
	want := map[string]defaultRoute{"transit": {outboundRouted, "tgw-1"},
		"instance": {outboundRouted, "eni-1"}, "vpn": {outboundRouted, "vgw-1"},
		"firewall": {outboundRouted, "vpce-1"}, "dropped": {outboundNone, "nat-gone"},
		"shared": {outboundUnknown, ""}}
	if !maps.Equal(got, want) {
		t.Fatalf("routes = %v, want %v", got, want)
	}
}

func TestARejectionNamesTheDefaultRouteOfEachSubnet(t *testing.T) {
	public := Network{ID: "public", CIDR: "10.5.0.0/16", Subnets: []Subnet{
		{ID: "s-a", Zone: "zone-a", Outbound: outboundInternet, Route: "igw-1"},
		{ID: "s-b", Zone: "zone-b", Outbound: outboundNone, Route: "nat-gone"},
		{ID: "s-c", Zone: "zone-b", Outbound: outboundNone},
		{ID: "s-d", Zone: "zone-a", Outbound: outboundRouted, Route: "tgw-1"}}}
	reason := unfit(public)
	for _, want := range []string{"in 1 availability zones", "s-a: the internet gateway igw-1 " +
		"(public)", "s-b: nat-gone (a blackhole)", "s-c: none", "s-d: tgw-1"} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason = %q, want %q in it", reason, want)
		}
	}
}

// sharedAccount is an account that sees a network of another account: no route table and
// no router of it, and no network interface in it.
func sharedAccount() *awstest.Account {
	account := surveyAccount()
	account.VPCs = []awstest.VPC{{ID: "vpc-1", CIDR: "10.2.0.0/16",
		CIDRs: []string{"100.64.0.0/16"}, Owner: "444455556666",
		Tags: map[string]string{"Name": "shared"}}}
	account.RouteTables, account.Services, account.TaskDefinitions = nil, nil, nil
	return account
}

func TestTheSurveyOffersANetworkThatAnotherAccountSharesWithoutARouter(t *testing.T) {
	cli := accountCLI()
	awstest.Start(t, sharedAccount())
	account := AWS{Profile: "team/operator", SDK: NewSDK(&fakeClients{cli: cli})}
	found, err := account.Discover(context.Background(), "us-east-1", "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	shared := found.Networks[0]
	if !shared.Shared || shared.Router != nil ||
		!slices.Equal(shared.CIDRs, []string{"10.2.0.0/16", "100.64.0.0/16"}) {
		t.Fatalf("network = %+v", shared)
	}
	placement := found.Placement
	if placement.Mode != PlaceExisting || placement.NetworkID != "vpc-1" ||
		placement.Access != AccessNone || len(placement.Rejected) != 0 ||
		!slices.Equal(placement.Subnets, []string{"subnet-a", "subnet-b"}) {
		t.Fatalf("placement = %+v", placement)
	}
	reasons := strings.Join(placement.Reasons, " ")
	for _, want := range []string{"another account owns it", "cannot see its route tables",
		"found no router"} {
		if !strings.Contains(reasons, want) {
			t.Errorf("reasons = %q, want %q", reasons, want)
		}
	}
	awstest.Start(t, surveyAccount())
	found, err = account.Discover(context.Background(), "us-east-1", "eu-west-1")
	if err != nil || found.Networks[0].Shared {
		t.Fatalf("a network without an owner of another account is shared: %+v, %v",
			found.Networks, err)
	}
}

func TestPlaceInASharedNetworkNeedsNoRouterAndKeepsTheAccessRanges(t *testing.T) {
	awstest.Start(t, sharedAccount())
	server, handler := newServer(t, accountCLI())
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	post(t, server, handler, "/api/aws/discover", `{"profile":"team/operator","region":"eu-west-1"}`)
	code, body := post(t, server, handler, "/api/aws/place", `{"mode":"existing",
		"network":"vpc-1","access_cidrs":["192.168.40.0/24","10.8.0.0/16","10.8.0.0/16"]}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	state := server.state
	if state.RouterGroup != "" || state.Access != AccessNone ||
		!slices.Equal(state.AccessCIDRs, []string{"10.8.0.0/16", "192.168.40.0/24"}) {
		t.Fatalf("state = %+v", state)
	}
	state.ZoneID, state.Source = "ZLIVE", "/checkout"
	plan := awsPlan(state, "")
	if len(plan.Blocked) != 0 {
		t.Fatalf("blocked = %v, want nothing without a router", plan.Blocked)
	}
	for _, want := range []string{"no public address", "the address ranges of the network and " +
		"the access ranges 10.8.0.0/16, 192.168.40.0/24"} {
		if !strings.Contains(plan.Access, want) {
			t.Errorf("access = %q, want %q", plan.Access, want)
		}
	}
	for _, bad := range []string{`["10.8.0.1/16"]`, `["fd00::/56"]`, `["ten"]`} {
		code, body := post(t, server, handler, "/api/aws/place",
			`{"mode":"existing","network":"vpc-1","access_cidrs":`+bad+`}`)
		message, _ := body["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(message, "IPv4 address range") {
			t.Errorf("%s: status = %d, error = %q", bad, code, message)
		}
	}
}

func TestARouterCoversANetworkOnlyWithItsWholeRange(t *testing.T) {
	cases := []struct {
		routes []string
		want   bool
	}{
		{[]string{"10.2.0.0/16"}, true},
		{[]string{"2600:1f14::/56", "10.0.0.0/8"}, true},
		{[]string{"10.2.0.0/17"}, false},
		{[]string{"10.3.0.0/16"}, false},
		{[]string{"not a range"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if got := covers(c.routes, "10.2.0.0/16"); got != c.want {
			t.Errorf("routes %v: covers = %v, want %v", c.routes, got, c.want)
		}
	}
}

// accountCLI answers who signed in, as the account of surveyAccount.
func accountCLI() *fakeCLI {
	return &fakeCLI{answers: map[string]string{
		"sts get-caller-identity": `{"Account":"111122223333",
			"Arn":"arn:aws:sts::111122223333:assumed-role/Operator/someone"}`,
	}}
}

func argumentAfter(call []string, flag string) string {
	if at := slices.Index(call, flag); at >= 0 && at+1 < len(call) {
		return call[at+1]
	}
	return ""
}

// surveyAccount is an account with one network that a Tailscale router serves, a stopped
// service and a service without subnets of its own.
func surveyAccount() *awstest.Account {
	cluster := "arn:aws:ecs:eu-west-1:111122223333:cluster/routers"
	return &awstest.Account{
		VPCs: []awstest.VPC{{ID: "vpc-1", CIDR: "10.2.0.0/16",
			Tags: map[string]string{"Name": "apps", "owner": "platform"}}},
		Subnets: []awstest.Subnet{
			{ID: "subnet-a", VPC: "vpc-1", CIDR: "10.2.0.0/24", Zone: "zone-a"},
			{ID: "subnet-b", VPC: "vpc-1", CIDR: "10.2.1.0/24", Zone: "zone-b",
				Tags: map[string]string{"Name": "private-b"}},
			{ID: "subnet-p", VPC: "vpc-1", CIDR: "10.2.2.0/24", Zone: "zone-a"}},
		RouteTables: []awstest.RouteTable{
			{ID: "rtb-main", VPC: "vpc-1", Main: true, Default: &awstest.Route{Gateway: "igw-1"}},
			{ID: "rtb-private", VPC: "vpc-1", Subnets: []string{"subnet-a", "subnet-b"},
				Default: &awstest.Route{NAT: "nat-1"}}},
		Instances: []awstest.Instance{{ID: "i-1", VPC: "vpc-1", State: "running"},
			{ID: "i-2", VPC: "vpc-1", State: "running"},
			{ID: "i-3", VPC: "vpc-other", State: "running"},
			{ID: "i-4", VPC: "vpc-1", State: "stopped"}},
		Services: []awstest.Service{
			{Cluster: cluster, Name: "router", TaskDefinition: "task-router", Running: 1,
				Subnets: []string{"subnet-a"}, Groups: []string{"sg-router", "sg-other"}},
			{Cluster: cluster, Name: "stopped", TaskDefinition: "task-x",
				Subnets: []string{"subnet-a"}},
			{Cluster: cluster, Name: "web", TaskDefinition: "task-web", Running: 2}},
		TaskDefinitions: []awstest.TaskDefinition{{ARN: "task-router",
			Containers: []awstest.Container{{Image: "tailscale/tailscale:stable",
				Environment: map[string]string{"TS_ROUTES": "10.2.0.0/16, fd00::/56"}}}}},
		Roles:     []awstest.Role{{Name: "Operator"}},
		Decisions: map[string]string{"iam:PassRole": "implicitDeny"},
		Zones: []awstest.Zone{{ID: "ZLIVE", Name: "example.org.",
			NameServers: []string{"ns-1.example.net"}}},
	}
}

// surveyed returns the one network of surveyAccount and the calls that found it.
func surveyed(t *testing.T) (Network, []awstest.Call) {
	t.Helper()
	stand := awstest.Start(t, surveyAccount())
	account := AWS{Profile: "team/operator", SDK: NewSDK(&fakeClients{})}
	networks, err := account.Networks(context.Background(), "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 1 {
		t.Fatalf("networks = %+v", networks)
	}
	return networks[0], stand.Calls()
}

func TestNetworksJoinsTagsSubnetsRoutesAndInstances(t *testing.T) {
	apps, _ := surveyed(t)
	if apps.Name != "apps" || apps.Tags["owner"] != "platform" || apps.Instances != 2 {
		t.Fatalf("network = %+v", apps)
	}
	outbound := map[string]string{}
	for _, subnet := range apps.Subnets {
		outbound[subnet.ID] = subnet.Outbound
	}
	want := map[string]string{"subnet-a": outboundNAT, "subnet-b": outboundNAT,
		"subnet-p": outboundInternet}
	if !maps.Equal(outbound, want) {
		t.Fatalf("outbound = %v, want %v", outbound, want)
	}
}

func TestNetworksFindsTheTailscaleRouterOfARunningService(t *testing.T) {
	apps, calls := surveyed(t)
	want := Router{Service: "router", Routes: []string{"10.2.0.0/16", "fd00::/56"}, Covers: true,
		SecurityGroup: "sg-router"}
	if apps.Router == nil || !reflect.DeepEqual(*apps.Router, want) {
		t.Fatalf("router = %+v, want %+v", apps.Router, want)
	}
	tasks := 0
	for _, call := range calls {
		if call.Operation == "ecs DescribeTaskDefinition" {
			tasks++
		}
	}
	if tasks != 1 {
		t.Fatalf("%d task definitions were read: the task of the stopped service must not be", tasks)
	}
}

func TestNetworksCallsTheRegionWithTheProfile(t *testing.T) {
	_, calls := surveyed(t)
	for _, call := range calls {
		if call.Region != "eu-west-1" || call.Key != fakeProfileKey {
			t.Fatalf("call %+v is not in the region with the keys of the profile", call)
		}
	}
}

func TestRightsSimulatesThePoliciesOfTheRoleOfTheSession(t *testing.T) {
	stand := awstest.Start(t, surveyAccount())
	account := AWS{Profile: "p", Region: "us-east-1", SDK: NewSDK(&fakeClients{})}
	rights, err := account.Rights(context.Background(),
		Identity{Arn: "arn:aws:sts::111122223333:assumed-role/Operator/someone"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rights) != len(neededActions) {
		t.Fatalf("rights = %+v, want one for each of the %d actions", rights, len(neededActions))
	}
	for _, right := range rights {
		if right.Allowed == (right.Action == "iam:PassRole") {
			t.Fatalf("rights = %+v, want all but iam:PassRole allowed", rights)
		}
	}
	role := stand.Calls("iam GetRole")
	simulated := stand.Calls("iam SimulatePrincipalPolicy")
	if len(role) != 1 || role[0].Params.Get("RoleName") != "Operator" || len(simulated) < 2 ||
		simulated[0].Params.Get("PolicySourceArn") != "arn:aws:iam::111122223333:role/Operator" {
		t.Fatalf("role calls = %+v, simulations = %+v", role, simulated)
	}
}

func TestRightsOfAUserNeedNoRoleLookup(t *testing.T) {
	stand := awstest.Start(t, surveyAccount())
	_, err := AWS{Profile: "p", Region: "us-east-1", SDK: NewSDK(&fakeClients{})}.Rights(
		context.Background(), Identity{Arn: "arn:aws:iam::111122223333:user/someone"})
	if err != nil {
		t.Fatal(err)
	}
	if stand.Called("iam GetRole") {
		t.Fatal("the role of a user was looked up")
	}
}

func TestDiscoverKeepsTheNetworksWhenTheRightsAreNotKnown(t *testing.T) {
	account := surveyAccount()
	account.Regions = []string{"eu-west-1"}
	stand := awstest.Start(t, account)
	stand.Fail("iam SimulatePrincipalPolicy", awstest.Error{Status: 403, Code: "AccessDenied",
		Message: "not authorized to perform: iam:SimulatePrincipalPolicy"})
	found, err := AWS{Profile: "p", SDK: NewSDK(&fakeClients{cli: accountCLI()})}.Discover(
		context.Background(), "us-east-1", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []RegionUse{{Name: "eu-west-1", Instances: 3, Networks: 1}}
	if found.Region != "eu-west-1" || !slices.Equal(found.Regions, want) {
		t.Fatalf("regions = %+v, region = %q", found.Regions, found.Region)
	}
	if found.Placement.NetworkID != "vpc-1" || found.Placement.Access != AccessTailscale {
		t.Fatalf("placement = %+v", found.Placement)
	}
	if found.Rights != nil || !strings.Contains(found.RightsError, "AccessDenied") {
		t.Fatalf("rights = %v, error = %q", found.Rights, found.RightsError)
	}
}

func TestDiscoverStopsWhenTheSessionExpired(t *testing.T) {
	cli := &fakeCLI{errors: map[string]error{
		"sts get-caller-identity": errors.New("the SSO session has expired")}}
	_, err := AWS{Profile: "p", Run: cli.run, SDK: NewSDK(&fakeClients{cli: cli})}.Discover(context.Background(), "us-east-1", "")
	if !errors.Is(err, ErrNeedsLogin) {
		t.Fatalf("error = %v, want ErrNeedsLogin", err)
	}
}

func TestDiscoverRefusesNamesThatAreNotNames(t *testing.T) {
	cli := &fakeCLI{}
	cases := []struct{ profile, region string }{
		{"--endpoint-url=http://evil", ""}, {"", ""}, {"p", "us-east-1; rm"}, {"-p", "us-east-1"}}
	for _, c := range cases {
		account := AWS{Profile: c.profile, Run: cli.run, SDK: NewSDK(&fakeClients{cli: cli})}
		_, err := account.Discover(context.Background(), "us-east-1", c.region)
		if err == nil {
			t.Errorf("profile %q, region %q: no error", c.profile, c.region)
		}
	}
	if len(cli.calls) != 0 {
		t.Fatalf("the CLI was called: %v", cli.calls)
	}
}

func TestAProfileNameCanHaveASlash(t *testing.T) {
	if !profilePattern.MatchString("Team-Name/PowerUser") {
		t.Fatal("a profile name with a slash was refused")
	}
}

func TestTheWizardServesTheDiscovery(t *testing.T) {
	awstest.Start(t, surveyAccount())
	server, handler := newServer(t, accountCLI())
	code, body := post(t, server, handler, "/api/aws/discover",
		`{"profile":"team/operator","region":"eu-west-1"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	placement, _ := body["placement"].(map[string]any)
	if body["region"] != "eu-west-1" || placement["network_id"] != "vpc-1" {
		t.Fatalf("body = %v", body)
	}
	code, _ = post(t, server, handler, "/api/aws/discover",
		`{"profile":"p","region":"nowhere"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("status for a region that is not a region = %d", code)
	}
}

// post sends a request of the browser to the wizard.
func post(t *testing.T, server *Server, handler http.Handler, path, body string) (
	int, map[string]any) {
	t.Helper()
	return request(t, handler, server.Token(), http.MethodPost, path, body)
}

// surveyedServer is a wizard that surveyed the account of surveyAccount, which cfg can
// change first.
func surveyedServer(t *testing.T, cfg func(*awstest.Account)) (*Server, http.Handler) {
	t.Helper()
	account := surveyAccount()
	if cfg != nil {
		cfg(account)
	}
	awstest.Start(t, account)
	server, handler := newServer(t, accountCLI())
	code, body := post(t, server, handler, "/api/aws/discover",
		`{"profile":"team/operator","region":"eu-west-1"}`)
	if code != http.StatusOK {
		t.Fatalf("survey: status = %d, body = %v", code, body)
	}
	return server, handler
}

func TestPlaceRecordsANetworkOfTheSurvey(t *testing.T) {
	server, handler := surveyedServer(t, nil)
	code, body := post(t, server, handler, "/api/aws/place",
		`{"mode":"existing","network":"vpc-1"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	want := State{Region: "eu-west-1", PlaceMode: PlaceExisting, Network: "vpc-1",
		Subnets: []string{"subnet-a", "subnet-b"}, Access: AccessTailscale,
		RouterGroup: "sg-router"}
	if !reflect.DeepEqual(server.state, want) {
		t.Fatalf("state = %+v, want %+v", server.state, want)
	}
	saved, err := os.ReadFile(server.statePath())
	if err != nil || !strings.Contains(string(saved), `"network": "vpc-1"`) {
		t.Fatalf("saved state = %s, error = %v", saved, err)
	}
}

func TestPlaceRecordsANewNetworkWithTheFreeRange(t *testing.T) {
	server, handler := surveyedServer(t, nil)
	code, body := post(t, server, handler, "/api/aws/place",
		`{"mode":"new","network":"vpc-1"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	want := State{Region: "eu-west-1", PlaceMode: PlaceNew, NetworkCIDR: "10.64.0.0/22",
		Access: AccessNone}
	if !reflect.DeepEqual(server.state, want) {
		t.Fatalf("state = %+v, want %+v", server.state, want)
	}
}

func TestPlaceRefusesWhatTheSurveyDoesNotAllow(t *testing.T) {
	onlyPublic := func(account *awstest.Account) {
		account.RouteTables = account.RouteTables[:1]
		account.VPCs = []awstest.VPC{{ID: "vpc-1", CIDR: "10.0.0.0/8"}}
	}
	server, handler := surveyedServer(t, onlyPublic)
	cases := []struct{ body, want string }{
		{`{"mode":"existing","network":"vpc-1"}`, "0 availability zones"},
		{`{"mode":"existing","network":"vpc-9"}`, "not in the survey"},
		{`{"mode":"new"}`, "no address range is free"},
		{`{"mode":"somewhere"}`, "does not exist"},
	}
	for _, c := range cases {
		code, body := post(t, server, handler, "/api/aws/place", c.body)
		message, _ := body["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(message, c.want) {
			t.Errorf("%s: status = %d, error = %q, want %q", c.body, code, message, c.want)
		}
	}
	if server.state.PlaceMode != "" {
		t.Fatalf("a refused choice was recorded: %+v", server.state)
	}
}

func TestPlaceNeedsASurvey(t *testing.T) {
	server, handler := newServer(t, accountCLI())
	code, body := post(t, server, handler, "/api/aws/place",
		`{"mode":"existing","network":"vpc-1"}`)
	message, _ := body["error"].(string)
	if code != http.StatusBadRequest || !strings.Contains(message, "survey the account") {
		t.Fatalf("status = %d, body = %v", code, body)
	}
}

func TestSignInWithoutARegionForgetsTheSurveyAndThePlace(t *testing.T) {
	server, handler := surveyedServer(t, nil)
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	post(t, server, handler, "/api/aws/place", `{"mode":"new"}`)
	code, body := post(t, server, handler, "/api/aws/signin",
		`{"profile":"team/operator","region":""}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	if server.state.Account != "111122223333" || server.state.PlaceMode != "" || server.found != nil {
		t.Fatalf("state = %+v, survey kept = %v", server.state, server.found != nil)
	}
	code, _ = post(t, server, handler, "/api/aws/place", `{"mode":"new"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("a place without a new survey: status = %d", code)
	}
}

func TestRegionsListsEveryEnabledRegionTheMostUsedFirst(t *testing.T) {
	account := &awstest.Account{Regions: []string{"ap-south-1", "eu-west-1", "us-east-1"},
		VPCs: []awstest.VPC{{Region: "eu-west-1", ID: "vpc-e1"}, {Region: "eu-west-1",
			ID: "vpc-e2"}, {Region: "eu-west-1", ID: "vpc-e0", Default: true},
			{Region: "us-east-1", ID: "vpc-u1"}}}
	for index := range 7 {
		account.Instances = append(account.Instances, awstest.Instance{Region: "eu-west-1",
			ID: fmt.Sprintf("i-%d", index), VPC: "vpc-e1", State: "running"})
	}
	account.Instances = append(account.Instances, awstest.Instance{Region: "us-east-1",
		ID: "i-stopped", VPC: "vpc-u1", State: "stopped"})
	awstest.Start(t, account)
	regions, err := AWS{Profile: "p", SDK: NewSDK(&fakeClients{})}.Regions(
		context.Background(), "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []RegionUse{{Name: "eu-west-1", Instances: 7, Networks: 2},
		{Name: "us-east-1", Networks: 1}, {Name: "ap-south-1"}}
	if !slices.Equal(regions, want) {
		t.Fatalf("regions = %+v, want %+v", regions, want)
	}
	if got := mostUsed([]RegionUse{{Name: "ap-south-1"}}, "us-east-1"); got != "us-east-1" {
		t.Fatalf("the region of an account that holds nothing = %q, want the fallback", got)
	}
}

func TestAFailedLoginSaysWhatToDoForAProfileOfAnotherTool(t *testing.T) {
	cli := &fakeCLI{errors: map[string]error{"sso login": errors.New("no sso_start_url")}}
	err := AWS{Profile: "team/operator", Run: cli.run}.Login(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sign in with that tool") ||
		!strings.Contains(err.Error(), "no sso_start_url") {
		t.Fatalf("error = %v", err)
	}
}
