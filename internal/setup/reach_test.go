package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// fakeDial answers each address with its error; an address without one connects.
func fakeDial(answers map[string]error) (Dialer, *[]string) {
	var mu sync.Mutex
	dialed := []string{}
	return func(_ context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, network+" "+address)
		mu.Unlock()
		if err := answers[address]; err != nil {
			return nil, err
		}
		client, server := net.Pipe()
		server.Close()
		return client, nil
	}, &dialed
}

func refused() error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect",
		syscall.ECONNREFUSED)}
}

func timedOut() error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}
}

func withRoute(t *testing.T) {
	t.Helper()
	explain := explainRoute
	explainRoute = func(ip string) string { return "this machine sends to " + ip + " on utun9" }
	t.Cleanup(func() { explainRoute = explain })
}

func TestProbeSaysReachableNotReachableOrNothingToProbe(t *testing.T) {
	withRoute(t)
	targets := []probeTarget{{IP: "10.2.0.10", Kind: "an interface endpoint"},
		{IP: "10.2.1.20", Kind: "a load balancer"}}
	cases := []struct {
		name    string
		answers map[string]error
		targets []probeTarget
		status  string
		texts   []string
	}{
		{"one connects", map[string]error{"10.2.0.10:443": timedOut()}, targets, ReachYes,
			[]string{"10.2.1.20:443 (a load balancer): answered", "10.2.0.10:443 (an " +
				"interface endpoint): no answer"}},
		{"a refusal shows the route", map[string]error{"10.2.0.10:443": refused(),
			"10.2.1.20:443": timedOut()}, targets, ReachYes,
			[]string{"refused the connection, so the route works"}},
		{"no answer", map[string]error{"10.2.0.10:443": timedOut(),
			"10.2.1.20:443": errors.New("connect: no route to host")}, targets, ReachNo,
			[]string{unreachableText, "no route to host"}},
		{"nothing", nil, nil, ReachNothing, []string{"nothing to probe in this network"}},
	}
	for _, c := range cases {
		dial, dialed := fakeDial(c.answers)
		reach := probe(context.Background(), dial, c.targets)
		text := strings.Join(append(reach.Tried, reach.Text), "\n")
		if reach.Status != c.status {
			t.Errorf("%s: status = %q, want %q: %s", c.name, reach.Status, c.status, text)
		}
		for _, want := range c.texts {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q lacks %q", c.name, text, want)
			}
		}
		if len(*dialed) != len(c.targets) {
			t.Errorf("%s: dialed %v", c.name, *dialed)
		}
		if len(c.targets) > 0 && reach.Route != "this machine sends to 10.2.0.10 on utun9" {
			t.Errorf("%s: route = %q", c.name, reach.Route)
		}
	}
}

func TestProbeTestsEndpointsAndLoadBalancersOfTheChosenSubnetsFirst(t *testing.T) {
	in := func(ip, kind, description, subnet string) awstest.Interface {
		return awstest.Interface{VPC: "vpc-1", IP: ip, Type: kind, Description: description,
			Subnet: subnet, Status: "in-use"}
	}
	stand := awstest.Start(t, &awstest.Account{Interfaces: []awstest.Interface{
		in("10.2.9.1", "interface", "an instance", "subnet-a"),
		in("10.2.9.2", "vpc_endpoint", "", "subnet-other"),
		in("10.2.9.3", "interface", "ELB app/web/1", "subnet-b"),
		in("10.2.9.4", "vpc_endpoint", "", "subnet-a"),
		in("", "interface", "no address", "subnet-a"),
		{VPC: "vpc-1", IP: "10.2.9.5", Type: "interface", Status: "available"},
		{VPC: "vpc-2", IP: "10.3.9.1", Type: "vpc_endpoint", Status: "in-use"}}})
	account := AWS{Profile: "p", Region: "eu-west-1", SDK: NewSDK(&fakeClients{})}
	targets, err := account.probeTargets(context.Background(), "vpc-1",
		[]string{"subnet-a", "subnet-b"})
	if err != nil {
		t.Fatal(err)
	}
	want := []probeTarget{{"10.2.9.4", "an interface endpoint"}, {"10.2.9.3", "a load balancer"},
		{"10.2.9.1", "a network interface"}}
	if !slices.Equal(targets, want) {
		t.Fatalf("targets = %v, want %v", targets, want)
	}
	if call := stand.Calls()[0]; call.Region != "eu-west-1" {
		t.Fatalf("call = %+v", call)
	}
	stand.Fail("ec2 DescribeNetworkInterfaces", awstest.Error{Status: 403,
		Code: "UnauthorizedOperation", Message: "AccessDenied"})
	reach := account.probeNetwork(context.Background(), nil, "vpc-1", nil)
	if reach.Status != ReachNothing || !strings.Contains(reach.Text, "AccessDenied") {
		t.Fatalf("reach = %+v, want nothing to probe with the reason", reach)
	}
}

