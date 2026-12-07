package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/runner"
)

// runnerIDToken stands for the ID token that the metadata server gives a Cloud Run task.
const runnerIDToken = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJydW5uZXIifQ.c2lnbmVk"

// execution is the name of the execution of a Cloud Run task, as CLOUD_RUN_EXECUTION gives it.
const execution = "clanker-dev-planner-x7k2p"

// fetchRecorder stands in for a core that refuses each request of a runner and keeps its
// headers.
type fetchRecorder struct {
	mu       sync.Mutex
	requests []http.Header
}

func (f *fetchRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Header.Clone())
	f.mu.Unlock()
	http.Error(w, "refused by the test", http.StatusForbidden)
}

func (f *fetchRecorder) seen() []http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]http.Header{}, f.requests...)
}

// idTokens is a metadata server that gives runnerIDToken and keeps each audience.
type idTokens struct {
	mu        sync.Mutex
	audiences []string
}

func (i *idTokens) metadata() *gcptest.Metadata {
	return &gcptest.Metadata{IDToken: func(audience string) string {
		i.mu.Lock()
		defer i.mu.Unlock()
		i.audiences = append(i.audiences, audience)
		return runnerIDToken
	}}
}

func (i *idTokens) asked() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string{}, i.audiences...)
}

// runnerOn returns the runner of a job of a core that refuses every request, with the
// variables of variables and the metadata stand-in m, the record of the core and the core URL
// that the runner got. That URL ends with a slash, which the audience must keep.
func runnerOn(t *testing.T, variables map[string]string, m *gcptest.Metadata) (
	*runner.Client, *fetchRecorder, string) {
	t.Helper()
	core := &fetchRecorder{}
	server := httptest.NewServer(core)
	t.Cleanup(server.Close)
	coreURL := server.URL + "/"
	values := map[string]string{dispatch.CoreURLEnv: coreURL, dispatch.TokenEnv: "job-token"}
	for name, value := range variables {
		values[name] = value
	}
	host := runnerHost{getenv: func(name string) string { return values[name] },
		metadata: gcemetadata.Reader{URL: gcptest.StartMetadata(t, m),
			Client: &http.Client{Timeout: time.Second}, Attempts: 1}}
	client, err := runnerClient(t.TempDir(), host)
	if err != nil {
		t.Fatal(err)
	}
	return client, core, coreURL
}

// checkTheProof checks that the core got only the first fetch, with the ID token and the
// name of the execution.
func checkTheProof(t *testing.T, requests []http.Header) {
	t.Helper()
	if len(requests) != 1 {
		t.Fatalf("the core got %d requests, want the first fetch only", len(requests))
	}
	if got := requests[0].Get(jobspec.RunnerIdentityHeader); got != runnerIDToken {
		t.Errorf("%s = %q, want the ID token", jobspec.RunnerIdentityHeader, got)
	}
	if got := requests[0].Get(jobspec.RunnerExecutionHeader); got != execution {
		t.Errorf("%s = %q, want %q", jobspec.RunnerExecutionHeader, got, execution)
	}
}

// On Cloud Run the runner sends the ID token of its account for the core URL as it got it
// and the name of its execution with its first fetch, and gives its programs the grace that
// fits in the 10 seconds between SIGTERM and SIGKILL.
func TestTheRunnerOnCloudRunProvesItsAccountAndFitsItsGraceInTenSeconds(t *testing.T) {
	tokens := &idTokens{}
	client, core, coreURL := runnerOn(t, map[string]string{cloudRunExecutionEnv: execution},
		tokens.metadata())
	if err := client.Serve(t.Context()); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("Serve = %v, want the refusal of the core", err)
	}
	if asked := tokens.asked(); !slices.Equal(asked, []string{coreURL}) {
		t.Errorf("the runner asked for ID tokens for %q, want one for exactly %q", asked,
			coreURL)
	}
	checkTheProof(t, core.seen())
	if client.Runner.StopGrace != runner.CloudRunStopGrace ||
		runner.CloudRunStopGrace >= runner.CloudRunStopTime ||
		runner.CloudRunStopTime != 10*time.Second {
		t.Errorf("the grace on Cloud Run is %s of %s, want less than the 10 s of Cloud Run",
			client.Runner.StopGrace, runner.CloudRunStopTime)
	}
}

// Elsewhere, as on Fargate or on this machine, the runner sends no identity header, reads
// no metadata server and keeps the grace of a task.
func TestTheRunnerElsewhereSendsNoIdentityAndKeepsTheGraceOfATask(t *testing.T) {
	tokens := &idTokens{}
	client, core, _ := runnerOn(t, nil, tokens.metadata())
	if err := client.Serve(t.Context()); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("Serve = %v, want the refusal of the core", err)
	}
	if asked := tokens.asked(); len(asked) != 0 {
		t.Errorf("the runner asked the metadata server for ID tokens for %q", asked)
	}
	for _, request := range core.seen() {
		for _, name := range []string{jobspec.RunnerIdentityHeader,
			jobspec.RunnerExecutionHeader} {
			if request.Get(name) != "" {
				t.Errorf("a request carries %s", name)
			}
		}
	}
	if client.Runner.StopGrace != runner.TaskStopGrace {
		t.Errorf("the grace is %s, want %s", client.Runner.StopGrace, runner.TaskStopGrace)
	}
}

// A runner on Cloud Run that gets no ID token asks the core for nothing.
func TestTheRunnerOnCloudRunWithoutAnIDTokenAsksForNoJob(t *testing.T) {
	client, core, _ := runnerOn(t, map[string]string{cloudRunExecutionEnv: execution},
		&gcptest.Metadata{})
	err := client.Serve(context.Background())
	if err == nil || !strings.Contains(err.Error(), "gives no ID token") {
		t.Fatalf("Serve = %v, want the missing ID token", err)
	}
	if requests := core.seen(); len(requests) != 0 {
		t.Errorf("the core got %d requests", len(requests))
	}
}
