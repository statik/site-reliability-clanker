package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// approverOrchestrator has the runbooks of this repository and drop-database of tier T3,
// the admin carol and the approvers alice and bob, and a broker that reads the approval
// settings of the forge, as the control plane wires it.
func approverOrchestrator(t *testing.T) (*Orchestrator, *fakeRunners) {
	t.Helper()
	o, runners := runbookOrchestrator(t, extraRunbooks)
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('bob', 'Bob Okafor', 'approver', 'bob@example.com')`); err != nil {
		t.Fatal(err)
	}
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	o.Broker, err = broker.New(o.DB, o.Clock, key, &refusingIssuer{},
		func() (policy.Approvals, error) { return ApprovalSettings(o.Forge) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.WaitForApplies)
	return o, runners
}

// grantApprovers returns the approvers that the grant of the work item names.
func grantApprovers(t *testing.T, o *Orchestrator, id string) string {
	t.Helper()
	grants, err := o.Broker.List(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, grant := range grants {
		if grant.WorkItem == id {
			return strings.Join(grant.Approvers, ",")
		}
	}
	return ""
}

// With two approvers for tier T3, the person who asked for a run does not count: another
// approver decides, and the person who asked can still reject.
func TestThePersonWhoAskedForARunDoesNotApproveIt(t *testing.T) {
	o, runners := approverOrchestrator(t)
	setSettings(t, o, `{"t3_approvers": 2}`)
	wi := requestRestart(t, o)
	requester, mayApprove, err := o.RunRequester(wi)
	if err != nil || requester != "carol" || mayApprove {
		t.Fatalf("requester = %q, %v, %v; want carol, who may not approve", requester,
			mayApprove, err)
	}
	_, err = approve(t, o, wi.ID, "carol")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "carol asked for "+wi.ID) {
		t.Fatalf("approval by carol = %v, want a refusal that says why", err)
	}
	if state := storedState(t, o, wi.ID); state != StateAwaitingApproval ||
		len(runners.jobs) != 0 {
		t.Fatalf("after the refusal %s with %d jobs, want a run that still waits", state,
			len(runners.jobs))
	}
	if _, err := approve(t, o, wi.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if state := storedState(t, o, wi.ID); state != StateDone {
		t.Errorf("the run ended %s, want Done", state)
	}
	if got := grantApprovers(t, o, wi.ID); got != "alice" {
		t.Errorf("the grant names %q, want alice", got)
	}
	rejected := requestRestart(t, o)
	if _, err := o.Decide(context.Background(), rejected.ID, Decision{User: "carol",
		Decision: "reject", Comment: "asked by mistake"}); err != nil {
		t.Errorf("a reject by the person who asked = %v, want it recorded", err)
	}
}

// With one approver for tier T3, one person approves alone: the person who asked may approve
// the run, and the broker issues its grant.
func TestWhenOnePersonApprovesAloneThePersonWhoAskedApprovesTheRun(t *testing.T) {
	o, _ := approverOrchestrator(t)
	setSettings(t, o, `{"t3_approvers": 1}`)
	wi := requestRestart(t, o)
	if _, mayApprove, err := o.RunRequester(wi); err != nil || !mayApprove {
		t.Fatalf("may approve = %v, %v; want true", mayApprove, err)
	}
	if _, err := approve(t, o, wi.ID, "carol"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if state := storedState(t, o, wi.ID); state != StateDone {
		t.Errorf("the run ended %s, want Done", state)
	}
	if got := grantApprovers(t, o, wi.ID); got != "carol" {
		t.Errorf("the grant names %q, want carol", got)
	}
}

// A run of tier T3 needs two approvers besides the person who asked.
func TestARunOfTierT3NeedsTwoApproversBesideThePersonWhoAsked(t *testing.T) {
	o, runners := approverOrchestrator(t)
	setSettings(t, o, `{"t3_approvers": 2}`)
	wi, err := o.RequestRunbook(RunbookRequest{Pack: "paperboat",
		Env: "local", Name: "drop-database",
		Actor: "carol"})
	if err != nil || wi.State != StateAwaitingApproval || wi.Tier != "T3" {
		t.Fatalf("request = %+v, %v", wi, err)
	}
	if _, err := approve(t, o, wi.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if valid, err := o.ValidApprovers(wi); err != nil || strings.Join(valid, ",") != "alice" {
		t.Errorf("valid approvers %v, %v; want alice", valid, err)
	}
	if state := storedState(t, o, wi.ID); state != StateAwaitingApproval {
		t.Fatalf("after one approval the run is %s, want it to wait", state)
	}
	if _, err := approve(t, o, wi.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if state := storedState(t, o, wi.ID); state != StateDone || len(runners.jobs) != 1 {
		t.Errorf("after two approvals %s with %d jobs, want Done", state, len(runners.jobs))
	}
	if got := grantApprovers(t, o, wi.ID); got != "alice,bob" {
		t.Errorf("the grant names %q, want alice and bob", got)
	}
}

// When the settings change after the person who asked approved, that approval no longer
// counts, and the broker refuses a grant that names only that person.
func TestAnApprovalOfThePersonWhoAskedStopsCountingWhenTheSettingsChange(t *testing.T) {
	o, runners := approverOrchestrator(t)
	setSettings(t, o, `{"t3_approvers": 1}`)
	wi, err := o.RequestRunbook(RunbookRequest{Pack: "paperboat",
		Env: "local", Name: "drop-database",
		Actor: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Decide(context.Background(), wi.ID, Decision{User: "carol",
		Decision: "approve", ScheduledFor: "2026-11-21T04:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if state := storedState(t, o, wi.ID); state != StateScheduled {
		t.Fatalf("state %s, want Scheduled", state)
	}
	setSettings(t, o, `{"t3_approvers": 2}`)
	if valid, err := o.ValidApprovers(wi); err != nil || len(valid) != 0 {
		t.Errorf("valid approvers %v, %v; want none", valid, err)
	}
	_, err = o.Broker.Issue(broker.Request{WorkItem: wi.ID, Env: "local", Layer: "runbook",
		Kind: broker.KindRunbook, Tier: "T3", Approvers: []string{"carol"}, Requester: "carol"})
	if err == nil || !strings.Contains(err.Error(), `besides "carol"`) {
		t.Errorf("a grant that names only carol = %v, want a refusal", err)
	}
	if len(runners.jobs) != 0 {
		t.Errorf("%d jobs ran", len(runners.jobs))
	}
}

// A run that an incident started records each run again on the incident, also the run again
// of a run again.
func TestAnIncidentRecordsEachRunAgainOfItsRunbookRun(t *testing.T) {
	o, runners := incidentOrchestrator(t)
	sign(t, o, "restart-component")
	runners.err = errors.New("the rollout did not finish")
	incident, err := o.CheckIncidentRunbook("WI-0001", carol, "restart-component",
		restartWorker)
	if err != nil {
		t.Fatal(err)
	}
	first, err := o.RunRunbook(context.Background(),
		o.IncidentRunbookRequest(incident, carol, "restart-component", restartWorker))
	if err != nil {
		t.Fatal(err)
	}
	second, err := o.RunAgain(first.ID, carol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Apply(context.Background(), second.ID); err != nil {
		t.Fatal(err)
	}
	third, err := o.RunAgain(second.ID, carol)
	if err != nil {
		t.Fatal(err)
	}
	started := eventsOf(t, o, "WI-0001")["incident.runbook_started"]
	if len(started) != 3 {
		t.Fatalf("incident.runbook_started = %d events, want 3", len(started))
	}
	for i, want := range []struct{ run, retryOf string }{{first.ID, ""}, {second.ID, first.ID},
		{third.ID, second.ID}} {
		retryOf, _ := started[i].Data["retry_of"].(string)
		if started[i].Data["run"] != want.run || retryOf != want.retryOf {
			t.Errorf("event %d = %v, want run %s after %q", i, started[i].Data, want.run,
				want.retryOf)
		}
	}
	if !strings.Contains(started[1].Summary, "runs again as "+second.ID+", after "+first.ID) {
		t.Errorf("summary = %q", started[1].Summary)
	}
}