func TestTheWizardTestsANetworkAndTheReviewShowsTheResult(t *testing.T) {
	withRoute(t)
	cli := accountCLI()
	account := sharedAccount()
	account.Interfaces = []awstest.Interface{{VPC: "vpc-1", IP: "10.2.0.10",
		Type: "vpc_endpoint", Subnet: "subnet-a", Status: "in-use"}}
	awstest.Start(t, account)
	dial, dialed := fakeDial(map[string]error{"10.2.0.10:443": timedOut()})
	server, err := New(context.Background(), Config{DataDir: t.TempDir(), Version: "v9.9.9",
		DashboardURL: "http://127.0.0.1:1", CLI: cli.run, Dial: dial,
		Clients: &fakeClients{cli: cli}})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	post(t, server, handler, "/api/target", `{"target":"aws","env":"prod"}`)
	code, body := post(t, server, handler, "/api/aws/probe", `{"network":"vpc-1"}`)
	if code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "survey") {
		t.Fatalf("a test before the survey: status = %d, body = %v", code, body)
	}
	// The test of a network uses the sign-in, as the survey does after it.
	post(t, server, handler, "/api/aws/signin", `{"profile":"team/operator","region":""}`)
	post(t, server, handler, "/api/aws/discover", `{"region":"eu-west-1"}`)
	code, body = post(t, server, handler, "/api/aws/probe", `{"network":"vpc-1"}`)
	if code != http.StatusOK || body["status"] != ReachNo || body["text"] != unreachableText {
		t.Fatalf("status = %d, body = %v", code, body)
	}
	if !slices.Equal(*dialed, []string{"tcp 10.2.0.10:443"}) {
		t.Fatalf("dialed = %v", *dialed)
	}
	code, body = post(t, server, handler, "/api/aws/place", `{"mode":"existing","network":"vpc-1"}`)
	if code != http.StatusOK || server.state.Reach == nil || server.state.Reach.Status != ReachNo {
		t.Fatalf("status = %d, body = %v, state = %+v", code, body, server.state)
	}
	if plan := server.awsPlan(server.state); !strings.Contains(plan.Access, "The test from this "+
		"machine: "+unreachableText+".") {
		t.Fatalf("access = %q", plan.Access)
	}
}

// identityRun is a run of the installer after phase 1, with the outputs of a Keycloak at
// the issuer.
func identityRun(issuer string, client *http.Client) (*installRun, *[]string) {
	lines := []string{}
	run := &installRun{Installer: &Installer{HTTP: client, Wait: time.Millisecond},
		out: &lineWriter{send: func(line string) { lines = append(lines, line) }}}
	run.record.Outputs = HomeOutputs{CoreURL: "https://src-prod.example.org",
		OIDCIssuer: issuer}
	run.Resolve = func(_ context.Context, host string) ([]string, error) {
		if host == "127.0.0.1" || host == "src-prod.example.org" {
			return []string{"127.0.0.1"}, nil
		}
		return nil, errors.New("no such host")
	}
	return run, &lines
}

func TestKeycloakIsReachedOverTLSThroughTheLoadBalancer(t *testing.T) {
	var answered atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answered.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, `{"issuer":"https://%s/realms/clanker"}`, r.Host)
	}))
	defer server.Close()
	run, lines := identityRun(server.URL+"/realms/clanker", server.Client())
	if err := run.checkIdentity(context.Background()); err != nil {
		t.Fatal(err)
	}
	log := strings.Join(*lines, "\n")
	if !strings.Contains(log, "src-prod.example.org is 127.0.0.1.") ||
		!strings.Contains(log, "This machine reached Keycloak through the load balancer: "+
			server.URL+"/realms/clanker/.well-known/openid-configuration (127.0.0.1) answers.") {
		t.Fatalf("log = %s", log)
	}
}

