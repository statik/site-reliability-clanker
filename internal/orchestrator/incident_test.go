package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

var (
	alice = User{Name: "alice", Display: "Alice Ng", Role: "approver"}
	vera  = User{Name: "vera", Display: "Vera Park", Role: "viewer"}
)

// incidentOrchestrator has the runbooks of this repository, the targets of the local
// environment, and the incident WI-0001 that the Investigator escalated.
func incidentOrchestrator(t *testing.T) (*Orchestrator, *fakeRunners) {
	t.Helper()
	o, runners := runbookOrchestrator(t, nil)
	storeItem(t, o, "WI-0001", KindIncident, StateDrafting, "local", `[]`)
	if _, err := o.Transition("WI-0001", StateNeedsHuman, "investigator",
		"no routine runbook mitigates it"); err != nil {
		t.Fatal(err)
	}
	return o, runners
}

func TestOnlyAnIncidentThatNeedsAHumanTakesTheActions(t *testing.T) {
	cases := []struct {
		kind, state string
		want        error
	}{
		{KindIncident, StateNeedsHuman, nil},
		{KindIncident, StateDrafting, ErrConflict},
		{KindIncident, StateDone, ErrConflict},
		{KindIncident, StateFailed, ErrConflict},
		{KindBlankSlate, StateFailed, ErrInvalid},
	}
	for _, tc := range cases {
		check := CheckIncident(WorkItem{ID: "WI-0001", Kind: tc.kind, State: tc.state})
		if check.Possible != (tc.want == nil) || (tc.want != nil && check.cause != tc.want) {
			t.Errorf("%s in %s: %+v, want the refusal %v", tc.kind, tc.state, check, tc.want)
		}
	}
}

func TestEachActionOnAnIncidentNeedsAnApproverOrAnAdmin(t *testing.T) {
	o, _ := incidentOrchestrator(t)
	sign(t, o, "restart-component")
	component := map[string]string{"component": "api"}
	refusals := map[string]error{}
	_, refusals["resolve"] = o.ResolveIncident("WI-0001", vera, "transient")
	_, refusals["runbook"] = o.CheckIncidentRunbook("WI-0001", vera, "restart-component",
		component)
	_, refusals["debug session"] = o.OpenIncidentDebugSession("WI-0001", vera)
	_, _, refusals["change"] = o.RequestIncidentChange("WI-0001", vera, "")
	for action, err := range refusals {
		if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "viewer") {
			t.Errorf("%s by a viewer: %v, want a refusal that names the role", action, err)
		}
	}
	if state := storedState(t, o, "WI-0001"); state != StateNeedsHuman || count(t, o,
		"work_items") != 1 {
		t.Errorf("after the refusals the incident is %s with %d work items", state,
			count(t, o, "work_items"))
	}
	if _, err := o.CheckIncidentRunbook("WI-0001", alice, "restart-component",
		component); err != nil {
		t.Errorf("an approver: %v", err)
	}
}

func TestResolveNeedsANoteAndEndsTheIncidentDone(t *testing.T) {
	o, _ := incidentOrchestrator(t)
	for _, note := range []string{"", "  \n "} {
		if _, err := o.ResolveIncident("WI-0001", carol, note); !errors.Is(err, ErrInvalid) ||
			!strings.Contains(err.Error(), "a note is required") {
			t.Errorf("note %q: %v, want a refusal that asks for a note", note, err)
		}
	}
	if state := storedState(t, o, "WI-0001"); state != StateNeedsHuman {
		t.Fatalf("after the refusals the incident is %s", state)
	}
	wi, err := o.ResolveIncident("WI-0001", carol, " transient during a deployment ")
	if err != nil || wi.State != StateDone {
		t.Fatalf("resolve = %+v, %v; want Done", wi, err)
	}
	events := eventsOf(t, o, "WI-0001")
	resolved := events["incident.resolved"]
	if len(resolved) != 1 || resolved[0].Actor != "carol" ||
		resolved[0].Data["note"] != "transient during a deployment" ||
		!strings.Contains(resolved[0].Summary, "Carol Reyes") {
		t.Errorf("incident.resolved = %+v, want one by carol with the note", resolved)
	}
	outcome, err := o.Outcome(wi)
	if err != nil || outcome.By != "carol" || outcome.From != StateNeedsHuman ||
		outcome.Reason != "transient during a deployment" {
		t.Errorf("outcome = %+v, %v; want carol, from NeedsHuman, with the note", outcome, err)
	}
	if _, err := o.ResolveIncident("WI-0001", carol, "again"); !errors.Is(err, ErrConflict) {
		t.Errorf("resolve of a Done incident: %v, want a conflict", err)
	}
}

