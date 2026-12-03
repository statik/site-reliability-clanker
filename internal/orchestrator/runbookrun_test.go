package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

var restartWorker = map[string]string{"component": "worker"}

// decisionOrchestrator has the runbooks of this repository, the admin carol and the
// approver alice, and a runner that answers each job with no output.
func decisionOrchestrator(t *testing.T) (*Orchestrator, *fakeRunners) {
	t.Helper()
	o, runners := runbookOrchestrator(t, nil)
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com')`); err != nil {
		t.Fatal(err)
	}
	runners.result = jobspec.Result{Status: jobspec.StatusOK}
	t.Cleanup(o.WaitForApplies)
	return o, runners
}

func requestRestart(t *testing.T, o *Orchestrator) WorkItem {
	t.Helper()
	wi, err := o.RequestRunbook(RunbookRequest{Pack: "paperboat",
		Env: "local", Name: "restart-component",
		Params: restartWorker, Actor: "carol", Trigger: "Started by Carol Reyes"})
	if err != nil {
		t.Fatal(err)
	}
	return wi
}

// A runbook that no standing approval covers waits for a decision. An approval runs it with
// the inputs of the request, under a grant that names the approver.
func TestARunWithoutAStandingApprovalWaitsForADecisionAndThenRuns(t *testing.T) {
	o, runners := decisionOrchestrator(t)
	wi := requestRestart(t, o)
	if wi.State != StateAwaitingApproval || wi.Tier != "T1" || len(runners.jobs) != 0 {
		t.Fatalf("request = %+v with %d jobs; want a decision before any job", wi,
			len(runners.jobs))
	}
	if want := "Run the runbook restart-component of paperboat on local with " +
		"component=worker."; wi.
		Explanation.Sentence != want {
		t.Errorf("sentence = %q, want %q", wi.Explanation.Sentence, want)
	}
	if need, err := o.ApproversNeeded(wi); err != nil || need != 1 {
		t.Errorf("approvers needed = %d, %v; want 1 for a run of tier T1", need, err)
	}
	requested := eventData(t, o, "approval.requested")
	if requested["approvers_required"] != float64(1) || requested["sentence"] !=
		wi.Explanation.Sentence {
		t.Errorf("approval.requested = %v", requested)
	}
	if _, err := o.Decide(context.Background(), wi.ID, Decision{User: "alice",
		Decision: "approve"}); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if state := storedState(t, o, wi.ID); state != StateDone {
		t.Fatalf("the approved run ended %s, want Done", state)
	}
	if len(runners.jobs) != 1 || runners.jobs[0].Runbook != "paperboat/restart-component" ||
		runners.jobs[0].Params["component"] != "worker" {
		t.Errorf("runner jobs = %+v, want restart-component with component=worker",
			runners.jobs)
	}
	if approvers := eventData(t, o, "grant.issued")["approvers"]; len(approvers.([]any)) != 1 ||
		approvers.([]any)[0] != "alice" {
		t.Errorf("the grant names %v, want alice", approvers)
	}
}

func TestARunOfARunbookIsApprovedOrRejectedAndHasNoChangesToRequest(t *testing.T) {
	o, runners := decisionOrchestrator(t)
	wi := requestRestart(t, o)
	_, err := o.Decide(context.Background(), wi.ID, Decision{User: "alice",
		Decision: "request_changes", Comment: "use api"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "approve or reject it") {
		t.Errorf("request changes = %v, want a refusal", err)
	}
	if _, err := o.Decide(context.Background(), wi.ID, Decision{User: "alice",
		Decision: "reject", Comment: "not now"}); err != nil {
		t.Fatal(err)
	}
	if state := storedState(t, o, wi.ID); state != StateRejected || len(runners.jobs) != 0 {
		t.Errorf("state %s with %d jobs, want Rejected with none", state, len(runners.jobs))
	}
}

// A request is checked before its work item exists, whatever the approval.
func TestARunbookRequestIsCheckedBeforeAWorkItemExists(t *testing.T) {
	o, runners := runbookOrchestrator(t, extraRunbooks)
	cases := map[string]struct {
		request RunbookRequest
		want    string
	}{
		"a value outside the set": {RunbookRequest{Pack: "paperboat",
			Env: "local", Name: "restart-component",
			Params: map[string]string{"component": "postgres"}}, "is not one of"},
		"a runbook that does not exist": {RunbookRequest{Pack: "paperboat",
			Env: "local", Name: "drop-it"},
			"has no definition"},
		"a definition without a script": {RunbookRequest{Pack: "paperboat",
			Env: "local", Name: "no-script"},
			"no script"},
		"an unknown environment": {RunbookRequest{Pack: "paperboat",
			Env: "moon", Name: "restart-component",
			Params: restartWorker}, "is not configured"},
	}
	for label, tc := range cases {
		if _, err := o.RequestRunbook(tc.request); err == nil ||
			!strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want one with %q", label, err, tc.want)
		}
	}
	wantNothingStarted(t, o, runners)
}

