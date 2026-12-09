package setup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/api/certificatemanager/v1"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/orgpolicy/v2"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// The names of the stand-in project of the installer on Google Cloud.
const (
	gcpNetworkPath = "projects/fixture-project/global/networks/net"
	gcpSubnetPath  = "projects/fixture-project/regions/us-central1/subnetworks/apps"
	gcpComputeBase = "https://www.googleapis.com/compute/v1/"
)

// zoneServers are the name servers of the zone of the tofu stand-in.
var zoneServers = []string{"ns-cloud-a1.googledomains.com.", "ns-cloud-a2.googledomains.com.",
	"ns-cloud-a3.googledomains.com.", "ns-cloud-a4.googledomains.com."}

// gcpStage is a machine with the tofu stand-in of testdata/gcp-tofu first in PATH, a project
// of gcptest, and Keycloak behind a local server.
type gcpStage struct {
	t       *testing.T
	state   string
	project *gcptest.Project
	lines   []string
	steps   []string
	// servers is what public DNS answers for the domain, and addresses what this machine
	// resolves for a name.
	servers   []string
	addresses []string
	keycloak  *httptest.Server
	issuer    string
	installer *GCPInstaller
	core      *coreFixture
	layers    *fakeGCPLayers
}

func newGCPStage(t *testing.T) *gcpStage {
	t.Helper()
	stand, err := filepath.Abs(filepath.Join("testdata", "gcp-tofu"))
	if err != nil {
		t.Fatal(err)
	}
	s := &gcpStage{t: t, state: t.TempDir(), servers: zoneServers,
		addresses: []string{"10.20.0.5"}}
	t.Setenv("PATH", stand+string(os.PathListSeparator)+"/usr/bin"+
		string(os.PathListSeparator)+"/bin")
	t.Setenv("SRC_FIXTURE_STATE", s.state)
	s.keycloak = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {
		if r.URL.Path != "/realms/clanker/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": s.issuer})
	}))
	t.Cleanup(s.keycloak.Close)
	s.issuer = s.keycloak.URL + "/realms/clanker"
	t.Setenv("SRC_FIXTURE_IDP_URL", s.keycloak.URL)
	t.Setenv("SRC_FIXTURE_CORE_URL", "https://src-test.gcp.example.com")
	s.project = gcptest.Start(t, &gcptest.Project{ID: "fixture-project", Token: "fixture-token",
		Survey: &gcptest.Survey{Enabled: []string{vertexAPI},
			Models: []string{"gemini-3.1-pro-preview", "gemini-3.5-flash-lite"}},
		Resources: map[string][]any{"regions/us-central1/subnetworks": {appsSubnet(true)}}})
	name := s.project.CertificateName("us-central1", "clanker-test-core")
	s.project.Certificates = map[string][]*certificatemanager.Certificate{name: {
		gcptest.ManagedCertificate(name, "PROVISIONING"),
		gcptest.ManagedCertificate(name, "ACTIVE")}}
	s.installer = &GCPInstaller{
		Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-token"}),
		APIs:   s.project.URL(), Root: t.TempDir(), Wait: time.Millisecond,
		Resolve: func(context.Context, string) ([]string, error) {
			return s.addresses, nil
		},
		LookupNS:       func(context.Context, string) ([]string, error) { return s.servers, nil },
		Now:            func() time.Time { return time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC) },
		delegationTime: 20 * time.Millisecond, certificateTime: 20 * time.Millisecond,
		coreGrace: time.Second, reachTime: 50 * time.Millisecond,
		stopTime: 50 * time.Millisecond}
	s.layers = &fakeGCPLayers{project: s.project}
	s.installer.Layers = s.layers
	s.addCore()
	return s
}

// appsSubnet is the subnet of the person, with or without Private Google Access.
func appsSubnet(googleAccess bool) *compute.Subnetwork {
	return &compute.Subnetwork{Name: "apps", IpCidrRange: "10.20.0.0/20",
		Network: gcpComputeBase + gcpNetworkPath, Region: "us-central1",
		PrivateIpGoogleAccess: googleAccess}
}

func (s *gcpStage) input() GCPInstallInput {
	return GCPInstallInput{Env: "test", Project: "fixture-project", Region: "us-central1",
		Network: gcpNetworkPath, Subnet: gcpSubnetPath, Domain: "gcp.example.com",
		ProxyRange: "10.129.0.0/23"}
}

