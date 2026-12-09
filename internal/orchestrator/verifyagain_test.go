package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// verifyAgainOrchestrator returns an orchestrator of the local environment with a work item
// WI-0001 of the kind that failed in its verification of the layers, failed by the actor.
func verifyAgainOrchestrator(t *testing.T, kind, layers, actor string) *Orchestrator {
	t.Helper()
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv}
	storeItem(t, o, "WI-0001", kind, StateVerifying, "local", layers)
	if _, err := o.Transition("WI-0001", StateFailed, actor,
		"after 90 s the application does not report healthy version 1.0.0"); err != nil {
		t.Fatal(err)
	}
	return o
}

// passVerify passes the verification of every work item.
func passVerify(context.Context, WorkItem) (VerifyResult, error) {
	return VerifyResult{OK: true, Checks: []string{"check ready answers 200"}}, nil
}

// stateChanges returns the changes of state of a work item as "actor: from → to".
func stateChanges(t *testing.T, o *Orchestrator, id string) []string {
	t.Helper()
	changes := []string{}
	for _, e := range eventsOf(t, o, id)["workitem.state_changed"] {
		changes = append(changes, e.Actor+": "+e.Data["from"].(string)+" → "+
			e.Data["to"].(string))
	}
	return changes
}

func TestAWorkItemThatFailedInItsVerificationIsVerifiedAgainAndEndsDone(t *testing.T) {
	o := verifyAgainOrchestrator(t, KindBlankSlate, `["40-platform","50-app"]`, "verifier")
	o.Hooks.Verify = passVerify
	applied := []string{}
	o.Hooks.Applied = func(_ context.Context, wi WorkItem) { applied = append(applied, wi.ID) }
	failed, err := o.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	again, err := o.CheckRunAgain(failed)
	if err != nil || again.Possible || !strings.Contains(again.Reason, "Use Verify again") ||
		!strings.Contains(again.Reason, "debug session") {
		t.Errorf("run again = %+v, %v; want a refusal that points to Verify again", again, err)
	}
	if check, err := o.CheckVerifyAgain(failed); err != nil || !check.Possible {
		t.Fatalf("verify again = %+v, %v; want possible", check, err)
	}
	wi, err := o.VerifyAgain("WI-0001", carol)
	if err != nil || wi.State != StateVerifying {
		t.Fatalf("VerifyAgain = %+v, %v; want the work item in Verifying", wi, err)
	}
	o.WaitForApplies()
	if state := storedState(t, o, "WI-0001"); state != StateDone {
		t.Errorf("state after the verification passed = %s, want Done", state)
	}
	want := []string{"verifier: Verifying → Failed", "carol: Failed → Verifying",
		"orchestrator: Verifying → Done"}
	if got := stateChanges(t, o, "WI-0001"); strings.Join(got, "; ") != strings.Join(want, "; ") {
		t.Errorf("state changes %v, want %v", got, want)
	}
	events := eventsOf(t, o, "WI-0001")
	if requested := events["verify.requested"]; len(requested) != 1 ||
		requested[0].Actor != "carol" || !strings.Contains(requested[0].Summary, "Carol Reyes") {
		t.Errorf("verify.requested events %+v; want one by carol", requested)
	}
	if len(events["verify.passed"]) != 1 || len(applied) != 1 {
		t.Errorf("verify.passed events %v, Applied ran for %v; want one each",
			events["verify.passed"], applied)
	}
	done, err := o.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	if check, err := o.CheckVerifyAgain(done); err != nil || check.Possible ||
		!strings.Contains(check.Reason, "state Done") {
		t.Errorf("verify again of a work item that is done = %+v, %v", check, err)
	}
}

func TestAVerifyAgainThatFailsEndsFailedWithTheNewReasonAndNoRollback(t *testing.T) {
	o := verifyAgainOrchestrator(t, "app-upgrade", `["50-app"]`, "orchestrator")
	if _, err := o.DB.Exec(`UPDATE work_items SET pr_id = 7 WHERE id = 'WI-0001'`); err != nil {
		t.Fatal(err)
	}
	o.Hooks.Verify = failVerify
	if _, err := o.VerifyAgain("WI-0001", carol); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	wi, err := o.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := o.Outcome(wi)
	if err != nil || wi.State != StateFailed || outcome.By != "verifier" ||
		outcome.Reason != "the canary check failed" {
		t.Errorf("state %s, outcome %+v, %v; want Failed by the verifier with the new reason",
			wi.State, outcome, err)
	}
	events := eventsOf(t, o, "WI-0001")
	if len(events["verify.failed"]) != 1 || len(events["rollback.authorized"]) != 0 {
		t.Errorf("events %v; want one verify.failed and no rollback", events)
	}
	if items, err := o.List(); err != nil || len(items) != 1 {
		t.Errorf("%d work items, %v; a verify again must start no rollback", len(items), err)
	}
	if check, err := o.CheckVerifyAgain(wi); err != nil || !check.Possible {
		t.Errorf("verify again after a failed verify again = %+v, %v; want possible", check, err)
	}
}