// A run of a runbook that failed runs again with the same inputs: at once under a standing
// approval, after a decision without one.
func TestAFailedRunOfARunbookRunsAgainWithTheSameInputs(t *testing.T) {
	o, runners := decisionOrchestrator(t)
	sign(t, o, "restart-component")
	runners.err = errors.New("the rollout did not finish")
	failed, err := o.RunRunbook(context.Background(), RunbookRequest{Pack: "paperboat",
		Env:  "local",
		Name: "restart-component", Params: restartWorker, Actor: "carol",
		Title: "Restart a component (worker)"})
	if err != nil || failed.State != StateFailed {
		t.Fatalf("first run = %s, %v; want Failed", failed.State, err)
	}
	if check, err := o.CheckRunAgain(failed); err != nil || !check.Possible {
		t.Fatalf("run again = %+v, %v; want possible", check, err)
	}
	runners.err = nil
	again, err := o.RunAgain(failed.ID, carol)
	if err != nil || again.State != StateApproved || again.RetryOf != failed.ID ||
		again.Title != failed.Title || again.Trigger != "Run again of "+failed.ID+
		" by Carol Reyes" {
		t.Fatalf("run again = %+v, %v; want an approved run that names %s", again, err,
			failed.ID)
	}
	if done, err := o.Apply(context.Background(), again.ID); err != nil ||
		done.State != StateDone {
		t.Fatalf("the run again ended %s, %v", done.State, err)
	}
	if got := runners.jobs[1].Params["component"]; len(runners.jobs) != 2 || got != "worker" {
		t.Errorf("the second job has component %q, want worker", got)
	}
	if _, err := o.RunAgain(failed.ID, carol); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "already runs again as "+again.ID) {
		t.Errorf("a second run again: %v, want a refusal that names %s", err, again.ID)
	}
	if _, err := o.RunAgain(again.ID, carol); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "state Done") {
		t.Errorf("run again of a run that is Done: %v, want a refusal", err)
	}
	if err := o.RevokeStandingApproval("paperboat", "restart-component", "carol"); err != nil {
		t.Fatal(err)
	}
	runners.err = errors.New("the rollout did not finish")
	second, err := o.RequestRunbook(RunbookRequest{Pack: "paperboat",
		Env: "local", Name: "restart-component",
		Params: restartWorker, Actor: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Decide(context.Background(), second.ID, Decision{User: "alice",
		Decision: "approve"}); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	decided, err := o.RunAgain(second.ID, carol)
	if err != nil || decided.State != StateAwaitingApproval {
		t.Errorf("run again without a standing approval = %s, %v; want a decision",
			decided.State, err)
	}
}

func TestOnlyARunOfARunbookNeedsAtLeastOneApprover(t *testing.T) {
	o, _ := runbookOrchestrator(t, nil)
	for kind, want := range map[string]int{"runbook:paperboat/db-backup": 1, "app-upgrade": 0} {
		if need, err := o.ApproversNeeded(WorkItem{Kind: kind, Tier: "T1"}); err != nil ||
			need != want {
			t.Errorf("%s of tier T1 needs %d, %v; want %d", kind, need, err, want)
		}
	}
	if need, err := o.ApproversNeeded(WorkItem{Kind: "runbook:x", Tier: "T3"}); err != nil ||
		need != 2 {
		t.Errorf("a run of tier T3 needs %d, %v; want the 2 of the tier", need, err)
	}
}
