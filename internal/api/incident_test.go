package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/runbook"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// failingRunner fails each job at once.
type failingRunner struct{}

func (failingRunner) Run(context.Context, jobspec.Job) (jobspec.Result, error) {
	return jobspec.Result{}, errors.New("the runner is not there in this test")
}

// withIncident returns the handler of a demo server with the runbooks of this repository,
// the targets of the local environment, an agent in replay mode and the incident WI-0001,
// which needs a human. carol is an admin, alice an approver and vera a viewer.
func withIncident(t *testing.T) (http.Handler, *orchestrator.Orchestrator) {
	t.Helper()
	db := storetest.Open(t)
	if _, err := db.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('carol', 'Carol Reyes', 'admin', 'carol@example.com'),
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('vera', 'Vera Lind', 'viewer', 'vera@example.com')`); err != nil {
		t.Fatal(err)
	}
	clock := fixedClock{runbooksNow}
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := broker.New(db, clock, key, emptyIssuer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(db, "local", pack.TargetsLayer,
		map[string]any{pack.TargetsOutput: map[string]any{"application": "shop",
			"data": "shop-data"}}, store.FormatTime(runbooksNow)); err != nil {
		t.Fatal(err)
	}
	f := forge.New(db)
	if err := f.Seed(orchestrator.RunbooksRepo, packtest.Runbooks(t), "Seed runbooks"); err != nil {
		t.Fatal(err)
	}
	log := audit.New(db, clock)
	orch := &orchestrator.Orchestrator{DB: db, Audit: log, Forge: f, Broker: b, Clock: clock,
		App: packtest.Example(t), Runners: failingRunner{},
		Envs: map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: "local"}}}
	a := &agent.Agent{DB: db, Audit: log, Orch: orch, Forge: f, Clock: clock,
		LLM: agent.Replay{}, App: orch.App}
	server := &Server{Forge: f, Orch: orch, Audit: log, Broker: b, Agent: a}
	t.Cleanup(server.WaitForBackground)
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	incident, err := orch.Create(orchestrator.NewWorkItem{Title: "Incident: errors",
		Kind: orchestrator.KindIncident, Env: "local", Trigger: "errors", Actor: "detector"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orch.Transition(incident.ID, orchestrator.StateNeedsHuman, "investigator",
		"no routine runbook mitigates it"); err != nil {
		t.Fatal(err)
	}
	return handler, orch
}

// incidentDetail returns the work item and the offer of the incident from its page.
func incidentDetail(t *testing.T, handler http.Handler) (detail struct {
	WorkItem orchestrator.WorkItem `json:"work_item"`
	Incident *struct {
		orchestrator.ActionCheck
		Roles    []string             `json:"roles"`
		Runbooks []runbook.Definition `json:"runbooks"`
	} `json:"incident"`
}) {
	t.Helper()
	answer := ask(handler, "GET", "/api/v1/work-items/WI-0001")
	if err := json.Unmarshal(answer.Body.Bytes(), &detail); err != nil || answer.Code != 200 {
		t.Fatalf("status %d, %v: %s", answer.Code, err, answer.Body)
	}
	return detail
}

func actOn(handler http.Handler, user, action, body string) (int, string) {
	answer := send(handler, "POST", "/api/v1/work-items/WI-0001/"+action, user, body)
	return answer.Code, answer.Body.String()
}

func TestThePageOfAnIncidentThatNeedsAHumanOffersTheRoutineRunbooks(t *testing.T) {
	handler, orch := withIncident(t)
	detail := incidentDetail(t, handler)
	if detail.Incident == nil || !detail.Incident.Possible ||
		strings.Join(detail.Incident.Roles, ",") != "approver,admin" ||
		len(detail.Incident.Runbooks) != 0 {
		t.Fatalf("offer before a signature = %+v", detail.Incident)
	}
	if err := orch.SignStandingApproval("paperboat", "restart-component", "carol"); err != nil {
		t.Fatal(err)
	}
	detail = incidentDetail(t, handler)
	if runbooks := detail.Incident.Runbooks; len(runbooks) != 1 ||
		runbooks[0].Name != "restart-component" || len(runbooks[0].Inputs["component"].Values) == 0 {
		t.Errorf("runbooks = %+v, want restart-component with the values of its input", runbooks)
	}
	if blank := detailOfOther(t, handler, orch); blank {
		t.Error("a work item of another kind has the offer of an incident")
	}
}

// detailOfOther reports whether the page of a work item that is not an incident has the
// field incident.
func detailOfOther(t *testing.T, handler http.Handler, orch *orchestrator.Orchestrator) bool {
	t.Helper()
	other, err := orch.Create(orchestrator.NewWorkItem{Title: "Debug", Kind: "debug-session",
		Env: "local", Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	answer := ask(handler, "GET", "/api/v1/work-items/"+other.ID)
	var detail map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	_, found := detail["incident"]
	return found
}

func TestTheActionsOfAnIncidentKeepItWaitingUntilAPersonResolvesIt(t *testing.T) {
	handler, orch := withIncident(t)
	if err := orch.SignStandingApproval("paperboat", "restart-component", "carol"); err != nil {
		t.Fatal(err)
	}
	for action, body := range map[string]string{"resolve": `{"note":"transient"}`,
		"runbook":       `{"runbook":"restart-component","params":{"component":"api"}}`,
		"debug-session": `{}`, "propose-change": `{"note":""}`} {
		if code, answer := actOn(handler, "vera", action, body); code != http.StatusForbidden {
			t.Errorf("%s by a viewer: %d %s, want 403", action, code, answer)
		}
	}
	if code, body := actOn(handler, "alice", "runbook",
		`{"runbook":"restart-component","params":{"component":"api"}}`); code != http.StatusOK {
		t.Fatalf("runbook: %d %s", code, body)
	}
	started := waitForEvent(t, orch, "incident.runbook_started", func(audit.Event) bool {
		return true
	})
	run, _ := started.Data["run"].(string)
	waitForEvent(t, orch, "workitem.state_changed", func(e audit.Event) bool {
		return e.WorkItem == run && e.Data["to"] == orchestrator.StateFailed
	})
	code, body := actOn(handler, "alice", "debug-session", `{}`)
	var session orchestrator.WorkItem
	if err := json.Unmarshal([]byte(body), &session); err != nil || code != http.StatusOK ||
		session.Kind != "debug-session" {
		t.Fatalf("debug session: %d %s, want the work item of the session", code, body)
	}
	// The session fails on the runner of the test; task.failed is the last event it writes.
	waitForEvent(t, orch, "task.failed", func(e audit.Event) bool {
		return strings.Contains(e.Summary, "debug session "+session.ID)
	})
	if code, body := actOn(handler, "carol", "propose-change", `{"note":"two replicas"}`); code !=
		http.StatusOK {
		t.Fatalf("propose a change: %d %s", code, body)
	}
	failed := waitForEvent(t, orch, "agent.failed", func(e audit.Event) bool {
		return e.WorkItem == "WI-0001"
	})
	if !strings.Contains(failed.Summary, "no Author recording") {
		t.Errorf("agent.failed = %q, want the reason", failed.Summary)
	}
	if state := incidentDetail(t, handler).WorkItem.State; state !=
		orchestrator.StateNeedsHuman {
		t.Fatalf("after the actions the incident is %s, want NeedsHuman", state)
	}
	if code, body := actOn(handler, "alice", "resolve", `{"note":" "}`); code !=
		http.StatusBadRequest || !strings.Contains(body, "a note is required") {
		t.Errorf("resolve without a note: %d %s, want 400", code, body)
	}
	if code, body := actOn(handler, "alice", "resolve",
		`{"note":"transient during a deployment"}`); code != http.StatusOK {
		t.Fatalf("resolve: %d %s", code, body)
	}
	detail := incidentDetail(t, handler)
	if detail.WorkItem.State != orchestrator.StateDone || detail.Incident.Possible ||
		len(detail.Incident.Runbooks) != 0 {
		t.Errorf("after resolve: %s, offer %+v; want Done with no action", detail.WorkItem.State,
			detail.Incident)
	}
	if code, body := actOn(handler, "alice", "debug-session", `{}`); code != http.StatusConflict {
		t.Errorf("a debug session for a resolved incident: %d %s, want 409", code, body)
	}
}

func TestAnIncidentThatNeedsAHumanCountsAsADecisionThatWaits(t *testing.T) {
	_, orch := withIncident(t)
	s := &Server{Orch: orch, Audit: orch.Audit}
	items, err := orch.List()
	if err != nil {
		t.Fatal(err)
	}
	catchUp, err := s.catchUp(orchestrator.User{Name: "carol",
		LastSeen: "2026-11-20T00:00:00.000Z"}, items)
	if err != nil {
		t.Fatal(err)
	}
	if catchUp["waiting"] != 1 ||
		!strings.Contains(catchUp["narrative"].(string), "1 decision waits") {
		t.Errorf("catch-up = %+v, want one decision that waits", catchUp)
	}
}