func TestARoutineRunbookRunsForAnIncidentAndTheIncidentStillNeedsAHuman(t *testing.T) {
	o, runners := incidentOrchestrator(t)
	component := map[string]string{"component": "api"}
	if _, err := o.CheckIncidentRunbook("WI-0001", carol, "restart-component",
		component); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "no standing approval") {
		t.Errorf("a runbook without a standing approval: %v, want a conflict", err)
	}
	if _, err := o.CheckIncidentRunbook("WI-0001", carol, "restart-component",
		map[string]string{"component": "postgres"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a value outside the set: %v, want an invalid request", err)
	}
	sign(t, o, "restart-component")
	incident, err := o.CheckIncidentRunbook("WI-0001", carol, "restart-component", component)
	if err != nil {
		t.Fatal(err)
	}
	run, err := o.RunRunbook(context.Background(),
		o.IncidentRunbookRequest(incident, carol, "restart-component", component))
	if err != nil {
		t.Fatal(err)
	}
	if run.ID == incident.ID || run.Env != "local" ||
		run.Kind != "runbook:paperboat/restart-component" ||
		run.Trigger != "For incident WI-0001, by Carol Reyes" || len(runners.jobs) != 1 {
		t.Errorf("run = %+v with %d jobs; want a runbook work item for the incident", run,
			len(runners.jobs))
	}
	started := eventsOf(t, o, "WI-0001")["incident.runbook_started"]
	if len(started) != 1 || started[0].Data["run"] != run.ID ||
		started[0].Data["runbook"] != "restart-component" || started[0].Actor != "carol" {
		t.Errorf("incident.runbook_started = %+v, want one that names %s", started, run.ID)
	}
	if state := storedState(t, o, "WI-0001"); state != StateNeedsHuman {
		t.Errorf("the incident is %s after the run, want NeedsHuman", state)
	}
}

func TestTheRoutineRunbooksAreTheSignedRunbooksOfTierT1(t *testing.T) {
	o, _ := runbookOrchestrator(t, nil)
	routine, err := o.RoutineRunbooks("paperboat")
	if err != nil || len(routine) != 0 {
		t.Fatalf("routine runbooks before a signature = %v, %v; want none", routine, err)
	}
	sign(t, o, "restart-component", "db-backup")
	routine, err = o.RoutineRunbooks("paperboat")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, definition := range routine {
		names = append(names, definition.Name)
	}
	if got := strings.Join(names, " "); got != "db-backup restart-component" {
		t.Errorf("routine runbooks = %s, want the two signed ones", got)
	}
}

func TestADebugSessionForAnIncidentIsItsOwnWorkItemThatTheIncidentNames(t *testing.T) {
	o, _ := incidentOrchestrator(t)
	session, err := o.OpenIncidentDebugSession("WI-0001", alice)
	if err != nil {
		t.Fatal(err)
	}
	if session.ID == "WI-0001" || session.Kind != KindDebugSession || session.Env != "local" ||
		session.Title != "Debug session: why WI-0001 needs a human" {
		t.Errorf("session = %+v", session)
	}
	opened := eventsOf(t, o, "WI-0001")["incident.debug_session_opened"]
	if len(opened) != 1 || opened[0].Data["session"] != session.ID || opened[0].Actor != "alice" {
		t.Errorf("incident.debug_session_opened = %+v, want one that names %s", opened,
			session.ID)
	}
	if state := storedState(t, o, "WI-0001"); state != StateNeedsHuman {
		t.Errorf("the incident is %s, want NeedsHuman", state)
	}
}