func TestOnlyAWorkItemThatFailedInItsVerificationIsVerifiedAgain(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv}
	cases := []struct {
		id, state, from, by string
		possible            bool
		reason              string
	}{
		{"WI-0001", StateDone, StateVerifying, "orchestrator", false, "state Done"},
		{"WI-0002", StateFailed, StateApplying, "runner", false,
			"failed during Applying, before its verification"},
		{"WI-0003", StateFailed, StateApplying, "verifier", true, ""},
		{"WI-0004", StateFailed, StateVerifying, "orchestrator", true, ""},
		{"WI-0005", StateRolledBack, StateVerifying, "orchestrator", false, "state RolledBack"},
	}
	for index, c := range cases {
		storeItem(t, o, c.id, "app-upgrade", c.from, "local", `["50-app"]`)
		wi, err := o.Transition(c.id, c.state, c.by, "a reason")
		if err != nil {
			t.Fatal(err)
		}
		// Each work item has its own layer, so none is later work of another.
		if _, err := o.DB.Exec(`UPDATE work_items SET layers = $1 WHERE id = $2`,
			`["layer-`+c.id+`"]`, c.id); err != nil {
			t.Fatal(err)
		}
		wi.Layers = []string{"layer-" + c.id}
		check, err := o.CheckVerifyAgain(wi)
		if err != nil || check.Possible != c.possible || !strings.Contains(check.Reason, c.reason) {
			t.Errorf("case %d, %s from %s by %s: %+v, %v", index, c.state, c.from, c.by, check,
				err)
		}
		if c.possible {
			continue
		}
		if _, err := o.VerifyAgain(c.id, carol); !errors.Is(err, ErrConflict) {
			t.Errorf("verify again of %s: %v, want ErrConflict", c.id, err)
		}
	}
}

func TestAVerificationThatAStopEndedIsVerifiedAgain(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv}
	storeItem(t, o, "WI-0001", KindBlankSlate, StateVerifying, "local", `["50-app"]`)
	if _, err := o.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	wi, err := o.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	if check, err := o.CheckVerifyAgain(wi); wi.State != StateFailed || err != nil ||
		!check.Possible {
		t.Errorf("state %s, verify again = %+v, %v; want possible after a stop", wi.State,
			check, err)
	}
}

func TestLaterWorkThatAppliedTheSameLayerBlocksVerifyAgain(t *testing.T) {
	o := verifyAgainOrchestrator(t, KindBlankSlate, `["40-platform","50-app"]`, "verifier")
	storeItem(t, o, "WI-0002", "drift", StateRejected, "local", `["50-app"]`)
	storeItem(t, o, "WI-0003", "drift", StateFailed, "other", `["50-app"]`)
	if _, err := o.DB.Exec(`INSERT INTO jobs (work_item, layer, kind, status, started_at)
		VALUES ('WI-0003', '50-app', 'apply', 'failed', 'then')`); err != nil {
		t.Fatal(err)
	}
	failed, err := o.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	if check, err := o.CheckVerifyAgain(failed); err != nil || !check.Possible {
		t.Fatalf("verify again with later work that applied nothing here = %+v, %v", check, err)
	}
	storeItem(t, o, "WI-0004", "drift", StateAwaitingApproval, "local", `["50-app"]`)
	if check, err := o.CheckVerifyAgain(failed); err != nil || check.Possible ||
		check.Blocker != "WI-0004" || !strings.Contains(check.Reason, "is open") {
		t.Errorf("verify again while WI-0004 is open = %+v, %v", check, err)
	}
	if _, err := o.Transition("WI-0004", StateFailed, "runner", "the apply failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DB.Exec(`INSERT INTO jobs (work_item, layer, kind, status, started_at)
		VALUES ('WI-0004', '50-app', 'apply', 'failed', 'then')`); err != nil {
		t.Fatal(err)
	}
	check, err := o.CheckVerifyAgain(failed)
	if err != nil || check.Possible || check.Blocker != "WI-0004" ||
		!strings.Contains(check.Reason, "WI-0004 came after WI-0001 and applied layer 50-app") {
		t.Errorf("verify again after WI-0004 applied = %+v, %v", check, err)
	}
	again, err := o.CheckRunAgain(failed)
	if err != nil || strings.Contains(again.Reason, "Verify again") ||
		!strings.Contains(again.Reason, "Find the cause with a debug session") {
		t.Errorf("run again = %+v, %v; want only the debug session", again, err)
	}
}

func TestASecondVerifyAgainWaitsForTheFirst(t *testing.T) {
	o := verifyAgainOrchestrator(t, KindBlankSlate, `["50-app"]`, "verifier")
	release := make(chan struct{})
	o.Hooks.Verify = func(ctx context.Context, wi WorkItem) (VerifyResult, error) {
		<-release
		return passVerify(ctx, wi)
	}
	if _, err := o.VerifyAgain("WI-0001", carol); err != nil {
		t.Fatal(err)
	}
	_, err := o.VerifyAgain("WI-0001", carol)
	close(release)
	o.WaitForApplies()
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "state Verifying") {
		t.Errorf("second verify again: %v, want a refusal while the first runs", err)
	}
	if got := eventsOf(t, o, "WI-0001")["verify.requested"]; len(got) != 1 {
		t.Errorf("verify.requested events %v, want one", got)
	}
}
