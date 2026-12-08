package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

const (
	testIDToken   = "eyJhbGciOiJSUzI1NiJ9.id-token-of-the-runner.signature"
	testExecution = "planner-q7m3c"
	testRunnerKey = "runner-key-of-the-fetch"
)

// seenRequest is what the fake core saw of one request of the runner.
type seenRequest struct {
	request, identity, execution, runnerKey string
	body                                    []byte
}

// fakeCore serves one runbook job whose script prints its environment into the log, and
// keeps each request of the runner.
type fakeCore struct {
	t        *testing.T
	checkout []byte
	// refuse, when it is set, is the status of the answer to the first fetch. When
	// refusals is above 0, only that many fetches get it, and the next one gets the job.
	refuse   int
	refusals int

	mu   sync.Mutex
	seen []seenRequest
}

// refusal returns the status with which the core refuses the fetch of the job now, or 0
// when it gives the job.
func (f *fakeCore) refusal() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	status := f.refuse
	if f.refusals > 0 {
		if f.refusals--; f.refusals == 0 {
			f.refuse = 0
		}
	}
	return status
}

func (f *fakeCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("read the request %s %s: %v", r.Method, r.URL.Path, err)
	}
	f.mu.Lock()
	f.seen = append(f.seen, seenRequest{request: r.Method + " " + r.URL.Path,
		identity: r.Header.Get(jobspec.RunnerIdentityHeader), execution: r.Header.Get(
			jobspec.RunnerExecutionHeader), runnerKey: r.Header.Get(jobspec.RunnerKeyHeader),
		body: body})
	f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /runner/v1/job":
		if status := f.refusal(); status != 0 {
			http.Error(w, "the first fetch of the job does not come from the runner that the "+
				"core started", status)
			return
		}
		w.Header().Set(jobspec.RunnerKeyHeader, testRunnerKey)
		_, _ = w.Write([]byte(`{"kind":"runbook","env":"local","checkout_id":"runbooks/abc",` +
			`"runbook":"env"}`))
	case "GET /runner/v1/job/checkout":
		_, _ = w.Write(f.checkout)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeCore) requests() []seenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seenRequest(nil), f.seen...)
}

// serveWithFakeCore runs a client with identity against a fake core whose first fetch gets
// the status refuse, or the job when it is 0. It returns the requests that the core saw,
// what the runner wrote to the log of the process, and the error of Serve.
func serveWithFakeCore(t *testing.T, identity func(context.Context) (string, string, error),
	refuse int) ([]seenRequest, string, error) {
	t.Helper()
	return serveWithCore(t, &fakeCore{t: t, refuse: refuse}, identity)
}

// serveWithCore runs a client with identity against core, which serves a runbook job that
// prints its environment.
func serveWithCore(t *testing.T, core *fakeCore,
	identity func(context.Context) (string, string, error)) ([]seenRequest, string, error) {
	t.Helper()
	core.checkout = archive(t, entry{name: "jobs/env.sh", body: "#!/bin/bash\nenv\n",
		mode: 0o755})
	server := httptest.NewServer(core)
	defer server.Close()
	printed, err := serveAt(t, server.URL, nil, identity)
	return core.requests(), printed, err
}

// serveAt runs a client with identity and the HTTP client of the test, or the default one
// when it is nil, against the core at coreURL. It returns what the runner wrote to the log
// of the process and the error of Serve.
func serveAt(t *testing.T, coreURL string, client *http.Client,
	identity func(context.Context) (string, string, error)) (string, error) {
	t.Helper()
	var printed bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&printed, nil)))
	defer slog.SetDefault(previous)
	runner := &Client{CoreURL: coreURL, Token: "job-token", Runner: newRunner(t),
		Identity: identity, HTTP: client}
	err := runner.Serve(context.Background())
	return printed.String(), err
}

func identityOfTheRunner(context.Context) (string, string, error) {
	return testIDToken, testExecution, nil
}

