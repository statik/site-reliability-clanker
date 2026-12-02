package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// fakeWatch is the watch of a writer lock whose last check the test sets.
type fakeWatch struct{ checked time.Time }

func (f *fakeWatch) Checked() time.Time { return f.checked }

// answerOf returns the status and the body of path on gate.
func answerOf(t *testing.T, gate *startGate, path string) (int, string) {
	t.Helper()
	answer := httptest.NewRecorder()
	gate.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, path, nil))
	if answer.Header().Get(release.VersionHeader) != version {
		t.Errorf("%s names release %q, want %q", path,
			answer.Header().Get(release.VersionHeader), version)
	}
	return answer.Code, strings.TrimSpace(answer.Body.String())
}

// checkLivez checks the status of /livez of gate.
func checkLivez(t *testing.T, gate *startGate, when string, status int) {
	t.Helper()
	if got, body := answerOf(t, gate, livePath); got != status {
		t.Errorf("%s /livez = %d %q, want %d", when, got, body, status)
	}
}

// clockedGate returns a gate on the clock of the test.
func clockedGate(clock *time.Time) *startGate {
	gate := newStartGate()
	gate.now, gate.progress = func() time.Time { return *clock }, *clock
	return gate
}

// /livez answers 200 while the core makes progress, also while it is not ready: during an
// outage of the database it tries again every few seconds, and while another core holds the
// writer lock it reports that holder every minute.
func TestLivezAnswersWhileTheCoreWaits(t *testing.T) {
	clock := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	gate := clockedGate(&clock)
	for range 60 {
		clock = clock.Add(5 * time.Second)
		gate.wait(lostReason)
	}
	checkLivez(t, gate, "after 5 minutes of tries to connect again", http.StatusOK)
	for range 5 {
		clock = clock.Add(time.Minute)
		gate.writerHeld(store.Holder{PID: 41, Since: clock})
		checkLivez(t, gate, "while another core holds the lock", http.StatusOK)
	}
	if status, _ := answerOf(t, gate, "/healthz"); status != http.StatusServiceUnavailable {
		t.Errorf("/healthz while the core waits = %d, want 503", status)
	}
}

// /livez answers 503 when the supervisor made no step for stuckAfter, such as in a start that
// hangs, and when the watch of the writer lock of a control plane that serves stops.
func TestLivezAnswers503WhenTheCoreIsStuck(t *testing.T) {
	clock := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	gate := clockedGate(&clock)
	clock = clock.Add(stuckAfter - time.Second)
	checkLivez(t, gate, "just before the limit", http.StatusOK)
	clock = clock.Add(time.Second)
	status, body := answerOf(t, gate, livePath)
	if status != http.StatusServiceUnavailable || body != "the core made no progress for 2m0s" {
		t.Errorf("a stuck start: /livez = %d %q, want 503 and how long", status, body)
	}
	watch := &fakeWatch{checked: clock}
	gate.open(context.Background(), http.NotFoundHandler(), watch)
	for range 10 {
		clock = clock.Add(time.Minute)
		watch.checked = clock
	}
	checkLivez(t, gate, "while the watch checks", http.StatusOK)
	clock = clock.Add(stuckAfter)
	checkLivez(t, gate, "after the watch stopped", http.StatusServiceUnavailable)
}