func TestTheCheckOfKeycloakSaysWhatFailed(t *testing.T) {
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer unavailable.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"issuer":"https://elsewhere.example.org/realms/clanker"}`)
	}))
	defer other.Close()
	// The handshakes that this machine refuses are the point of the case: the server does
	// not log them.
	tls := httptest.NewUnstartedServer(http.NotFoundHandler())
	tls.Config.ErrorLog = log.New(io.Discard, "", 0)
	tls.StartTLS()
	defer tls.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	cases := []struct {
		name, issuer string
		want         []string
	}{
		{"keycloak is not healthy", unavailable.URL + "/realms/clanker", []string{
			"reached the load balancer at 127.0.0.1 (127.0.0.1), so the path works",
			"HTTP 503", "CloudWatch Logs"}},
		{"another issuer", other.URL + "/realms/clanker", []string{
			`with the issuer "https://elsewhere.example.org/realms/clanker"`}},
		{"no route", closed.URL + "/realms/clanker", []string{
			"cannot reach the load balancer at 127.0.0.1 (127.0.0.1)", "connection refused",
			"--access-cidr", "goes on from this check"}},
		{"a certificate that this machine does not trust", tls.URL + "/realms/clanker",
			[]string{"TLS handshake with 127.0.0.1 (127.0.0.1) failed", "proxy"}},
		{"a name that does not resolve", "https://src-prod-idp.example.org/realms/clanker",
			[]string{"src-prod-idp.example.org does not resolve from this machine",
				"DNS resolver of this machine"}},
	}
	for _, c := range cases {
		run, _ := identityRun(c.issuer, nil)
		err := run.checkIdentity(context.Background())
		for _, want := range c.want {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: err = %v, want %q", c.name, err, want)
			}
		}
	}
}

func TestHomeTfvarsKeepsTheAccessRangesAndAnOptionalRouter(t *testing.T) {
	path := t.TempDir() + "/home.tfvars"
	in := HomeVars{Env: "prod", Region: "us-west-2", Network: "vpc-1",
		Subnets: []string{"subnet-a", "subnet-b"}, ZoneID: "Z1", Tags: map[string]string{},
		AccessCIDRs: []string{"10.8.0.0/16", "192.168.40.0/24"}}
	if err := WriteHomeVars(path, in); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(path)
	if strings.Contains(string(written), "router_security_group_id") ||
		!strings.Contains(string(written), `access_cidrs = ["10.8.0.0/16", "192.168.40.0/24"]`) {
		t.Fatalf("home.tfvars = %s", written)
	}
	out, _, err := ReadHomeVars(path)
	if err != nil || out.RouterGroup != "" || !slices.Equal(out.AccessCIDRs, in.AccessCIDRs) {
		t.Fatalf("read back %+v, %v", out, err)
	}
}

func TestTheInputsKeepTheRouterAndTheRangesOnlyForTheSameNetwork(t *testing.T) {
	saved := HomeVars{Network: "vpc-1", RouterGroup: "sg-router",
		AccessCIDRs: []string{"10.8.0.0/16"}}
	cases := []struct {
		name   string
		in     InstallInput
		router string
		ranges []string
	}{
		{"nothing given", InstallInput{}, "sg-router", []string{"10.8.0.0/16"}},
		{"the same network", InstallInput{Network: "vpc-1"}, "sg-router", []string{"10.8.0.0/16"}},
		{"another network", InstallInput{Network: "vpc-2"}, "", nil},
		{"new ranges", InstallInput{AccessCIDRs: []string{"172.16.0.0/12"}}, "sg-router",
			[]string{"172.16.0.0/12"}},
		{"no ranges", InstallInput{AccessCIDRs: []string{}}, "sg-router", []string{}},
	}
	for _, c := range cases {
		vars := merge(c.in, saved)
		if vars.RouterGroup != c.router || !slices.Equal(vars.AccessCIDRs, c.ranges) ||
			(c.ranges != nil) != (vars.AccessCIDRs != nil) {
			t.Errorf("%s: router %q, ranges %#v", c.name, vars.RouterGroup, vars.AccessCIDRs)
		}
	}
}

func TestTheRegionOfTheCommandIsTheDefaultOfTheSignIn(t *testing.T) {
	if _, err := New(context.Background(), Config{DataDir: t.TempDir(),
		Region: "nowhere"}); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Fatalf("err = %v, want the region refused", err)
	}
	server, err := New(context.Background(), Config{DataDir: t.TempDir(), Region: "us-west-2",
		DashboardURL: "http://127.0.0.1:1", CLI: accountCLI().run})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	_, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if state["default_region"] != "us-west-2" {
		t.Fatalf("default region = %v", state["default_region"])
	}
	server.cfg.Region = ""
	server.state.Region = "eu-central-1"
	_, state = request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if state["default_region"] != "eu-central-1" {
		t.Fatalf("default region without the flag = %v, want the saved region",
			state["default_region"])
	}
}
