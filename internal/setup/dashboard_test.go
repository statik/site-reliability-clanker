package setup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// awsInstalled is setup.json of a wizard that installed test-env on AWS with its control
// plane at dashboard. Its sign-in on the access portal ended with the last start.
func awsInstalled(dashboard string) string {
	return `{"target":"aws","env":"test-env","sign_in":"portal","region":"us-west-2",
  "account":"111122223333","installed":true,"result":{"dashboard_url":"` + dashboard + `",
  "admin_email":"admin@src-test-env-idp.example.com",
  "approver_email":"approver@src-test-env-idp.example.com","weekly_usd":12.5}}`
}

// fakeDashboard stands in for a control plane: it answers each path with the status of
// its path, names release on /healthz when it is set, and records the paths it was asked.
type fakeDashboard struct {
	*httptest.Server
	status  atomic.Int64
	release string
	mu      sync.Mutex
	paths   []string
}

func newFakeDashboard(t *testing.T, status int, release string) *fakeDashboard {
	t.Helper()
	dashboard := &fakeDashboard{release: release}
	dashboard.status.Store(int64(status))
	dashboard.Server = httptest.NewServer(http.HandlerFunc(dashboard.serve))
	t.Cleanup(dashboard.Close)
	return dashboard
}

func (d *fakeDashboard) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.paths = append(d.paths, r.URL.Path)
	d.mu.Unlock()
	if d.release != "" && r.URL.Path == "/healthz" {
		w.Header().Set(release.VersionHeader, d.release)
	}
	w.WriteHeader(int(d.status.Load()))
}

func (d *fakeDashboard) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string{}, d.paths...)
}

// wizardFor is a new start of the wizard on saved, with the control plane of this machine
// at local. The returned caller records each call of STS.
func wizardFor(t *testing.T, saved, local string) (*Server, http.Handler, *fakeCaller) {
	t.Helper()
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "setup.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	caller := &fakeCaller{}
	server, err := New(context.Background(), Config{DataDir: data, Version: "v9.9.9",
		DashboardURL: local, Clients: &fakeClients{caller: caller},
		AWSRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	return server, handler, caller
}

func askState(t *testing.T, server *Server, handler http.Handler, query string) map[string]any {
	t.Helper()
	code, body := request(t, handler, server.Token(), http.MethodGet, "/api/state"+query, "")
	if code != http.StatusOK {
		t.Fatalf("/api/state%s: status %d, %v", query, code, body)
	}
	return body
}

// checkDashboard compares the fields of the control plane in the state with url, up and
// version, and checks that dashboard_error contains failure, or is empty when failure is.
func checkDashboard(t *testing.T, state map[string]any, url string, up bool, version,
	failure string) {
	t.Helper()
	reason, _ := state["dashboard_error"].(string)
	if state["dashboard_url"] != url || state["dashboard_up"] != up ||
		state["dashboard_version"] != version {
		t.Errorf("dashboard: url %v, up %v, version %v; want %s, %v, %q", state["dashboard_url"],
			state["dashboard_up"], state["dashboard_version"], url, up, version)
	}
	if (failure == "") != (reason == "") || !strings.Contains(reason, failure) {
		t.Errorf("dashboard_error = %q, want %q", reason, failure)
	}
}

func TestStateDescribesTheControlPlaneOnAWSThatAnswers(t *testing.T) {
	aws := newFakeDashboard(t, http.StatusOK, "v1.4.0")
	local := newFakeDashboard(t, http.StatusOK, "")
	server, handler, caller := wizardFor(t, awsInstalled(aws.URL), local.URL)
	if server.signedIn() {
		t.Fatal("the restarted wizard is signed in; the test needs a sign-in that ended")
	}
	state := askState(t, server, handler, "")
	checkDashboard(t, state, aws.URL, true, "v1.4.0", "")
	if state["signed_in"] != false {
		t.Errorf("signed_in = %v, want false", state["signed_in"])
	}
	if got := strings.Join(aws.asked(), ","); got != "/healthz" {
		t.Errorf("the control plane on AWS was asked for %q, want /healthz", got)
	}
	if got := local.asked(); len(got) != 0 {
		t.Errorf("the control plane of this machine was asked for %v", got)
	}
	if len(caller.calls) != 0 {
		t.Errorf("the check called AWS: %v", caller.calls)
	}
}

func TestStateSaysWhyTheControlPlaneOnAWSDoesNotAnswer(t *testing.T) {
	unhealthy := newFakeDashboard(t, http.StatusServiceUnavailable, "v1.4.0")
	closed := newFakeDashboard(t, http.StatusOK, "")
	closed.Close()
	for name, c := range map[string]struct{ url, want string }{
		"unhealthy": {unhealthy.URL, "the load balancer answered HTTP 503"},
		"no answer": {closed.URL, "connect"},
	} {
		t.Run(name, func(t *testing.T) {
			server, handler, _ := wizardFor(t, awsInstalled(c.url), "http://127.0.0.1:1")
			checkDashboard(t, askState(t, server, handler, ""), c.url, false, "", c.want)
		})
	}
}

func TestStateKeepsTheCheckOfAWSForSecondsAndFreshChecksAgain(t *testing.T) {
	aws := newFakeDashboard(t, http.StatusOK, "")
	server, handler, _ := wizardFor(t, awsInstalled(aws.URL), "http://127.0.0.1:1")
	checkDashboard(t, askState(t, server, handler, ""), aws.URL, true, "", "")
	aws.status.Store(http.StatusBadGateway)
	checkDashboard(t, askState(t, server, handler, ""), aws.URL, true, "", "")
	if got := len(aws.asked()); got != 1 {
		t.Errorf("two states in a row asked /healthz %d times, want once", got)
	}
	checkDashboard(t, askState(t, server, handler, "?fresh=1"), aws.URL, false, "",
		"HTTP 502")
	aws.status.Store(http.StatusOK)
	checkDashboard(t, askState(t, server, handler, "?fresh=1"), aws.URL, true, "", "")
}

func TestStateHasNoControlPlaneOnAWSBeforeTheInstallationEnds(t *testing.T) {
	local := newFakeDashboard(t, http.StatusOK, "")
	saved := `{"target":"aws","env":"test-env","sign_in":"portal","region":"us-west-2",
  "account":"111122223333"}`
	server, handler, _ := wizardFor(t, saved, local.URL)
	checkDashboard(t, askState(t, server, handler, "?fresh=1"), "", false, "", "")
	if got := local.asked(); len(got) != 0 {
		t.Errorf("the control plane of this machine was asked for %v", got)
	}
}

func TestStateDescribesTheControlPlaneOfThisMachineForTheLocalTarget(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		up     bool
	}{"up": {http.StatusOK, true}, "down": {http.StatusServiceUnavailable, false}} {
		t.Run(name, func(t *testing.T) {
			local := newFakeDashboard(t, c.status, "v1.4.0")
			server, handler, _ := wizardFor(t,
				`{"target":"local","env":"local","operator":"Sam Lee","deployed":true}`, local.URL)
			checkDashboard(t, askState(t, server, handler, ""), local.URL, c.up, "", "")
			if got := strings.Join(local.asked(), ","); got != "/api/v1/work-items" {
				t.Errorf("the control plane of this machine was asked for %q", got)
			}
		})
	}
}
