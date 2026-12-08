package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// A decision from outside the dashboard carries the binding of the plan that the person saw.
// The binding of an older plan is refused, and no approval is recorded.
func TestADecisionWithTheBindingOfAnOlderPlanIsRefused(t *testing.T) {
	o := approvalOrchestrator(t, `{"t3_approvers": 1}`)
	wi := tieredItem(t, o, "WI-0001", "T3", StateAwaitingApproval)
	older := Binding(wi.Commit, map[string]string{"30-data": "older-plan"})
	_, err := o.Decide(context.Background(), wi.ID, Decision{User: "alice",
		Decision: "approve", Binding: older})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "changed after this") {
		t.Fatalf("error = %v, want a conflict for a plan that changed", err)
	}
	if approvals, err := o.Approvals(wi.ID); err != nil || len(approvals) != 0 {
		t.Errorf("approvals %+v, %v; want none", approvals, err)
	}
	current, err := o.Binding(wi)
	if err != nil {
		t.Fatal(err)
	}
	wi, err = o.Decide(context.Background(), wi.ID, Decision{User: "alice",
		Decision: "approve", Binding: current})
	if err != nil || wi.State != StateApproved {
		t.Errorf("the binding of the current plan gave state %s and error %v, want %s",
			wi.State, err, StateApproved)
	}
}

// Only an approved or scheduled work item is applied. Apply refuses any other state and
// leaves the work item in it, with no grant.
func TestApplyRefusesAWorkItemThatIsNotApproved(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	for i, state := range []string{StatePlanned, StateAwaitingApproval, StateChangesRequested,
		StateRejected, StateDone} {
		wi := tieredItem(t, o, fmt.Sprintf("WI-%04d", i+1), "T2", state)
		_, err := o.Apply(context.Background(), wi.ID)
		if err == nil || !strings.Contains(err.Error(), "is in state "+state+
			" and cannot be applied") {
			t.Errorf("state %s: error = %v, want a refusal", state, err)
		}
		if got := storedState(t, o, wi.ID); got != state {
			t.Errorf("state %s: the work item is now in state %s", state, got)
		}
	}
	grants, err := o.Broker.List(true)
	if err != nil || len(grants) != 0 {
		t.Errorf("grants %+v, %v; want none", grants, err)
	}
}