func (s *gcpStage) report() Report {
	return Report{Step: func(_ int, title string) { s.steps = append(s.steps, title) },
		Line: func(text string) { s.lines = append(s.lines, text) }}
}

func (s *gcpStage) install(in GCPInstallInput) (GCPInstallResult, error) {
	s.lines, s.steps = nil, nil
	return s.installer.Install(s.t.Context(), in, s.report())
}

func (s *gcpStage) log() string { return strings.Join(s.lines, "\n") }

func (s *gcpStage) vars() GCPHomeVars {
	s.t.Helper()
	vars, found, err := readGCPVars(filepath.Join(s.installer.Root, "test",
		"home.tfvars.json"))
	if err != nil || !found {
		s.t.Fatalf("home.tfvars.json: %v, %t", err, found)
	}
	return vars
}

func (s *gcpStage) record() gcpRecord {
	s.t.Helper()
	record, err := readGCPRecord(filepath.Join(s.installer.Root, "test", "install.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	return record
}

func (s *gcpStage) calls() string {
	s.t.Helper()
	calls, err := os.ReadFile(filepath.Join(s.state, "calls"))
	if err != nil {
		s.t.Fatal(err)
	}
	return string(calls)
}

func TestTheGCPInstallerCreatesPhaseOne(t *testing.T) {
	s := newGCPStage(t)
	result, err := s.install(s.input())
	if err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !slices.Equal(s.steps, GCPInstallSteps) {
		t.Errorf("steps = %v", s.steps)
	}
	want := GCPHomeVars{Env: "test", Project: "fixture-project", Region: "us-central1",
		Network: gcpNetworkPath, Subnet: gcpSubnetPath, ProxyRange: "10.129.0.0/23",
		Domain: "gcp.example.com", DatabaseTier: "db-g1-small", BackupDays: 7, T3Approvers: 1}
	if got := s.vars(); !reflect.DeepEqual(got, want) {
		t.Errorf("home.tfvars.json = %+v, want %+v", got, want)
	}
	record := s.record()
	if !record.Installed || record.Access != AccessNetwork || record.DenyGuard == nil ||
		!record.DenyGuard.Enabled || record.Outputs.LoadBalancer != "10.20.0.5" {
		t.Errorf("record = %+v", record)
	}
	if result.KeycloakURL != s.keycloak.URL || len(result.NameServers) != 4 ||
		result.DashboardURL != "https://src-test.gcp.example.com" {
		t.Errorf("result = %+v", result)
	}
	for _, line := range []string{"  gcp.example.com. NS ns-cloud-a1.googledomains.com.",
		"The certificate is provisioning.", "The certificate is active.",
		"This machine reached Keycloak through the load balancer",
		"No NAT gateway covers the subnet", "The stack makes the proxy-only subnet"} {
		if !strings.Contains(s.log(), line) {
			t.Errorf("the log lacks %q:\n%s", line, s.log())
		}
	}
	calls := s.calls()
	if !strings.Contains(calls, "-var-file="+filepath.Join(s.installer.Root, "test",
		"home.tfvars.json")) || !strings.Contains(calls, "tofu stack apply") {
		t.Errorf("tofu calls:\n%s", calls)
	}
	if strings.Contains(s.log(), "fixture-token") || strings.Contains(s.log(),
		"fixture-admin-password") {
		t.Error("the log shows a token or a password")
	}
}

// A network with a proxy-only subnet of another owner and a NAT that covers the subnet
// keeps both: a network has one active proxy-only subnet in a region, and a subnet is in
// one NAT gateway.
func TestTheGCPInstallerUsesTheProxySubnetAndTheNATOfTheNetwork(t *testing.T) {
	s := newGCPStage(t)
	s.project.Resources["regions/us-central1/subnetworks"] = []any{appsSubnet(true),
		&compute.Subnetwork{Name: "shared-proxy", IpCidrRange: "10.200.0.0/23",
			Network: gcpComputeBase + gcpNetworkPath, Purpose: proxyPurpose, Role: "ACTIVE"}}
	s.project.Resources["regions/us-central1/routers"] = []any{&compute.Router{Name: "edge",
		Network: gcpComputeBase + gcpNetworkPath, Nats: []*compute.RouterNat{{Name: "egress",
			SourceSubnetworkIpRangesToNat: "LIST_OF_SUBNETWORKS",
			Subnetworks: []*compute.RouterNatSubnetworkToNat{{
				Name: gcpComputeBase + gcpSubnetPath}}}}}}
	in := s.input()
	in.ProxyRange = ""
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	vars := s.vars()
	if !vars.ProxyExists || vars.ProxyRange != "10.200.0.0/23" || !vars.NATExists {
		t.Errorf("home.tfvars.json = %+v", vars)
	}
}

// policyAllowing is an effective policy that allows the values.
func policyAllowing(values ...string) *orgpolicy.GoogleCloudOrgpolicyV2Policy {
	return &orgpolicy.GoogleCloudOrgpolicyV2Policy{
		Spec: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpec{
			Rules: []*orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRule{{
				Values: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRuleStringValues{
					AllowedValues: values}}}}}
}

// Step 2 reports the organization policies that the home depends on, also the ones that
// do not stop it: the VM of Keycloak needs OS Login, a Cloud Run service with the invoker
// check off is the thing that an organization may refuse, and the runner jobs on Cloud Run
// have their VPC egress and no Binary Authorization policy.
func TestTheGCPInstallerReportsTheOrganizationPoliciesOfTheHome(t *testing.T) {
	s := newGCPStage(t)
	enforced := &orgpolicy.GoogleCloudOrgpolicyV2Policy{
		Spec: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpec{
			Rules: []*orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRule{{Enforce: true}}}}
	s.project.Survey.Policies = map[string]*orgpolicy.GoogleCloudOrgpolicyV2Policy{
		"run.managed.requireInvokerIam": enforced, "compute.requireOsLogin": enforced,
		"compute.trustedImageProjects": policyAllowing("projects/fixture-project",
			"projects/cos-cloud"),
		"run.allowedBinaryAuthorizationPolicies": policyAllowing("default")}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	for _, want := range []string{
		"Organization policy run.managed.requireInvokerIam: enforced. Blocks the home: no",
		"Organization policy compute.requireOsLogin: enforced. Blocks the home: no",
		"Organization policy compute.trustedImageProjects: allows projects/fixture-project, " +
			"projects/cos-cloud. Blocks the home: no",
		"Organization policy run.allowedVPCEgress: not set. Blocks the home: no",
		"Organization policy run.allowedBinaryAuthorizationPolicies: allows default. Blocks " +
			"the home: check (the runner jobs name no Binary Authorization policy"} {
		if !strings.Contains(s.log(), want) {
			t.Errorf("the log lacks %q:\n%s", want, s.log())
		}
	}
}

func TestTheGCPInstallerChecksTheNetworkBeforeAnything(t *testing.T) {
	cases := []struct {
		name   string
		change func(*gcpStage, *GCPInstallInput)
		want   string
	}{
		{"no Private Google Access", func(s *gcpStage, _ *GCPInstallInput) {
			s.project.Resources["regions/us-central1/subnetworks"] = []any{appsSubnet(false)}
		}, "has no Private Google Access"},
		{"a subnet smaller than /26", func(s *gcpStage, _ *GCPInstallInput) {
			small := appsSubnet(true)
			small.IpCidrRange = "10.20.0.0/27"
			s.project.Resources["regions/us-central1/subnetworks"] = []any{small}
		}, `has the range "10.20.0.0/27", and the runner jobs need a /26 or larger`},
		{"a subnet of another network", func(s *gcpStage, _ *GCPInstallInput) {
			other := appsSubnet(true)
			other.Network = gcpComputeBase + "projects/fixture-project/global/networks/other"
			s.project.Resources["regions/us-central1/subnetworks"] = []any{other}
		}, "is in the network " + gcpComputeBase +
			"projects/fixture-project/global/networks/other"},
		{"no proxy-only subnet and no range", func(_ *gcpStage, in *GCPInstallInput) {
			in.ProxyRange = ""
		}, "give a free range of 64 addresses or more with --proxy-subnet-range"},
		{"a proxy range in the subnet", func(_ *gcpStage, in *GCPInstallInput) {
			in.ProxyRange = "10.20.4.0/23"
		}, "--proxy-subnet-range 10.20.4.0/23 overlaps the subnet apps (10.20.0.0/20)"},
		{"a small proxy range", func(_ *gcpStage, in *GCPInstallInput) {
			in.ProxyRange = "10.129.0.0/27"
		}, `--proxy-subnet-range "10.129.0.0/27" is not valid`},
		{"a subnet of another region", func(_ *gcpStage, in *GCPInstallInput) {
			in.Subnet = "projects/fixture-project/regions/europe-west1/subnetworks/apps"
		}, "is in the region europe-west1, and the environment is in us-central1"},
		{"no domain", func(_ *gcpStage, in *GCPInstallInput) { in.Domain = "" },
			"give the delegated domain of the names as --dns-domain"},
		{"trusted image projects without Container-Optimized OS", func(s *gcpStage,
			_ *GCPInstallInput) {
			s.project.Survey.Policies = map[string]*orgpolicy.GoogleCloudOrgpolicyV2Policy{
				"compute.trustedImageProjects": policyAllowing("projects/fixture-project")}
		}, "compute.trustedImageProjects: the list does not trust projects/cos-cloud"},
		{"a VPC egress of Cloud Run without private ranges", func(s *gcpStage,
			_ *GCPInstallInput) {
			s.project.Survey.Policies = map[string]*orgpolicy.GoogleCloudOrgpolicyV2Policy{
				"run.allowedVPCEgress": policyAllowing("all-traffic")}
		}, "run.allowedVPCEgress: the runner jobs need the VPC egress private-ranges-only"},
		{"an unknown access", func(_ *gcpStage, in *GCPInstallInput) { in.Access = "vpn" },
			`--access "vpn" is not valid`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newGCPStage(t)
			in := s.input()
			c.change(s, &in)
			_, err := s.install(in)
			if err == nil || !strings.Contains(err.Error(), c.want) ||
				!strings.Contains(err.Error(), "step 2 of 14 (Check the inputs)") {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if _, statErr := os.Stat(filepath.Join(s.state, "calls")); statErr == nil &&
				strings.Contains(s.calls(), "plan") {
				t.Error("the run planned the stack after a failed check")
			}
		})
	}
}

// Without the right to create the IAM deny policy, the run stops until the person chooses to
// run without it. The record keeps the choice, and a later run keeps it.
func TestTheGCPInstallerRecordsTheChoiceToRunWithoutTheDenyGuard(t *testing.T) {
	s := newGCPStage(t)
	s.project.Survey.Lacking = []string{"iam.denypolicies.create"}
	s.project.Survey.Organization = "123"
	s.project.Survey.OrganizationLacking = []string{"iam.denypolicies.create"}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "--deny-guard=false") ||
		!strings.Contains(err.Error(), "roles/iam.denyAdmin") {
		t.Fatalf("err = %v", err)
	}
	in := s.input()
	in.WithoutDenyGuard = true
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	choice := s.record().DenyGuard
	if choice == nil || choice.Enabled || choice.ChosenAt != "2026-12-04T09:30:00Z" ||
		!strings.Contains(choice.Reason, "organizations/123: no") {
		t.Fatalf("the record keeps %+v", choice)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("a later run without the flag: %v", err)
	}
	if again := s.record().DenyGuard; again == nil || *again != *choice {
		t.Errorf("a later run changed the choice to %+v", again)
	}
}

// Until public DNS delegates the domain, the run stops with the records, and the next run
// goes on.
func TestTheGCPInstallerWaitsForTheDelegation(t *testing.T) {
	s := newGCPStage(t)
	s.servers = []string{"ns-1.example.net."}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 4 of 14 (Delegate the zone of the "+
		"names)") || !strings.Contains(err.Error(), "it answers ns-1.example.net.") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(s.log(), "Add these 4 NS records for gcp.example.com") {
		t.Errorf("the log has no records:\n%s", s.log())
	}
	s.servers = []string{"NS-CLOUD-A1.googledomains.com", "ns-cloud-a2.googledomains.com",
		"ns-cloud-a3.googledomains.com.", "ns-cloud-a4.googledomains.com."}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
}

func TestTheGCPInstallerReportsACertificateThatGoogleDoesNotIssue(t *testing.T) {
	s := newGCPStage(t)
	name := s.project.CertificateName("us-central1", "clanker-test-core")
	failed := gcptest.ManagedCertificate(name, "FAILED")
	failed.Managed.AuthorizationAttemptInfo = []*certificatemanager.AuthorizationAttemptInfo{{
		Domain: "src-test.gcp.example.com", FailureReason: "CONFIG",
		Details: "the CNAME record is missing"}}
	s.project.Certificates[name] = []*certificatemanager.Certificate{failed}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "Google did not issue the certificate") ||
		!strings.Contains(err.Error(), "the authorization of src-test.gcp.example.com failed "+
			"(CONFIG): the CNAME record is missing") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheGCPInstallerChecksTheIssuerOfKeycloak(t *testing.T) {
	s := newGCPStage(t)
	s.issuer = "https://elsewhere.example.com/realms/clanker"
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "with the issuer "+
		`"https://elsewhere.example.com/realms/clanker"`) {
		t.Fatalf("err = %v", err)
	}
}

