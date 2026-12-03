package dispatch_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
)

// locatingLauncher is a silent launcher that knows the address of its runner, as the
// launcher on AWS knows the private address of the task that it started.
type locatingLauncher struct {
	launcher

	mu      sync.Mutex
	address netip.Addr
	err     error
	asked   []string
}

func (l *locatingLauncher) Locate(_ context.Context, token string) (netip.Addr, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = append(l.asked, token)
	return l.address, l.err
}

func (l *locatingLauncher) set(address string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.address, l.err = netip.MustParseAddr(address), err
}

func locatingSetup(t *testing.T) (*dispatch.Dispatcher, *locatingLauncher, *httptest.Server,
	*refusals) {
	t.Helper()
	l := &locatingLauncher{launcher: launcher{silent: true}}
	d := dispatch.New(l)
	seen := &refusals{}
	d.Refused = seen.add
	server := httptest.NewServer(d.Handler())
	t.Cleanup(server.Close)
	return d, l, server, seen
}

// refusedFirstFetch starts a job with the launcher at address, or failing with err, makes a
// first fetch that must get status with want in its body, and then lets the runner at
// 127.0.0.1 fetch the job and report. It returns the token and the runner key.
func refusedFirstFetch(t *testing.T, l *locatingLauncher, server *httptest.Server,
	d *dispatch.Dispatcher, refusal refusalCase) (string, string) {
	t.Helper()
	l.set(refusal.address, refusal.err)
	done := runInBackground(d, runbook(t, "hello", &bytes.Buffer{}))
	token := waitForLaunch(t, &l.launcher)
	status, body, runnerKey := callWithKey(t, server, token, "", http.MethodGet, "job", "")
	if status != refusal.status || runnerKey != "" || !strings.Contains(body, refusal.want) {
		t.Fatalf("the first fetch: status %d, runner key %q, body %q", status, runnerKey, body)
	}
	// The refused fetch bound nothing: the runner of the task still gets the job.
	l.set("127.0.0.1", nil)
	runnerKey = fetch(t, server, token)
	if status, _, _ := callWithKey(t, server, token, runnerKey, http.MethodPost, "job/result",
		`{"status":"ok"}`); status != http.StatusNoContent {
		t.Fatalf("the result of the runner: status %d", status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return token, runnerKey
}

// refusalCase is what the launcher says of the runner at the first fetch, and the answer
// that the fetch must get.
type refusalCase struct {
	address string
	err     error
	status  int
	want    string
}

// The test server and its client are on 127.0.0.1, so a launcher that says 192.0.2.10 stands
// for a runner task at another address than the one that sent the fetch.
func TestOnlyTheRunnerThatTheCoreStartedGetsTheJob(t *testing.T) {
	d, l, server, seen := locatingSetup(t)
	token, runnerKey := refusedFirstFetch(t, l, server, d, refusalCase{address: "192.0.2.10",
		status: http.StatusForbidden, want: "the first fetch of the job comes from " +
			"127.0.0.1, not from 192.0.2.10, the runner that the core started"})
	checkOneRefusal(t, seen.list(), token, runnerKey)
	if len(l.asked) != 2 || l.asked[0] != token || l.asked[1] != token {
		t.Errorf("Locate was asked for %d tokens, want the token of the job twice", len(l.asked))
	}
}

// checkOneRefusal checks that Refused learned of one first fetch from 127.0.0.1, and that
// its reason holds neither the token nor the runner key.
func checkOneRefusal(t *testing.T, refused []dispatch.Refusal, token, runnerKey string) {
	t.Helper()
	if len(refused) != 1 || refused[0].Request != "GET /runner/v1/job" ||
		!strings.HasPrefix(refused[0].Remote, "127.0.0.1:") ||
		strings.Contains(refused[0].Reason, token) || strings.Contains(refused[0].Reason, runnerKey) {
		t.Fatalf("Refused learned of %+v, want the one fetch from the other address", refused)
	}
}

func TestAFetchIsRefusedWhileTheCoreCannotTellWhereTheRunnerIs(t *testing.T) {
	d, l, server, seen := locatingSetup(t)
	refusedFirstFetch(t, l, server, d, refusalCase{address: "127.0.0.1",
		err: errors.New("ECS does not describe the runner task"), status: http.StatusServiceUnavailable,
		want: "the core cannot tell the address of the runner that it started for the job: " +
			"ECS does not describe the runner task"})
	if refused := seen.list(); len(refused) != 1 {
		t.Fatalf("Refused learned of %+v, want the one fetch while the address was unknown",
			refused)
	}
}

// A request with a token that opens no job never reaches the launcher.
func TestTheCoreLocatesNoRunnerForAStrangeToken(t *testing.T) {
	_, l, server, _ := locatingSetup(t)
	l.set("127.0.0.1", nil)
	if status, _ := call(t, server, "not-a-token", http.MethodGet, "job", ""); status !=
		http.StatusUnauthorized {
		t.Fatalf("a strange token: status %d, want 401", status)
	}
	if len(l.asked) != 0 {
		t.Errorf("Locate was asked %d times, want none", len(l.asked))
	}
}
