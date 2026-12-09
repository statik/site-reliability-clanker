package dispatch_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/runner"
)

// verifyingLauncher is a silent launcher that checks the proof of its runner, as the launcher
// on Google Cloud checks the ID token and the execution of the Cloud Run job that it started.
type verifyingLauncher struct {
	launcher

	mu    sync.Mutex
	err   error
	asked []verifyCall
}

// verifyCall is what Verify was asked: the token and the identity headers of the fetch.
type verifyCall struct {
	token, identity, execution string
}

func (v *verifyingLauncher) Verify(_ context.Context, token string, r *http.Request) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.asked = append(v.asked, verifyCall{token: token,
		identity:  r.Header.Get(jobspec.RunnerIdentityHeader),
		execution: r.Header.Get(jobspec.RunnerExecutionHeader)})
	return v.err
}

func (v *verifyingLauncher) set(err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.err = err
}

func (v *verifyingLauncher) calls() []verifyCall {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]verifyCall(nil), v.asked...)
}

func verifyingSetup(t *testing.T) (*dispatch.Dispatcher, *verifyingLauncher, *httptest.Server,
	*refusals) {
	t.Helper()
	v := &verifyingLauncher{launcher: launcher{silent: true}}
	d := dispatch.New(v)
	seen := &refusals{}
	d.Refused = seen.add
	server := httptest.NewServer(d.Handler())
	t.Cleanup(server.Close)
	return d, v, server, seen
}

// fetchWith makes a first fetch of the job of token with the headers of header and returns
// the status, the body and the runner key of the answer.
func fetchWith(t *testing.T, server *httptest.Server, token string,
	header http.Header) (int, string, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/runner/v1/job", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answer), response.Header.Get(jobspec.RunnerKeyHeader)
}

// proof is the identity headers of a runner on Google Cloud.
func proof(idToken, execution string) http.Header {
	header := http.Header{}
	header.Set(jobspec.RunnerIdentityHeader, idToken)
	header.Set(jobspec.RunnerExecutionHeader, execution)
	return header
}

// verifyCase is the verdict of the Verifier at the first fetch, and the answer that the
// fetch must get.
type verifyCase struct {
	err    error
	status int
	want   string
}