// checkNoIDToken fails when the error, a request or the log of the process holds the ID
// token. It does not print the text that it checks, which holds the environment of a job.
func checkNoIDToken(t *testing.T, err error, requests []seenRequest, printed string) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "id-token-of-the-runner") {
		t.Error("the error of the runner holds the ID token")
	}
	for _, seen := range requests {
		if bytes.Contains(seen.body, []byte("id-token-of-the-runner")) {
			t.Errorf("the body of %s holds the ID token", seen.request)
		}
	}
	if strings.Contains(printed, "id-token-of-the-runner") {
		t.Error("the log of the runner process holds the ID token")
	}
}

func TestOnlyTheFirstFetchCarriesTheIdentityOfTheRunner(t *testing.T) {
	requests, printed, err := serveWithFakeCore(t, identityOfTheRunner, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) < 3 || requests[0].request != "GET /runner/v1/job" {
		t.Fatalf("the core saw %d requests, want the fetch of the job and later ones",
			len(requests))
	}
	first := requests[0]
	if first.identity != testIDToken || first.execution != testExecution || first.runnerKey != "" {
		t.Errorf("the first fetch carried the execution %q, a runner key %q and an ID token: %t",
			first.execution, first.runnerKey, first.identity == testIDToken)
	}
	for _, later := range requests[1:] {
		if later.identity != "" || later.execution != "" || later.runnerKey != testRunnerKey {
			t.Errorf("%s carried an ID token: %t, the execution %q and the runner key %q, "+
				"want only the runner key", later.request, later.identity != "", later.execution,
				later.runnerKey)
		}
	}
	last := requests[len(requests)-1]
	if last.request != "POST /runner/v1/job/result" || !bytes.Contains(last.body,
		[]byte(`"status":"ok"`)) {
		t.Errorf("the last request is %s with a body of %d bytes, want the result ok",
			last.request, len(last.body))
	}
	// The script printed its environment into the log of the job, which the core got.
	printedEnv := false
	for _, seen := range requests {
		printedEnv = printedEnv || seen.request == "POST /runner/v1/job/log" &&
			bytes.Contains(seen.body, []byte("PATH="))
	}
	if !printedEnv {
		t.Error("the core got no log with the environment of the job")
	}
	checkNoIDToken(t, err, requests, printed)
}

func TestARunnerWithoutAnIdentitySendsNoIdentityHeaders(t *testing.T) {
	requests, _, err := serveWithFakeCore(t, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, seen := range requests {
		if seen.identity != "" || seen.execution != "" {
			t.Errorf("%s carried identity headers, but the runner has no identity", seen.request)
		}
	}
}

func TestARunnerWithoutItsProofAsksForNoJob(t *testing.T) {
	cases := []struct {
		name     string
		identity func(context.Context) (string, string, error)
		want     string
	}{
		{"the identity fails", func(context.Context) (string, string, error) {
			return "", "", errors.New("the metadata server did not answer")
		}, "the runner cannot get the proof of which runner it is, so it does not ask the " +
			"core for its job: the metadata server did not answer"},
		{"no ID token", func(context.Context) (string, string, error) {
			return "", testExecution, nil
		}, "the runner got an empty ID token or an empty execution name"},
		{"no execution", func(context.Context) (string, string, error) {
			return testIDToken, "", nil
		}, "the runner got an empty ID token or an empty execution name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requests, printed, err := serveWithFakeCore(t, c.identity, 0)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
			if len(requests) != 0 {
				t.Errorf("the runner sent %d requests, want none", len(requests))
			}
			checkNoIDToken(t, err, requests, printed)
		})
	}
}

func TestARunnerThatTheCoreRefusesStopsWithoutTheIDTokenInItsError(t *testing.T) {
	requests, printed, err := serveWithFakeCore(t, identityOfTheRunner, http.StatusForbidden)
	if err == nil || !strings.Contains(err.Error(), "the core answered 403") {
		t.Fatalf("error = %v, want the refusal of the core", err)
	}
	if len(requests) != 1 {
		t.Errorf("the runner sent %d requests, want only the refused fetch", len(requests))
	}
	checkNoIDToken(t, err, requests, printed)
}
