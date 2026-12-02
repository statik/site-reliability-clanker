package setup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// waitingCore stands in for a core behind the load balancer whose /healthz answers 503
// with the reason of a core that waits for the writer lock for the first notReady calls,
// and 200 after them.
func waitingCore(t *testing.T, notReady int64) string {
	t.Helper()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) <= notReady {
			http.Error(w, "waiting for the writer lock; held by the session of process 41",
				http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// The load balancer checks /livez, so a healthy target can be a core that is not ready yet.
// The check waits until /healthz answers 200 from this machine.
func TestCheckHealthWaitsUntilAHealthyCoreIsReady(t *testing.T) {
	inTurn(t, map[string][]change{groupCall: {groups("3", "i-new", "3")},
		targetsCall: {targets(target("i-new", "healthy", "", ""))}})
	run, lines := coreRun(waitingCore(t, 3))
	if err := run.checkHealth(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(*lines, "\n"))
	}
	checkText(t, "the log", strings.Join(*lines, "\n"), "/healthz answers from this machine.")
}

// A core that runs and never gets ready fails the check with its reason, not as a core that
// this machine cannot reach.
func TestCheckHealthFailsForACoreThatIsNotReady(t *testing.T) {
	inTurn(t, map[string][]change{groupCall: {groups("3", "i-new", "3")},
		targetsCall: {targets(target("i-new", "healthy", "", ""))}})
	run, _ := coreRun(waitingCore(t, 1000))
	err := run.checkHealth(context.Background())
	if err == nil {
		t.Fatal("the check passed for a core that is not ready")
	}
	checkText(t, "the error", err.Error(), "the core runs, but it is not ready",
		"answers HTTP 503: waiting for the writer lock; held by the session of process 41")
	if strings.Contains(err.Error(), "cannot reach") {
		t.Errorf("the error says that this machine cannot reach the core: %v", err)
	}
}