// noRoute is this machine without a path into the network.
func noRoute(string) (string, error) {
	return "", errors.New("dial tcp 10.20.0.5:443: connect: no route to host")
}

// With the tunnel, this machine often has no path into the network: the run checks that
// the names resolve to the load balancer, and after phase 2 reaches the dashboard through
// the IAP tunnel to the relay port of the core, with the name and the certificate of the
// load balancer.
func TestTheGCPInstallerWithTheTunnelNeedsNoPathIntoTheNetwork(t *testing.T) {
	s := newGCPStage(t)
	s.installer.HTTP = s.networkClient(noRoute)
	relay := s.tunnel()
	in := s.input()
	in.Access = AccessTunnel
	result, err := s.install(in)
	if err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !strings.Contains(s.log(), "Both names resolve to the load balancer at 10.20.0.5") ||
		s.record().Access != AccessTunnel {
		t.Errorf("log:\n%s", s.log())
	}
	want := "This machine reached the dashboard through the IAP tunnel to port 8443 of " +
		stageCore + ": https://src-test.gcp.example.com/healthz answers 200."
	if !strings.Contains(s.log(), want) {
		t.Errorf("the log lacks %q:\n%s", want, s.log())
	}
	handshakes := relay.Handshakes()
	if len(handshakes) == 0 || handshakes[0].Query.Get("instance") != stageCore ||
		handshakes[0].Query.Get("port") != "8443" ||
		handshakes[0].Header.Get("Authorization") != "Bearer fixture-token" {
		t.Errorf("handshakes = %+v", handshakes)
	}
	if result.Access != AccessTunnel || result.Zone != "us-central1-a" ||
		result.Group != stageGroup || result.Project != "fixture-project" {
		t.Errorf("result = %+v", result)
	}
	for _, line := range []string{"Open Dashboard Through Tunnel… with the project " +
		"fixture-project, the zone us-central1-a, the group clanker-test-core",
		"clanker tunnel --cloud gcp --project fixture-project --zone us-central1-a --group " +
			"clanker-test-core --dashboard src-test.gcp.example.com --keycloak 127.0.0.1"} {
		if !strings.Contains(s.log(), line) {
			t.Errorf("the log lacks %q", line)
		}
	}
	s.addresses = []string{"10.99.0.1"}
	if _, err := s.install(s.input()); err == nil ||
		!strings.Contains(err.Error(), "resolves to 10.99.0.1, not to the load balancer") {
		t.Fatalf("a name of another address: %v", err)
	}
}

