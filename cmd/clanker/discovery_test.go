package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/signin"
	"github.com/statik/site-reliability-clanker/internal/signin/fakeidp"
)

// quickWait is a wait for the identity provider that ends within a second.
var quickWait = providerWait{limit: time.Second, try: 200 * time.Millisecond,
	pause: 10 * time.Millisecond, maxPause: 40 * time.Millisecond}

// lateProvider is an identity provider whose discovery document answers 503 until it has
// refused failures requests. Before each answer it calls before with the number of the
// request.
type lateProvider struct {
	url      string
	mu       sync.Mutex
	requests int
}

func startLateProvider(t *testing.T, failures int, before func(request int)) *lateProvider {
	t.Helper()
	late := &lateProvider{}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	late.url = server.URL
	provider, err := fakeidp.New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		late.mu.Lock()
		late.requests++
		request := late.requests
		late.mu.Unlock()
		if before != nil {
			before(request)
		}
		if request <= failures {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		provider.Handler().ServeHTTP(w, r)
	})
	return late
}

func (p *lateProvider) config() signin.Config {
	return signin.Config{Issuer: p.url, ClientID: "clanker", ClientSecret: "secret",
		PublicURL: "https://clanker.example.com"}
}

// A provider that answers after the core started does not stop the start. While the core
// waits, /healthz names the provider, and /livez stays alive.
func TestTheStartWaitsForTheIdentityProvider(t *testing.T) {
	gate := newStartGate()
	var healthz, livez string
	late := startLateProvider(t, 2, func(request int) {
		if request != 2 {
			return
		}
		for path, answer := range map[string]*string{"/healthz": &healthz, "/livez": &livez} {
			recorder := httptest.NewRecorder()
			gate.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			*answer = recorder.Body.String()
		}
	})
	sessions, err := openSessions(context.Background(), nil, late.config(), quickWait, gate.wait)
	if err != nil || sessions == nil {
		t.Fatalf("the start failed: %v", err)
	}
	if !strings.Contains(healthz, "waiting for the identity provider "+late.url) ||
		!strings.Contains(healthz, "try 1 failed") {
		t.Errorf("/healthz while the provider did not answer: %q", healthz)
	}
	if strings.TrimSpace(livez) != "ok" {
		t.Errorf("/livez while the provider did not answer: %q", livez)
	}
	recorder := httptest.NewRecorder()
	gate.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if !strings.Contains(recorder.Body.String(), startingReason) {
		t.Errorf("/healthz after the provider answered: %q", recorder.Body.String())
	}
}

// A provider that never answers, such as a wrong issuer, still stops the start, with the
// error of the last try.
func TestTheStartStopsWhenTheIdentityProviderNeverAnswers(t *testing.T) {
	late := startLateProvider(t, 1000, nil)
	reasons := 0
	started := time.Now()
	_, err := openSessions(context.Background(), nil, late.config(), quickWait,
		func(string) { reasons++ })
	if !errors.Is(err, signin.ErrDiscovery) || !strings.Contains(err.Error(), "503") ||
		!strings.Contains(err.Error(), "did not answer for 1s") {
		t.Fatalf("error = %v, want the error of the last try and the time tried", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("the start tried for %s, longer than its limit", elapsed)
	}
	if reasons < 2 {
		t.Errorf("the start reported %d failed tries, want each one", reasons)
	}
}

// A provider that takes the connection and never answers costs one try, not the start.
func TestATryForTheIdentityProviderHasATimeLimit(t *testing.T) {
	release := make(chan struct{})
	late := startLateProvider(t, 0, func(int) { <-release })
	defer close(release)
	_, err := openSessions(context.Background(), nil, late.config(), quickWait,
		func(string) {})
	if !errors.Is(err, signin.ErrDiscovery) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the time limit of the last try", err)
	}
}

// A setting that is not valid fails at once: no try can fix it.
func TestASettingThatIsNotValidIsNotTriedAgain(t *testing.T) {
	late := startLateProvider(t, 0, nil)
	settings := late.config()
	settings.PublicURL = "not a URL"
	_, err := openSessions(context.Background(), nil, settings, quickWait, func(string) {
		t.Error("the start waited for a setting that is not valid")
	})
	if err == nil || errors.Is(err, signin.ErrDiscovery) {
		t.Fatalf("error = %v, want the refusal of the public address", err)
	}
}

// A stop of the program ends the wait.
func TestTheWaitForTheIdentityProviderEndsWithTheStart(t *testing.T) {
	late := startLateProvider(t, 1000, nil)
	ctx, cancel := context.WithCancel(context.Background())
	wait := quickWait
	wait.limit, wait.pause = time.Minute, 30*time.Second
	_, err := openSessions(ctx, nil, late.config(), wait, func(string) { cancel() })
	if !errors.Is(err, signin.ErrDiscovery) || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("error = %v, want the end of the wait", err)
	}
}
