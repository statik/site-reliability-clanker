package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// healthz returns the status and the body of GET /healthz.
func healthz(t *testing.T, base string) (int, string) {
	t.Helper()
	response, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, strings.TrimSpace(string(body))
}

// checkHealthz checks the status and the body of GET /healthz.
func checkHealthz(t *testing.T, base, when string, status int, body string) {
	t.Helper()
	if gotStatus, gotBody := healthz(t, base); gotStatus != status || gotBody != body {
		t.Errorf("%s /healthz = %d %q, want %d %q", when, gotStatus, gotBody, status, body)
	}
}

func TestTheGateAnswers503WithTheReasonUntilItOpens(t *testing.T) {
	gate := newStartGate()
	page := httptest.NewServer(gate)
	defer page.Close()
	checkHealthz(t, page.URL, "while the core starts", http.StatusServiceUnavailable,
		startingReason)
	since := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	gate.writerHeld(store.Holder{PID: 41, Since: since, LastActive: since.Add(time.Minute),
		Client: "10.0.0.9"})
	checkHealthz(t, page.URL, "while the core waits", http.StatusServiceUnavailable,
		"waiting for the writer lock; held by a session since 2026-12-02T10:00:00Z, "+
			"last active 2026-12-02T10:01:00Z")
	response, err := http.Get(page.URL + "/api/v1/work-items")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable ||
		response.Header.Get(release.VersionHeader) != version {
		t.Errorf("another path while the core waits: %d, release %q; want 503 and %q",
			response.StatusCode, response.Header.Get(release.VersionHeader), version)
	}
	gate.writerHeld(store.Holder{PID: 41})
	checkHealthz(t, page.URL, "for a holder whose times PostgreSQL hides",
		http.StatusServiceUnavailable,
		"waiting for the writer lock; held by the session of process 41")
	gate.open(context.Background(), http.HandlerFunc(func(w http.ResponseWriter,
		_ *http.Request) {
		io.WriteString(w, "ok")
	}), nil)
	checkHealthz(t, page.URL, "after the start", http.StatusOK, "ok")
}

// waitForHealthz waits until /healthz answers 503 with a body that starts with prefix.
func waitForHealthz(ctx context.Context, t *testing.T, base, prefix string) {
	t.Helper()
	body := ""
	for !strings.HasPrefix(body, prefix) {
		var status int
		if status, body = healthz(t, base); status != http.StatusServiceUnavailable {
			t.Fatalf("while the core waits /healthz = %d %q, want 503", status, body)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("/healthz says %q, want %q at its start", body, prefix)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// While another control plane holds the writer lock, /healthz names that holder; once the
// lock is free, the core takes it and /healthz says that it starts.
func TestHealthzSaysThatTheCoreWaitsForTheWriterLock(t *testing.T) {
	url := storetest.Database(t)
	first, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	gate := newStartGate()
	page := httptest.NewServer(gate)
	defer page.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	held := make(chan error, 1)
	go func() {
		second, err := holdWriter(ctx, url, gate)
		if err == nil {
			err = second.Close()
		}
		held <- err
	}()
	waitForHealthz(ctx, t, page.URL, "waiting for the writer lock; held by a session since ")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-held; err != nil {
		t.Fatalf("the waiting core: %v", err)
	}
	checkHealthz(t, page.URL, "after the core took the lock", http.StatusServiceUnavailable,
		startingReason)
}

// A stop ends the requests that run, such as an event stream of the dashboard, instead of a
// wait of 5 seconds for them before the core ends its session of the writer lock.
func TestAStopEndsTheRequestsThatRun(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	front, err := listen("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(ended)
	}))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if response, err := http.Get("http://" + front.addr + "/"); err == nil {
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
	}()
	<-started
	begin := time.Now()
	front.stop()
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("the stop took %s with a request that runs", took.Round(time.Millisecond))
	}
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Error("the request that ran did not end at the stop")
	}
}

// A core whose start fails after it took the lock, here on settings of the layers that it
// cannot read, ends its session of the lock before build returns: before the wait of
// --exit-delay and before the program ends. The next core gets the lock at once.
func TestAStartThatFailsAfterTheLockGivesTheLockBack(t *testing.T) {
	url := storetest.Database(t)
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(store.URLEnv, url)
	t.Setenv(signingKeyEnv, base64.StdEncoding.EncodeToString(key))
	t.Setenv(bootstrapEnv, "")
	t.Setenv(layerVariablesEnv, "{not the settings of this release")
	_, err = build(context.Background(), options{cloud: "aws", env: "fixture"}, newStartGate(),
		nil)
	if err == nil || !strings.Contains(err.Error(), layerVariablesEnv) {
		t.Fatalf("build = %v, want the error of %s", err, layerVariablesEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next, err := store.HoldWriter(ctx, url, func(holder store.Holder) {
		t.Errorf("the next core waits for the session %+v of the failed start", holder)
	})
	if err != nil {
		t.Fatalf("the next core did not get the lock: %v", err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
}
