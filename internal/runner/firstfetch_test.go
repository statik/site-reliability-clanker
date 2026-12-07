package runner

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// shortWaits shortens the waits between the attempts of the first fetch for one test.
func shortWaits(t *testing.T) {
	t.Helper()
	previous := firstFetchWait
	firstFetchWait = time.Millisecond
	t.Cleanup(func() { firstFetchWait = previous })
}

func TestTheFirstFetchAsksAgainWhileTheCoreCannotCheckTheRunner(t *testing.T) {
	shortWaits(t)
	core := &fakeCore{t: t, refuse: http.StatusServiceUnavailable, refusals: 2}
	requests, printed, err := serveWithCore(t, core, identityOfTheRunner)
	if err != nil {
		t.Fatalf("the runner did not get its job after two answers 503: %v", err)
	}
	fetches := 0
	for _, seen := range requests {
		if seen.request != "GET /runner/v1/job" {
			if seen.identity != "" || seen.execution != "" {
				t.Errorf("%s carried the proof of the runner, which only a first fetch carries",
					seen.request)
			}
			continue
		}
		fetches++
		if seen.identity != testIDToken || seen.execution != testExecution ||
			seen.runnerKey != "" {
			t.Errorf("fetch %d carried the execution %q, the runner key %q and an ID token: "+
				"%t, want the proof alone", fetches, seen.execution, seen.runnerKey,
				seen.identity == testIDToken)
		}
	}
	if fetches != 3 {
		t.Errorf("the runner fetched its job %d times, want 3", fetches)
	}
	if !strings.Contains(printed, "the core cannot give the job now, so the runner asks again") {
		t.Error("the log of the runner does not say that it asks again")
	}
	checkNoIDToken(t, err, requests, printed)
}

func TestTheFirstFetchStopsAskingAfterSixAnswers503(t *testing.T) {
	shortWaits(t)
	core := &fakeCore{t: t, refuse: http.StatusServiceUnavailable}
	requests, printed, err := serveWithCore(t, core, identityOfTheRunner)
	if err == nil || !strings.Contains(err.Error(), "the core answered 503") ||
		!strings.Contains(err.Error(), "The runner asked 6 times") {
		t.Fatalf("error = %v, want the last answer 503 after 6 attempts", err)
	}
	if len(requests) != fetchAttempts {
		t.Errorf("the runner sent %d requests, want %d fetches", len(requests), fetchAttempts)
	}
	checkNoIDToken(t, err, requests, printed)
}

func TestTheWaitsOfTheFirstFetchAddUpToAboutAMinute(t *testing.T) {
	total, wait := time.Duration(0), firstFetchWait
	for range fetchAttempts - 1 {
		total += wait
		wait *= 2
	}
	if total != 62*time.Second {
		t.Errorf("the waits add up to %s, want 62s", total)
	}
}

func TestAnotherRefusalOfTheFirstFetchIsNotAskedAgain(t *testing.T) {
	shortWaits(t)
	for _, status := range []int{http.StatusForbidden, http.StatusConflict,
		http.StatusInternalServerError, http.StatusBadGateway} {
		core := &fakeCore{t: t, refuse: status}
		requests, _, err := serveWithCore(t, core, identityOfTheRunner)
		if err == nil || len(requests) != 1 {
			t.Errorf("status %d: the runner sent %d requests and ended with %v, want one "+
				"fetch and an error", status, len(requests), err)
		}
	}
}
