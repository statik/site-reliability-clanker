package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// startedRun posts a request and returns the work item of the run from the answer.
func startedRun(t *testing.T, handler http.Handler, path string) orchestrator.WorkItem {
	t.Helper()
	answer := send(handler, "POST", path, "alice", `{"env":"local"}`)
	var wi orchestrator.WorkItem
	if err := json.Unmarshal(answer.Body.Bytes(), &wi); err != nil ||
		answer.Code != http.StatusOK || wi.ID == "" {
		t.Fatalf("%s: status %d, body %s", path, answer.Code, answer.Body)
	}
	return wi
}

// waitForEnd waits until the run of the work item ended Failed on the runner of the test.
func waitForEnd(t *testing.T, orch *orchestrator.Orchestrator, id string) {
	t.Helper()
	waitForEvent(t, orch, "workitem.state_changed", func(e audit.Event) bool {
		return e.WorkItem == id && e.Data["to"] == orchestrator.StateFailed
	})
}

// A run under a standing approval starts at once, and a run that failed runs again from
// its page with the same inputs.
func TestARunbookRunsAtOnceUnderAStandingApprovalAndRunsAgainFromItsPage(t *testing.T) {
	handler, orch := withIncident(t)
	if err := orch.SignStandingApproval("db-backup", "carol"); err != nil {
		t.Fatal(err)
	}
	first := startedRun(t, handler, "/api/v1/runbooks/db-backup")
	if first.State != orchestrator.StateApproved || first.Kind != "runbook:db-backup" {
		t.Fatalf("first run = %+v, want an approved run", first)
	}
	waitForEnd(t, orch, first.ID)
	detail := detailOf(t, handler, first.ID)
	if !detail.RunAgain.Possible || strings.Join(detail.RunAgain.Roles, ",") !=
		"approver,admin" {
		t.Fatalf("run again of the failed run = %+v, want possible", detail.RunAgain)
	}
	again := startedRun(t, handler, "/api/v1/work-items/"+first.ID+"/run-again")
	if again.RetryOf != first.ID || again.State != orchestrator.StateApproved {
		t.Fatalf("run again = %+v, want an approved run of %s", again, first.ID)
	}
	waitForEnd(t, orch, again.ID)
	if links := detailOf(t, handler, first.ID).Links; links.RetriedBy != again.ID {
		t.Errorf("links of %s = %+v, want %s", first.ID, links, again.ID)
	}
}
