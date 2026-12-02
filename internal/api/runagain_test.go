package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// unreachableRunner fails every job, as a runner that cannot reach its target does.
type unreachableRunner struct{}

func (unreachableRunner) Run(context.Context, jobspec.Job) (jobspec.Result, error) {
	return jobspec.Result{}, errors.New("the runner cannot reach the target")
}

// withRunAgain returns the handler of a demo server whose runner fails every job, with the
// viewer vera, the approver alice and the admin carol, and its orchestrator.
func withRunAgain(t *testing.T) (http.Handler, *orchestrator.Orchestrator) {
	t.Helper()
	handler, orch := withPlatform(t)
	orch.Runners = unreachableRunner{}
	if _, err := orch.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('vera', 'Vera Lind', 'viewer', 'vera@example.com'),
		('alice', 'Alice Ng', 'approver', 'alice@example.com')`); err != nil {
		t.Fatal(err)
	}
	return handler, orch
}

func askAs(handler http.Handler, user, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	request.Header.Set("X-Clanker-User", user)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

// failedItem stores a work item of the kind for every layer of the local environment that
// failed in its apply.
func failedItem(t *testing.T, orch *orchestrator.Orchestrator, kind string) orchestrator.WorkItem {
	t.Helper()
	wi, err := orch.Create(orchestrator.NewWorkItem{Title: "Deploy local", Kind: kind,
		Env: "local", Layers: orchestrator.Layers, Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{orchestrator.StateApplying, orchestrator.StateFailed} {
		wi, err = orch.Transition(wi.ID, state, "runner", "the apply of 20-cluster failed")
		if err != nil {
			t.Fatal(err)
		}
	}
	return wi
}

// runAgainAs asks to run the work item again as the user and returns the status and, when
// the answer is a work item, that work item. A new work item is planned in the background:
// it waits until that plan failed on the runner, so that nothing writes after the test.
func runAgainAs(t *testing.T, handler http.Handler, orch *orchestrator.Orchestrator, user,
	id string) (int, orchestrator.WorkItem, string) {
	t.Helper()
	answer := askAs(handler, user, "POST", "/api/v1/work-items/"+id+"/run-again")
	if answer.Code != http.StatusOK {
		return answer.Code, orchestrator.WorkItem{}, answer.Body.String()
	}
	var wi orchestrator.WorkItem
	if err := json.Unmarshal(answer.Body.Bytes(), &wi); err != nil {
		t.Fatal(err)
	}
	waitForEvent(t, orch, "workitem.state_changed", func(e audit.Event) bool {
		return e.WorkItem == wi.ID && e.Data["to"] == orchestrator.StateFailed
	})
	return answer.Code, wi, answer.Body.String()
}

func TestOnlyTheRolesThatStartTheWorkRunItAgain(t *testing.T) {
	handler, orch := withRunAgain(t)
	blankSlate := failedItem(t, orch, orchestrator.KindBlankSlate)
	for _, user := range []string{"vera", "alice"} {
		if code, _, body := runAgainAs(t, handler, orch, user, blankSlate.ID); code !=
			http.StatusForbidden || !strings.Contains(body, "admin") {
			t.Errorf("%s runs a blank slate again: %d %s, want 403", user, code, body)
		}
	}
	code, again, body := runAgainAs(t, handler, orch, "carol", blankSlate.ID)
	if code != http.StatusOK || again.RetryOf != blankSlate.ID {
		t.Fatalf("carol runs a blank slate again: %d %s", code, body)
	}

	drift := failedItem(t, orch, "drift")
	if code, _, body := runAgainAs(t, handler, orch, "vera", drift.ID); code !=
		http.StatusForbidden {
		t.Errorf("vera runs a drift reconciliation again: %d %s, want 403", code, body)
	}
	if code, again, body := runAgainAs(t, handler, orch, "alice", drift.ID); code !=
		http.StatusOK || again.RetryOf != drift.ID {
		t.Errorf("alice runs a drift reconciliation again: %d %s", code, body)
	}
}

// detailOf returns the parts of the work item page about what happened and what comes next.
func detailOf(t *testing.T, handler http.Handler, id string) (detail struct {
	WorkItem orchestrator.WorkItem `json:"work_item"`
	Outcome  orchestrator.Outcome  `json:"outcome"`
	Links    orchestrator.Links    `json:"links"`
	RunAgain struct {
		orchestrator.ActionCheck
		Roles []string `json:"roles"`
	} `json:"run_again"`
	VerifyAgain struct {
		orchestrator.ActionCheck
		Roles []string `json:"roles"`
	} `json:"verify_again"`
}) {
	t.Helper()
	answer := ask(handler, "GET", "/api/v1/work-items/"+id)
	if err := json.Unmarshal(answer.Body.Bytes(), &detail); err != nil || answer.Code != 200 {
		t.Fatalf("status %d, %v: %s", answer.Code, err, answer.Body)
	}
	return detail
}

func TestTheWorkItemPagesLinkARunAgainBothWays(t *testing.T) {
	handler, orch := withRunAgain(t)
	failed := failedItem(t, orch, orchestrator.KindBlankSlate)
	before := detailOf(t, handler, failed.ID)
	if !before.RunAgain.Possible || strings.Join(before.RunAgain.Roles, ",") != "admin" ||
		before.Outcome.By != "runner" || before.Outcome.State != orchestrator.StateFailed ||
		!strings.Contains(before.Outcome.Reason, "20-cluster failed") {
		t.Fatalf("detail before = %+v", before)
	}
	_, again, _ := runAgainAs(t, handler, orch, "carol", failed.ID)
	after := detailOf(t, handler, failed.ID)
	if after.Links.RetriedBy != again.ID || after.RunAgain.Possible ||
		after.RunAgain.Blocker != again.ID {
		t.Errorf("detail of %s after = %+v, want a link to %s", failed.ID, after, again.ID)
	}
	next := detailOf(t, handler, again.ID)
	if next.WorkItem.RetryOf != failed.ID || next.Outcome.By != "runner" {
		t.Errorf("detail of %s = %+v, want a link to %s", again.ID, next, failed.ID)
	}
}

func TestNothingRunsAgainOrStartsWhileOpenWorkChangesTheSameLayers(t *testing.T) {
	handler, orch := withRunAgain(t)
	failed := failedItem(t, orch, orchestrator.KindBlankSlate)
	open, err := orch.Create(orchestrator.NewWorkItem{Title: "Drift", Kind: "drift",
		Env: "local", Layers: []string{"50-app"}, Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	code, _, body := runAgainAs(t, handler, orch, "carol", failed.ID)
	if code != http.StatusConflict || !strings.Contains(body, open.ID) {
		t.Errorf("run again with %s open: %d %s, want 409 that names it", open.ID, code, body)
	}
	answer := ask(handler, "POST", "/api/v1/environments/local/blank-slate")
	var started orchestrator.WorkItem
	if json.Unmarshal(answer.Body.Bytes(), &started) == nil && started.ID != "" {
		// The plan of a work item that should not exist runs in the background.
		waitForEvent(t, orch, "workitem.state_changed", func(e audit.Event) bool {
			return e.WorkItem == started.ID && e.Data["to"] == orchestrator.StateFailed
		})
	}
	if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), open.ID) {
		t.Errorf("blank slate with %s open: %d %s, want 409 that names it", open.ID,
			answer.Code, answer.Body)
	}
	if items, err := orch.List(); err != nil || len(items) != 2 {
		t.Errorf("%d work items, %v; the refusals must create none", len(items), err)
	}
}

func TestADecisionOnAWorkItemThatDoesNotWaitIsStillRefused(t *testing.T) {
	handler, orch := withRunAgain(t)
	wi, err := orch.Create(orchestrator.NewWorkItem{Title: "Deploy local",
		Kind: orchestrator.KindBlankSlate, Env: "local", Layers: []string{"10-network"},
		Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/api/v1/work-items/"+wi.ID+"/decision",
		strings.NewReader(`{"decision":"approve","comment":"","scheduled_for":""}`))
	request.Header.Set("X-Clanker-User", "carol")
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	if answer.Code != http.StatusConflict ||
		!strings.Contains(answer.Body.String(), "does not wait for approval") {
		t.Errorf("approve in state Detected: %d %s, want 409", answer.Code, answer.Body)
	}
}