// refusedVerifiedFetch starts a job, makes a first fetch that the Verifier refuses with the
// answer of refusal, and then lets a fetch that the Verifier accepts have the job and report.
// It returns the token and the runner key.
func refusedVerifiedFetch(t *testing.T, d *dispatch.Dispatcher, v *verifyingLauncher,
	server *httptest.Server, refusal verifyCase) (string, string) {
	t.Helper()
	v.set(refusal.err)
	done := runInBackground(d, runbook(t, "hello", &bytes.Buffer{}))
	token := waitForLaunch(t, &v.launcher)
	status, body, runnerKey := fetchWith(t, server, token, proof("id-token-of-a-stranger",
		"applier-10-x2k9p"))
	if status != refusal.status || runnerKey != "" || !strings.Contains(body, refusal.want) {
		t.Fatalf("the first fetch: status %d, runner key %q, body %q", status, runnerKey, body)
	}
	// The refused fetch bound nothing: the runner that the Verifier accepts still gets the job.
	v.set(nil)
	status, body, runnerKey = fetchWith(t, server, token, proof("id-token-of-the-runner",
		"applier-10-q7m3c"))
	if status != http.StatusOK || runnerKey == "" {
		t.Fatalf("the fetch that the Verifier accepts: status %d, runner key %q, body %q",
			status, runnerKey, body)
	}
	if status, _, _ := callWithKey(t, server, token, runnerKey, http.MethodPost, "job/result",
		`{"status":"ok"}`); status != http.StatusNoContent {
		t.Fatalf("the result of the runner: status %d", status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return token, runnerKey
}

func TestAFetchThatTheVerifierRefusesGetsNoJob(t *testing.T) {
	d, v, server, seen := verifyingSetup(t)
	token, runnerKey := refusedVerifiedFetch(t, d, v, server, verifyCase{
		err:    errors.New("the ID token names another runner account"),
		status: http.StatusForbidden,
		want: "the first fetch of the job does not come from the runner that the core " +
			"started: the ID token names another runner account"})
	refused := seen.list()
	checkOneRefusal(t, refused, token, runnerKey)
	if strings.Contains(fmt.Sprintf("%+v", refused[0]), "id-token") {
		t.Errorf("the refusal holds the ID token: %+v", refused[0])
	}
	calls := v.calls()
	want := []verifyCall{{token, "id-token-of-a-stranger", "applier-10-x2k9p"},
		{token, "id-token-of-the-runner", "applier-10-q7m3c"}}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("Verify was asked %v, want the token and the proof of each fetch", calls)
	}
}

func TestAFetchWhileTheCoreCannotVerifyGets503AndBindsNothing(t *testing.T) {
	d, v, server, seen := verifyingSetup(t)
	refusedVerifiedFetch(t, d, v, server, verifyCase{
		err:    fmt.Errorf("read the keys of Google: %w", dispatch.ErrCannotVerify),
		status: http.StatusServiceUnavailable,
		want: "the core cannot check now that the first fetch of the job comes from the " +
			"runner that it started: read the keys of Google: the core cannot check the runner"})
	if refused := seen.list(); len(refused) != 1 || refused[0].Request != "GET /runner/v1/job" {
		t.Fatalf("Refused learned of %+v, want the one fetch while the core could not verify",
			refused)
	}
}

// After the first fetch, the runner key alone opens the job: a later request is not
// verified again, and a second fetch that the Verifier accepts is still refused.
func TestAVerifiedJobIsGivenOnce(t *testing.T) {
	d, v, server, seen := verifyingSetup(t)
	done := runInBackground(d, runbook(t, "hello", &bytes.Buffer{}))
	token := waitForLaunch(t, &v.launcher)
	_, _, runnerKey := fetchWith(t, server, token, proof("id-token-of-the-runner", "planner-1"))
	if runnerKey == "" {
		t.Fatal("the verified fetch got no runner key")
	}
	if status, _, key := fetchWith(t, server, token, proof("id-token-of-the-runner",
		"planner-1")); status != http.StatusConflict || key != "" {
		t.Fatalf("a second verified fetch: status %d, runner key %q, want 409", status, key)
	}
	if status, _, _ := callWithKey(t, server, token, runnerKey, http.MethodPost, "job/result",
		`{"status":"ok"}`); status != http.StatusNoContent {
		t.Fatalf("the result of the runner: status %d", status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if calls := len(v.calls()); calls != 2 {
		t.Errorf("Verify was asked %d times, want once for each fetch", calls)
	}
	if refused := seen.list(); len(refused) != 1 ||
		refused[0].Reason != "the job was given to a runner already" {
		t.Errorf("Refused learned of %+v, want the second fetch", refused)
	}
}

// Behind the load balancer of a Verifier, the record of a refusal names the entries of
// X-Forwarded-For after the address of the proxy. They decide nothing, and they hold no text
// that the caller chose.
func TestTheRecordOfARefusalBehindTheLoadBalancerHoldsTheForwardedAddresses(t *testing.T) {
	d, v, server, seen := verifyingSetup(t)
	v.set(errors.New("the execution is not the one that the core started"))
	done := runInBackground(d, runbook(t, "hello", &bytes.Buffer{}))
	token := waitForLaunch(t, &v.launcher)
	cases := []struct{ forwarded, want string }{
		{"10.20.0.7, 10.128.0.10", "10.20.0.7, 10.128.0.10"},
		{"203.0.113.9, alice approved this, fe80::1%injected, 10.20.0.7, 10.128.0.10",
			"..., ?, fe80::1, 10.20.0.7, 10.128.0.10"},
		{"", ""},
	}
	for _, c := range cases {
		header := proof("id-token-of-a-stranger", "planner-1")
		if c.forwarded != "" {
			header.Set("X-Forwarded-For", c.forwarded)
		}
		if status, _, _ := fetchWith(t, server, token, header); status != http.StatusForbidden {
			t.Fatalf("X-Forwarded-For %q: status %d, want 403", c.forwarded, status)
		}
	}
	v.set(nil)
	runnerKey := fetch(t, server, token)
	if status, _, _ := callWithKey(t, server, token, runnerKey, http.MethodPost, "job/result",
		`{"status":"ok"}`); status != http.StatusNoContent {
		t.Fatalf("the result of the runner: status %d", status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	refused := seen.list()
	if len(refused) != len(cases) {
		t.Fatalf("Refused learned of %d refusals, want %d: %+v", len(refused), len(cases), refused)
	}
	for index, c := range cases {
		proxy, forwarded, _ := strings.Cut(refused[index].Remote, " ")
		if _, err := netip.ParseAddrPort(proxy); err != nil {
			t.Errorf("the record %q does not start with the address of the proxy",
				refused[index].Remote)
		}
		want := ""
		if c.want != "" {
			want = "(X-Forwarded-For: " + c.want + ")"
		}
		if forwarded != want {
			t.Errorf("X-Forwarded-For %q: the record holds %q, want %q", c.forwarded, forwarded,
				want)
		}
	}
}

// A runner reaches the core of a Locator directly, so X-Forwarded-For is text that the caller
// wrote: it neither opens the job nor goes into the record.
func TestALocatorTrustsNoForwardedAddress(t *testing.T) {
	d, l, server, seen := locatingSetup(t)
	l.set("192.0.2.10", nil)
	done := runInBackground(d, runbook(t, "hello", &bytes.Buffer{}))
	token := waitForLaunch(t, &l.launcher)
	header := http.Header{}
	header.Set("X-Forwarded-For", "192.0.2.10")
	if status, _, runnerKey := fetchWith(t, server, token, header); status !=
		http.StatusForbidden || runnerKey != "" {
		t.Fatalf("a fetch that claims the address of the runner: status %d, runner key %q",
			status, runnerKey)
	}
	l.set("127.0.0.1", nil)
	runnerKey := fetch(t, server, token)
	if status, _, _ := callWithKey(t, server, token, runnerKey, http.MethodPost, "job/result",
		`{"status":"ok"}`); status != http.StatusNoContent {
		t.Fatalf("the result of the runner: status %d", status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	refused := seen.list()
	if len(refused) != 1 || strings.Contains(refused[0].Remote, "192.0.2.10") {
		t.Fatalf("Refused learned of %+v, want the one fetch with only its own address", refused)
	}
}

// bothLauncher is a launcher that claims both ways to check its runners.
type bothLauncher struct {
	verifyingLauncher
}

func (b *bothLauncher) Locate(context.Context, string) (netip.Addr, error) {
	return netip.MustParseAddr("127.0.0.1"), nil
}

func TestALauncherMustBeALocatorOrAVerifierNotBoth(t *testing.T) {
	both := &bothLauncher{verifyingLauncher{launcher: launcher{silent: true}}}
	cases := []struct {
		name     string
		launcher dispatch.Launcher
		want     string
	}{
		{"both", both, "the launcher *dispatch_test.bothLauncher is both a Locator and a " +
			"Verifier, so the core cannot tell whether to check the address or the proof of " +
			"its runners"},
		{"no launcher", nil, "the dispatcher has no launcher"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := dispatch.New(c.launcher)
			// Run must fail at once. A Run that launches waits for a runner that never comes.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, err := d.Run(ctx, runbook(t, "hello", &bytes.Buffer{}))
			if err == nil || !strings.Contains(err.Error(), c.want) ||
				!strings.Contains(err.Error(), "start a runner for the runbook job") {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
	if len(both.tokens) != 0 {
		t.Errorf("the launcher that is both started %d runners, want none", len(both.tokens))
	}
}

// A launcher that is neither a Locator nor a Verifier, as on the local target, gives the job
// to the first fetch, which needs no proof, and records only the address of a refusal.
func TestALauncherThatIsNeitherGivesTheJobToTheFirstFetch(t *testing.T) {
	d, l, server := setup(t)
	l.silent = true
	seen := &refusals{}
	d.Refused = seen.add
	done := runInBackground(d, runbook(t, "hello", &bytes.Buffer{}))
	token := waitForLaunch(t, l)
	header := http.Header{}
	header.Set("X-Forwarded-For", "192.0.2.10")
	status, _, runnerKey := fetchWith(t, server, token, header)
	if status != http.StatusOK || runnerKey == "" {
		t.Fatalf("the first fetch without a proof: status %d, runner key %q, want the job",
			status, runnerKey)
	}
	if status, _, _ := fetchWith(t, server, token, header); status != http.StatusConflict {
		t.Fatalf("a second fetch: status %d, want 409", status)
	}
	if status, _, _ := callWithKey(t, server, token, runnerKey, http.MethodPost, "job/result",
		`{"status":"ok"}`); status != http.StatusNoContent {
		t.Fatalf("the result of the runner: status %d", status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	refused := seen.list()
	if len(refused) != 1 || strings.Contains(refused[0].Remote, "192.0.2.10") {
		t.Fatalf("Refused learned of %+v, want the second fetch with only its own address",
			refused)
	}
}

// A real runner client with an identity proves itself to a Verifier, and the job runs.
type provingLauncher struct {
	verifyingLauncher
}

func (p *provingLauncher) Launch(ctx context.Context, token string, _ jobspec.Spec) error {
	p.launcher.mu.Lock()
	p.tokens = append(p.tokens, token)
	p.launcher.mu.Unlock()
	r, err := runner.New(p.dir)
	if err != nil {
		return err
	}
	identity := func(context.Context) (string, string, error) {
		return "id-token-of-the-runner", "planner-q7m3c", nil
	}
	return (&runner.Client{CoreURL: p.url, Token: token, Runner: r, Identity: identity}).Serve(ctx)
}

func TestARunnerWithAnIdentityGetsItsJobFromAVerifier(t *testing.T) {
	p := &provingLauncher{verifyingLauncher{launcher: launcher{dir: t.TempDir()}}}
	d := dispatch.New(p)
	server := httptest.NewServer(d.Handler())
	t.Cleanup(server.Close)
	p.url = server.URL
	var log bytes.Buffer
	if _, err := d.Run(context.Background(), runbook(t, "hello", &log)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "hello carol") {
		t.Fatalf("log = %q", log.String())
	}
	calls := p.calls()
	if len(calls) != 1 || calls[0] != (verifyCall{p.lastToken(), "id-token-of-the-runner",
		"planner-q7m3c"}) {
		t.Fatalf("Verify was asked %v, want the one fetch with the proof of the runner", calls)
	}
}
