package setup

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

const testAPIServer = "ABCDEF0123456789.gr7.us-west-2.eks.amazonaws.com"

// withResolver gives the names of the test their addresses: a name without an entry does
// not resolve.
func withResolver(t *testing.T, names map[string][]string) {
	t.Helper()
	resolve := lookupHost
	lookupHost = func(_ context.Context, host string) ([]string, error) {
		if addresses, found := names[host]; found {
			return addresses, nil
		}
		return nil, errors.New("no such host")
	}
	t.Cleanup(func() { lookupHost = resolve })
}

// clusterAccount is an account with the cluster of the environment test and the two
// interfaces of its private endpoint.
func clusterAccount(public bool) *awstest.Account {
	return &awstest.Account{
		EKSEndpoints: []awstest.EKSEndpoint{{Name: "clanker-test",
			Endpoint: "https://" + testAPIServer, VPC: "vpc-1", Public: public}},
		Interfaces: []awstest.Interface{
			{VPC: "vpc-1", IP: "10.2.0.31", Type: "interface", Status: "in-use",
				Description: "Amazon EKS clanker-test"},
			{VPC: "vpc-1", IP: "10.2.1.32", Type: "interface", Status: "in-use",
				Description: "Amazon EKS clanker-test"},
			{VPC: "vpc-1", IP: "10.2.0.40", Type: "interface", Status: "in-use",
				Description: "Amazon EKS clanker-other"},
		},
	}
}

func testAccount() AWS {
	return AWS{Profile: "p", Region: "us-west-2", SDK: NewSDK(&fakeClients{})}
}

// A private API server: the removal dials the addresses of its name, so the test does too.
func TestThePrivateAPIServerIsTestedAtTheAddressesOfItsName(t *testing.T) {
	withRoute(t)
	awstest.Start(t, clusterAccount(false))
	withResolver(t, map[string][]string{testAPIServer: {"10.2.0.31", "10.2.1.32"}})
	dial, dialed := fakeDial(map[string]error{"10.2.0.31:443": timedOut()})
	var out bytes.Buffer
	if err := testAccount().CheckClusterReach(context.Background(), dial, "test",
		&out); err != nil {
		t.Fatalf("error = %v, want none: one address answered", err)
	}
	if !slices.Equal(*dialed, []string{"tcp 10.2.0.31:443", "tcp 10.2.1.32:443"}) &&
		!slices.Equal(*dialed, []string{"tcp 10.2.1.32:443", "tcp 10.2.0.31:443"}) {
		t.Errorf("dialed = %v", *dialed)
	}
	if !strings.Contains(out.String(), "The test from this machine to the API server of "+
		"the cluster: reachable: this machine reached the private API server of "+
		"clanker-test.") {
		t.Errorf("output = %q", out.String())
	}
}

func TestTheRemovalStopsWhenThisMachineDoesNotReachThePrivateAPIServer(t *testing.T) {
	withRoute(t)
	awstest.Start(t, clusterAccount(false))
	withResolver(t, map[string][]string{testAPIServer: {"10.2.0.31"}})
	dial, _ := fakeDial(map[string]error{"10.2.0.31:443": timedOut()})
	var out bytes.Buffer
	err := testAccount().CheckClusterReach(context.Background(), dial, "test", &out)
	for _, want := range []string{"cannot reach the private API server of the EKS cluster " +
		"clanker-test", "The removal needs it", "the address ranges of the network, the " +
		"access ranges of the installation", "Nothing was changed"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
	if !strings.Contains(out.String(), "10.2.0.31:443 (the API server "+testAPIServer+
		"): no answer") {
		t.Errorf("output = %q", out.String())
	}
}

func TestAPrivateAPIServerWhoseNameDoesNotResolveStopsTheRemoval(t *testing.T) {
	awstest.Start(t, clusterAccount(false))
	withResolver(t, map[string][]string{})
	dial, dialed := fakeDial(nil)
	err := testAccount().CheckClusterReach(context.Background(), dial, "test", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "does not resolve on this machine") ||
		!strings.Contains(err.Error(), "DNS rebinding protection") {
		t.Fatalf("error = %v, want the name that does not resolve", err)
	}
	if len(*dialed) != 0 {
		t.Errorf("dialed = %v, want nothing", *dialed)
	}
}

// While the public endpoint is on, the removal takes the public path, and the test only
// says whether the private endpoint answers from this machine.
func TestWithThePublicEndpointTheTestTriesThePrivateInterfacesAndNeverStops(t *testing.T) {
	withRoute(t)
	awstest.Start(t, clusterAccount(true))
	withResolver(t, map[string][]string{})
	dial, dialed := fakeDial(map[string]error{"10.2.0.31:443": timedOut(),
		"10.2.1.32:443": timedOut()})
	var out bytes.Buffer
	if err := testAccount().CheckClusterReach(context.Background(), dial, "test",
		&out); err != nil {
		t.Fatalf("error = %v, want none: the public endpoint is on", err)
	}
	slices.Sort(*dialed)
	if !slices.Equal(*dialed, []string{"tcp 10.2.0.31:443", "tcp 10.2.1.32:443"}) {
		t.Errorf("dialed = %v, want the two interfaces of clanker-test only", *dialed)
	}
	if !strings.Contains(out.String(), "does not reach the private endpoint of the API "+
		"server of clanker-test. The removal uses the public endpoint for now") {
		t.Errorf("output = %q", out.String())
	}
}

func TestAnEnvironmentWithoutAClusterPassesAndPrintsNothing(t *testing.T) {
	awstest.Start(t, &awstest.Account{})
	dial, dialed := fakeDial(nil)
	var out bytes.Buffer
	if err := testAccount().CheckClusterReach(context.Background(), dial, "test",
		&out); err != nil || out.Len() > 0 || len(*dialed) > 0 {
		t.Fatalf("error = %v, output = %q, dialed = %v; want nothing", err, out.String(),
			*dialed)
	}
}

func TestARefusedReadOfTheClusterIsAnError(t *testing.T) {
	stand := awstest.Start(t, clusterAccount(false))
	stand.Fail("eks DescribeCluster", awstest.Error{Status: 403, Code: "AccessDeniedException",
		Message: "not allowed"})
	err := testAccount().CheckClusterReach(context.Background(), nil, "test", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "read the EKS cluster clanker-test") {
		t.Fatalf("error = %v, want the refused read", err)
	}
}