func TestAChangeForAnIncidentIsRecordedWithTheNote(t *testing.T) {
	o, _ := incidentOrchestrator(t)
	incident, request, err := o.RequestIncidentChange("WI-0001", carol,
		" run two replicas of the api ")
	if err != nil {
		t.Fatal(err)
	}
	if incident.ID != "WI-0001" || request.Type != "incident.change_requested" ||
		request.WorkItem != "WI-0001" || request.Data["note"] != "run two replicas of the api" ||
		request.Seq == 0 {
		t.Errorf("incident %s, request %+v", incident.ID, request)
	}
	if state := storedState(t, o, "WI-0001"); state != StateNeedsHuman {
		t.Errorf("the incident is %s, want NeedsHuman", state)
	}
	if _, err := o.ResolveIncident("WI-0001", carol, "fixed by the change"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.RequestIncidentChange("WI-0001", carol, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("a change for a Done incident: %v, want a conflict", err)
	}
}

// An incident that ended Failed before a failed incident waited for a person moves to
// NeedsHuman at start: one that the Investigator escalated, and one that failed for another
// reason, which keeps that reason. Work of another kind does not move.
func TestAFailedIncidentNeedsAHumanAfterTheStart(t *testing.T) {
	o, _ := runbookOrchestrator(t, nil)
	for _, item := range []struct{ id, kind string }{{"WI-0001", KindIncident},
		{"WI-0002", KindIncident}, {"WI-0003", KindBlankSlate}} {
		storeItem(t, o, item.id, item.kind, StateDrafting, "local", `[]`)
	}
	for _, id := range []string{"WI-0001", "WI-0003"} {
		o.emit(audit.Event{Type: "incident.escalated", Actor: "investigator", Env: "local",
			WorkItem: id, Summary: "Incident needs a human: not confirmed"})
	}
	reasons := map[string]string{"WI-0001": "a human must decide",
		"WI-0002": "mitigation WI-0009 did not help: the error rate did not return to zero",
		"WI-0003": "the apply failed"}
	for _, id := range []string{"WI-0001", "WI-0002", "WI-0003"} {
		if _, err := o.Transition(id, StateFailed, "investigator", reasons[id]); err != nil {
			t.Fatal(err)
		}
	}
	moved, err := o.MoveFailedIncidents()
	if err != nil || strings.Join(moved, ",") != "WI-0002,WI-0001" {
		t.Fatalf("moved %v, %v; want WI-0002 and WI-0001", moved, err)
	}
	for id, want := range map[string]string{"WI-0001": StateNeedsHuman,
		"WI-0002": StateNeedsHuman, "WI-0003": StateFailed} {
		if state := storedState(t, o, id); state != want {
			t.Errorf("%s is %s, want %s", id, state, want)
		}
	}
	incident, err := o.Get("WI-0002")
	if err != nil {
		t.Fatal(err)
	}
	if check := CheckIncident(incident); !check.Possible {
		t.Errorf("the moved incident offers no action: %+v", check)
	}
	outcome, err := o.Outcome(incident)
	if err != nil || outcome.By != "orchestrator" || outcome.From != StateFailed ||
		!strings.Contains(outcome.Reason, reasons["WI-0002"]) {
		t.Errorf("outcome = %+v, %v; want the move with the reason of the failure", outcome, err)
	}
	if again, err := o.MoveFailedIncidents(); err != nil || len(again) != 0 {
		t.Errorf("a second start moved %v, %v; want nothing", again, err)
	}
}