func TestTheGCPInstallerWithoutTheTunnelNeedsAPath(t *testing.T) {
	s := newGCPStage(t)
	s.installer.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (
		*http.Response, error) {
		return nil, errors.New("connect: no route to host")
	})}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "cannot reach the load balancer") ||
		!strings.Contains(err.Error(), "--access tunnel") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheGCPInstallerRefusesAPlanOfAnotherEnvironment(t *testing.T) {
	s := newGCPStage(t)
	plan := planOf(changeOf("google_dns_managed_zone.this", `["delete"]`,
		`{"id":"z","effective_labels":{"clanker_env":"prod"}}`))
	if err := os.WriteFile(filepath.Join(s.state, "plan.json"), plan, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "refused the plan of the home stack "+
		"(phase 1)") || !strings.Contains(err.Error(), "carries clanker_env=prod") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(s.calls(), "tofu stack apply") {
		t.Error("the run applied a refused plan")
	}
}

func TestTheGCPInstallerNeedsAWorkingSignIn(t *testing.T) {
	s := newGCPStage(t)
	s.installer.Tokens = failingTokens{}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "clanker gcp login") {
		t.Fatalf("err = %v", err)
	}
	s.installer.Tokens = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-token"})
	in := s.input()
	in.Env = "prod-core"
	if _, err := s.install(in); err == nil || !strings.Contains(err.Error(), "core or two "+
		"digits") {
		t.Fatalf("an environment with the part core: %v", err)
	}
}

type failingTokens struct{}

func (failingTokens) Token() (*oauth2.Token, error) {
	return nil, errors.New("oauth2: token expired and refresh token is not set")
}

// roundTripFunc is an HTTP transport of a test.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
