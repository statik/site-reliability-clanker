package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// verificationFailed stores a blank slate of the local environment that every layer applied
// and that failed in its verification.
func verificationFailed(t *testing.T, orch *orchestrator.Orchestrator) orchestrator.WorkItem {
	t.Helper()
	wi, err := orch.Create(orchestrator.NewWorkItem{Title: "Deploy local",
		Kind: orchestrator.KindBlankSlate, Env: "local", Layers: orchestrator.Layers,
		Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct{ state, by string }{{orchestrator.StateApplying, "orchestrator"},
		{orchestrator.StateVerifying, "orchestrator"}, {orchestrator.StateFailed, "verifier"}}
	for _, step := range steps {
		wi, err = orch.Transition(wi.ID, step.state, step.by,
			"after 90 s the application does not report healthy version 1.0.0 (check ready "+
				"got no answer, version unknown)")
		if err != nil {
			t.Fatal(err)
		}
	}
	return wi
}

// verifyAgainAs asks to verify the work item again as the user and returns the status and
// the body. It waits until the verification that the answer started has ended.
func verifyAgainAs(t *testing.T, handler http.Handler, orch *orchestrator.Orchestrator, user,
	id string) (int, string) {
	t.Helper()
	answer := askAs(handler, user, "POST", "/api/v1/work-items/"+id+"/verify-again")
	orch.WaitForApplies()
	return answer.Code, answer.Body.String()
}

func TestAnApproverVerifiesAWorkItemAgainAndItEndsDone(t *testing.T) {
	handler, orch := withRunAgain(t)
	t.Cleanup(orch.WaitForApplies)
	failed := verificationFailed(t, orch)
	before := detailOf(t, handler, failed.ID)
	if !before.VerifyAgain.Possible ||
		strings.Join(before.VerifyAgain.Roles, ",") != "approver,admin" ||
		before.RunAgain.Possible || !strings.Contains(before.RunAgain.Reason, "Verify again") {
		t.Fatalf("detail before = %+v", before)
	}
	if code, body := verifyAgainAs(t, handler, orch, "vera", failed.ID); code !=
		http.StatusForbidden || !strings.Contains(body, "approver, admin") {
		t.Errorf("vera verifies again: %d %s, want 403", code, body)
	}
	code, body := verifyAgainAs(t, handler, orch, "alice", failed.ID)
	var answered orchestrator.WorkItem
	if err := json.Unmarshal([]byte(body), &answered); err != nil || code != http.StatusOK ||
		answered.ID != failed.ID || answered.State != orchestrator.StateVerifying {
		t.Fatalf("alice verifies again: %d %s, want the work item in Verifying", code, body)
	}
	after := detailOf(t, handler, failed.ID)
	if after.WorkItem.State != orchestrator.StateDone || after.VerifyAgain.Possible ||
		after.Outcome.From != orchestrator.StateVerifying {
		t.Errorf("detail after = %+v, want Done", after)
	}
	if code, body := verifyAgainAs(t, handler, orch, "alice", failed.ID); code !=
		http.StatusConflict || !strings.Contains(body, "state Done") {
		t.Errorf("verify again of a work item that is done: %d %s, want 409", code, body)
	}
}

func TestAVerifyAgainThatFailsShowsTheNewReason(t *testing.T) {
	handler, orch := withRunAgain(t)
	t.Cleanup(orch.WaitForApplies)
	orch.Hooks.Verify = func(context.Context, orchestrator.WorkItem) (orchestrator.VerifyResult,
		error) {
		return orchestrator.VerifyResult{Reason: "the address of the application gave no " +
			"answer for 10 minutes; a new load balancer can take several minutes"}, nil
	}
	failed := verificationFailed(t, orch)
	if code, body := verifyAgainAs(t, handler, orch, "carol", failed.ID); code != http.StatusOK {
		t.Fatalf("carol verifies again: %d %s", code, body)
	}
	after := detailOf(t, handler, failed.ID)
	if after.WorkItem.State != orchestrator.StateFailed || after.Outcome.By != "verifier" ||
		!strings.Contains(after.Outcome.Reason, "gave no answer for 10 minutes") ||
		!after.VerifyAgain.Possible {
		t.Errorf("detail after = %+v, want Failed with the new reason and Verify again", after)
	}
}

func TestOnlyAWorkItemThatFailedInItsVerificationIsVerifiedAgain(t *testing.T) {
	handler, orch := withRunAgain(t)
	t.Cleanup(orch.WaitForApplies)
	failed := failedItem(t, orch, "drift")
	if detail := detailOf(t, handler, failed.ID); detail.VerifyAgain.Possible {
		t.Errorf("verify again of a failed apply = %+v, want a refusal", detail.VerifyAgain)
	}
	if code, body := verifyAgainAs(t, handler, orch, "alice", failed.ID); code !=
		http.StatusConflict || !strings.Contains(body, "before its verification") {
		t.Errorf("verify again of a failed apply: %d %s, want 409", code, body)
	}
	if code, body := verifyAgainAs(t, handler, orch, "alice", "WI-9999"); code !=
		http.StatusNotFound {
		t.Errorf("verify again of no work item: %d %s, want 404", code, body)
	}
}
