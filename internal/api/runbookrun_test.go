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
	if err := orch.SignStandingApproval("paperboat", "db-backup", "carol"); err != nil {
		t.Fatal(err)
	}
	first := startedRun(t, handler, "/api/v1/runbooks/paperboat/db-backup")
	if first.State != orchestrator.StateApproved || first.Kind != "runbook:paperboat/db-backup" {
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

// A run without a standing approval waits for one approver other than the person who asked
// for it; an approval starts the run.
func TestAnApprovalStartsARunThatWaitedForADecision(t *testing.T) {
	handler, orch := withIncident(t)
	t.Cleanup(orch.WaitForApplies)
	run := startedRun(t, handler, "/api/v1/runbooks/paperboat/db-backup")
	if run.State != orchestrator.StateAwaitingApproval {
		t.Fatalf("run = %+v, want a run that waits for a decision", run)
	}
	var detail struct {
		Required  int `json:"approvers_required"`
		Requester struct {
			Name       string `json:"name"`
			MayApprove bool   `json:"may_approve"`
		} `json:"requester"`
	}
	answer := ask(handler, "GET", "/api/v1/work-items/"+run.ID)
	if err := json.Unmarshal(answer.Body.Bytes(), &detail); err != nil || detail.Required != 1 ||
		detail.Requester.Name != "alice" || detail.Requester.MayApprove {
		t.Errorf("detail = %+v, %v; want 1 approver and alice, who may not approve", detail, err)
	}
	decide := func(user, body string) (int, string) {
		answer := send(handler, "POST", "/api/v1/work-items/"+run.ID+"/decision", user, body)
		return answer.Code, answer.Body.String()
	}
	if code, body := decide("carol", `{"decision":"request_changes","comment":"use api"}`); code !=
		http.StatusBadRequest || !strings.Contains(body, "approve or reject it") {
		t.Errorf("request changes: %d %s, want 400", code, body)
	}
	if code, body := decide("alice", `{"decision":"approve"}`); code != http.StatusForbidden ||
		!strings.Contains(body, "alice asked for "+run.ID) {
		t.Errorf("approval by the person who asked: %d %s, want 403", code, body)
	}
	if code, body := decide("carol", `{"decision":"approve"}`); code != http.StatusOK {
		t.Fatalf("approve: %d %s", code, body)
	}
	waitForEnd(t, orch, run.ID)
	grants := eventsOf(t, orch, "grant.issued")
	if len(grants) != 1 || grants[0].WorkItem != run.ID {
		t.Fatalf("grants = %+v, want one for %s", grants, run.ID)
	}
	if approvers, _ := grants[0].Data["approvers"].([]any); len(approvers) != 1 ||
		approvers[0] != "carol" {
		t.Errorf("the grant names %v, want carol", grants[0].Data["approvers"])
	}
}
