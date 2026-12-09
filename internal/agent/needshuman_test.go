package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// incidentAgent has an agent with the platform repository of agentWithDataLayer, an audit
// log, and the incident WI-0001 of the local environment in the state.
func incidentAgent(t *testing.T, state string) *Agent {
	t.Helper()
	a := agentWithDataLayer(t)
	a.Clock, a.LLM = fixedClock{}, Replay{}
	a.Audit = audit.New(a.DB, a.Clock)
	a.Orch.Audit, a.Orch.Clock = a.Audit, a.Clock
	a.Orch.Envs = map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: "local"}}
	a.Models = map[string]string{RoleAuthor: "test-model"}
	if _, err := a.DB.Exec(`INSERT INTO work_items (id, title, kind, env, state, trigger,
		created_at, updated_at) VALUES ('WI-0001', 'Incident: errors', 'incident', 'local', $1,
		'Shop in local fails 8 of 8 requests', 'then', 'then')`, state); err != nil {
		t.Fatal(err)
	}
	return a
}

func incidentEvents(t *testing.T, a *Agent, eventType string) []audit.Event {
	t.Helper()
	events, err := a.Audit.Query(audit.Filter{WorkItem: "WI-0001", Types: []string{eventType}})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestAnEscalatedIncidentNeedsAHumanAndIsNotAFailure(t *testing.T) {
	a := incidentAgent(t, orchestrator.StateDrafting)
	wi, err := a.Orch.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	d := diagnosis{Diagnosis: "The alert is not confirmed", Evidence: "freshly redeployed",
		ProposedRunbook: "none"}
	if err := a.escalate(wi, detect.Finding{Env: "local", Title: "errors"}, d,
		"test-model"); err != nil {
		t.Fatalf("escalate = %v, want no error: an escalation is not a failure of the agent", err)
	}
	escalated, err := a.Orch.Get("WI-0001")
	if err != nil || escalated.State != orchestrator.StateNeedsHuman {
		t.Fatalf("state = %s, %v; want NeedsHuman", escalated.State, err)
	}
	if escalated.Explanation.Sentence != d.Diagnosis {
		t.Errorf("explanation = %+v, want the diagnosis", escalated.Explanation)
	}
	if len(incidentEvents(t, a, "incident.escalated")) != 1 {
		t.Error("no incident.escalated event")
	}
	outcome, err := a.Orch.Outcome(escalated)
	if err != nil || outcome.By != RoleInvestigator ||
		!strings.Contains(outcome.Reason, "a person decides the next step") {
		t.Errorf("outcome = %+v, %v", outcome, err)
	}
}

// authorModel opens a pull request that sets one variable, and keeps the input it got.
type authorModel struct{ input string }

func (*authorModel) Mode() string { return "test" }

func (m *authorModel) Complete(_ context.Context, req Request) (Response, error) {
	m.input = req.Messages[1].Content
	call := func(name, arguments string) ToolCall {
		var c ToolCall
		c.ID, c.Type, c.Function.Name, c.Function.Arguments = name, "function", name, arguments
		return c
	}
	message := ChatMessage{Role: "assistant"}
	switch req.Step {
	case 0:
		message.ToolCalls = []ToolCall{call("set_tfvar",
			`{"layer":"30-data","name":"postgres_storage_gb","value":"5"}`)}
	case 1:
		message.ToolCalls = []ToolCall{call("open_pull_request",
			`{"title":"Grow the database volume","body":"Why, now, rollback"}`)}
	default:
		message.Content = "done"
	}
	return Response{Model: "test-model", Message: message}, nil
}

func TestTheAuthorProposesAChangeForAnIncidentAsANewWorkItem(t *testing.T) {
	a := incidentAgent(t, orchestrator.StateNeedsHuman)
	model := &authorModel{}
	a.LLM = model
	a.Orch.Runners = failingRunners{}
	incident, request, err := a.Orch.RequestIncidentChange("WI-0001", orchestrator.User{
		Name: "carol", Display: "Carol Reyes", Role: "admin"}, "grow the database volume")
	if err != nil {
		t.Fatal(err)
	}
	// The change then goes through the pipeline like every change. How far it gets with a
	// runner that fails does not matter here.
	_ = a.ProposeChange(context.Background(), incident, request)
	for _, part := range []string{`"incident":"WI-0001"`, `"request":"grow the database volume"`,
		`"kind":"change"`, "Shop in local fails 8 of 8 requests"} {
		if !strings.Contains(model.input, part) {
			t.Errorf("the Author did not get %s: %s", part, model.input)
		}
	}
	proposed := incidentEvents(t, a, "incident.change_proposed")
	if len(proposed) != 1 {
		t.Fatalf("incident.change_proposed = %+v, want one", proposed)
	}
	change, err := a.Orch.Get(proposed[0].Data["change"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if change.ID == "WI-0001" || change.Kind != "change" || change.PRID == 0 ||
		change.Title != "Grow the database volume" {
		t.Errorf("the change is %+v, want a new work item of kind change with a pull request",
			change)
	}
	if state := mustState(t, a, "WI-0001"); state != orchestrator.StateNeedsHuman {
		t.Errorf("the incident is %s, want NeedsHuman", state)
	}
}

// A change that a person asked for through the MCP server records it, so that the person
// does not approve it through MCP.
func TestAChangeAskedForThroughMCPRecordsIt(t *testing.T) {
	a := incidentAgent(t, orchestrator.StateNeedsHuman)
	a.LLM = &authorModel{}
	a.Orch.Runners = failingRunners{}
	incident, request, err := a.Orch.RequestIncidentChange("WI-0001", orchestrator.User{
		Name: "carol", Display: "Carol Reyes", Role: "admin"}, "grow the database volume")
	if err != nil {
		t.Fatal(err)
	}
	ctx := orchestrator.WithRequestedVia(context.Background(), orchestrator.RequestedVia{
		Platform: orchestrator.MCPPlatform, Client: "test-client", Person: "carol"})
	_ = a.ProposeChange(ctx, incident, request)
	proposed := incidentEvents(t, a, "incident.change_proposed")
	if len(proposed) != 1 {
		t.Fatalf("incident.change_proposed = %+v, want one", proposed)
	}
	change := proposed[0].Data["change"].(string)
	created, err := a.Audit.Query(audit.Filter{WorkItem: change,
		Types: []string{"workitem.created"}})
	if err != nil || len(created) != 1 {
		t.Fatalf("workitem.created of %s = %+v, %v", change, created, err)
	}
	via, _ := created[0].Data["requested_via"].(map[string]any)
	if via["platform"] != "mcp" || via["person"] != "carol" || via["client"] != "test-client" {
		t.Errorf("requested_via of %s = %v", change, created[0].Data["requested_via"])
	}
}

func TestAnIncidentRecordsWhyTheAuthorProposedNoChange(t *testing.T) {
	a := incidentAgent(t, orchestrator.StateNeedsHuman)
	incident, request, err := a.Orch.RequestIncidentChange("WI-0001", orchestrator.User{
		Name: "carol", Display: "Carol Reyes", Role: "admin"}, "")
	if err != nil {
		t.Fatal(err)
	}
	err = a.ProposeChange(context.Background(), incident, request)
	if err == nil || !strings.Contains(err.Error(), "no Author recording") {
		t.Fatalf("error = %v, want the reason of replay mode", err)
	}
	failed := incidentEvents(t, a, "agent.failed")
	if len(failed) != 1 || !strings.Contains(failed[0].Summary, "no Author recording") {
		t.Errorf("agent.failed on the incident = %+v, want one with the reason", failed)
	}
	if state := mustState(t, a, "WI-0001"); state != orchestrator.StateNeedsHuman {
		t.Errorf("the incident is %s, want NeedsHuman", state)
	}
	if n, err := a.Orch.List(); err != nil || len(n) != 1 {
		t.Errorf("work items %d, %v; want only the incident", len(n), err)
	}
}

// failingRunners fails each job.
type failingRunners struct{}

func (failingRunners) Run(context.Context, jobspec.Job) (jobspec.Result, error) {
	return jobspec.Result{}, errors.New("no runner in this test")
}

func mustState(t *testing.T, a *Agent, id string) string {
	t.Helper()
	wi, err := a.Orch.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return wi.State
}

// openIssuer gives an empty credential, as the local target does.
type openIssuer struct{}

func (openIssuer) Issue(context.Context, broker.Grant, time.Duration) (broker.Credential,
	error) {
	return broker.Credential{}, nil
}

func (openIssuer) Withdraw(context.Context, broker.Grant) error { return nil }

// mitigatingAgent has an incident agent whose runbooks repository has the runbooks of the
// example pack, a signed standing approval for restart-component, the targets of the local
// environment, and a runner that fails each job.
func mitigatingAgent(t *testing.T) *Agent {
	t.Helper()
	a := incidentAgent(t, orchestrator.StateDrafting)
	if err := a.Forge.Seed(orchestrator.RunbooksRepo, packtest.Runbooks(t),
		"Seed runbooks"); err != nil {
		t.Fatal(err)
	}
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if a.Orch.Broker, err = broker.New(a.DB, a.Clock, key, openIssuer{}, nil); err != nil {
		t.Fatal(err)
	}
	a.App, a.Orch.App, a.Orch.Runners = packtest.Example(t), packtest.Example(t), failingRunners{}
	if _, err := a.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('carol', 'Carol Reyes', 'admin', 'carol@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := a.Orch.SignStandingApproval("paperboat", "restart-component", "carol"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(a.DB, "local", pack.TargetsLayer,
		map[string]any{pack.TargetsOutput: map[string]any{"application": "shop",
			"data": "shop-data"}}, "2026-11-21T02:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	return a
}

// A routine mitigation that fails goes to a person, and the incident says what was tried
// and why it did not help.
func TestAnIncidentWhoseMitigationFailedNeedsAHuman(t *testing.T) {
	a := mitigatingAgent(t)
	wi, err := a.Orch.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	d := diagnosis{Diagnosis: "The api is stuck", Evidence: "no ready pod",
		ProposedRunbook: "restart-component", Component: "api"}
	err = a.mitigate(context.Background(), wi, detect.Finding{Env: "local", Title: "errors"},
		incidentEnd{diagnosis: d, model: "test-model"})
	if err != nil {
		t.Fatalf("mitigate = %v, want no error: the incident records the failure", err)
	}
	incident, err := a.Orch.Get("WI-0001")
	if err != nil || incident.State != orchestrator.StateNeedsHuman {
		t.Fatalf("state = %s, %v; want NeedsHuman", incident.State, err)
	}
	escalated := incidentEvents(t, a, "incident.escalated")
	tried := "the mitigation runbook restart-component on api (WI-0002)"
	if len(escalated) != 1 || escalated[0].Data["tried"] != tried {
		t.Fatalf("incident.escalated = %+v, want what was tried", escalated)
	}
	if why, _ := escalated[0].Data["reason"].(string); !strings.Contains(why,
		"WI-0002 ended Failed") || !strings.Contains(why, "no runner in this test") {
		t.Errorf("the reason is %q, want why the mitigation did not help", why)
	}
	outcome, err := a.Orch.Outcome(incident)
	if err != nil || outcome.By != RoleInvestigator ||
		!strings.HasPrefix(outcome.Reason, "tried "+tried+"; it did not help: ") {
		t.Errorf("outcome = %+v, %v", outcome, err)
	}
	if incident.Explanation.Sentence != d.Diagnosis {
		t.Errorf("explanation = %+v, want the diagnosis", incident.Explanation)
	}
	// The run names its incident, so a run again of it is recorded there too.
	if started := incidentEvents(t, a, "incident.runbook_started"); len(started) != 1 ||
		started[0].Data["run"] != "WI-0002" {
		t.Errorf("incident.runbook_started = %+v, want the mitigation WI-0002", started)
	}
}

// A step before the diagnosis that fails goes to a person too, with a sentence that says
// what was tried, for the lists that show it.
func TestAnIncidentWhoseDebugSessionFailedNeedsAHuman(t *testing.T) {
	a := incidentAgent(t, orchestrator.StateDrafting)
	wi, err := a.Orch.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.handOver(wi, detect.Finding{Env: "local", Title: "errors"},
		attempt{tried: "a read-only debug session",
			cause: errors.New("the runner task did not start in time")}); err != nil {
		t.Fatal(err)
	}
	incident, err := a.Orch.Get("WI-0001")
	if err != nil || incident.State != orchestrator.StateNeedsHuman {
		t.Fatalf("state = %s, %v; want NeedsHuman", incident.State, err)
	}
	want := "The Investigator tried a read-only debug session, and it did not help."
	if incident.Explanation.Sentence != want || incident.Explanation.Source != "template" {
		t.Errorf("explanation = %+v, want %q", incident.Explanation, want)
	}
}

// geminiModel answers as Replay does, in the mode of Gemini on Vertex AI.
type geminiModel struct{ Replay }

func (geminiModel) Mode() string { return ModeVertex }

// Gemini on Vertex AI has no approval power (#388): the routine runbook that its diagnosis
// proposes does not run under the standing approval. The incident waits for a person with
// the proposal, and the person can start it.
func TestAGeminiDiagnosisStartsNoMitigationWithoutAPerson(t *testing.T) {
	a := mitigatingAgent(t)
	a.LLM = geminiModel{}
	wi, err := a.Orch.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	d := diagnosis{Diagnosis: "The api is stuck", Evidence: "no ready pod",
		ProposedRunbook: "restart-component", Component: "api"}
	err = a.mitigate(context.Background(), wi, detect.Finding{Env: "local", Title: "errors"},
		incidentEnd{diagnosis: d, model: "gemini-3.1-pro-preview"})
	if err != nil {
		t.Fatalf("mitigate = %v, want no error: the incident waits for a person", err)
	}
	incident, err := a.Orch.Get("WI-0001")
	if err != nil || incident.State != orchestrator.StateNeedsHuman {
		t.Fatalf("state = %s, %v; want NeedsHuman", incident.State, err)
	}
	if started := incidentEvents(t, a, "incident.runbook_started"); len(started) != 0 {
		t.Errorf("the mitigation started without a person: %+v", started)
	}
	if run, err := a.Orch.Get("WI-0002"); err == nil {
		t.Errorf("the mitigation has the work item %s in %s", run.ID, run.State)
	}
	escalated := incidentEvents(t, a, "incident.escalated")
	if len(escalated) != 1 || escalated[0].Data["proposed_runbook"] != "restart-component" ||
		escalated[0].Data["component"] != "api" || escalated[0].Data["mode"] != ModeVertex {
		t.Fatalf("incident.escalated = %+v, want the proposal", escalated)
	}
	outcome, err := a.Orch.Outcome(incident)
	if err != nil || outcome.By != RoleInvestigator || !strings.Contains(outcome.Reason,
		"proposes the routine runbook restart-component on api; a model of the mode "+
			"vertex starts no action without a person") {
		t.Errorf("outcome = %+v, %v", outcome, err)
	}
	if !strings.Contains(incident.Explanation.Rollback, "start the runbook on this incident") ||
		incident.Explanation.Source != "gemini-3.1-pro-preview" {
		t.Errorf("explanation = %+v", incident.Explanation)
	}
	carol := orchestrator.User{Name: "carol", Display: "Carol Reyes", Role: "admin"}
	if _, err := a.Orch.CheckIncidentRunbook("WI-0001", carol, "restart-component",
		mitigationParams(d)); err != nil {
		t.Errorf("the person cannot start the proposal: %v", err)
	}
}

// Each other mode keeps the mitigation of use case 17 under the standing approval.
func TestOnlyGeminiOnVertexAIMayNotActAlone(t *testing.T) {
	for _, mode := range []string{"replay", "openrouter", "local", ModeBedrock, "test"} {
		if !actsAlone(mode) {
			t.Errorf("the mode %s may not act alone", mode)
		}
	}
	if actsAlone(ModeVertex) {
		t.Error("Gemini on Vertex AI may act alone")
	}
}
