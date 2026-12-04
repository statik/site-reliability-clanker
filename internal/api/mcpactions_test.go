package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/signin"
)

// asPerson connects a client of the site with a new token of scope mcp of the person.
func (s *mcpSite) asPerson(t *testing.T, person string) *mcp.ClientSession {
	t.Helper()
	_, secret := s.tokens.giveScope(person+"@example.com", "assistant", signin.ScopeMCP)
	return s.connectAs(t, secret, mcpVersions[0])
}

// workItemOf returns the work item of the data of an answer.
func workItemOf(t *testing.T, data any) orchestrator.WorkItem {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var wi orchestrator.WorkItem
	if err := json.Unmarshal(raw, &wi); err != nil || wi.ID == "" {
		t.Fatalf("the answer is not a work item: %v %s", err, raw)
	}
	return wi
}

func TestARunOfARunbookWaitsForAPersonWithoutAStandingApproval(t *testing.T) {
	site := newMCPSite(t)
	alice := site.asPerson(t, "alice")
	wi := workItemOf(t, toolData(t, alice, "run_runbook", map[string]any{
		"pack": "paperboat", "name": "db-backup", "env": "local"}))
	if wi.State != orchestrator.StateAwaitingApproval || wi.Kind != "runbook:paperboat/db-backup" {
		t.Fatalf("the run is %s %s, want a run that waits for a decision", wi.Kind, wi.State)
	}
	requested := lastCall(t, site.orch, "runbook.requested")
	if requested.Actor != "alice" || requested.WorkItem != wi.ID {
		t.Errorf("the request of the run: %s %s, want alice %s", requested.Actor,
			requested.WorkItem, wi.ID)
	}
	if e := lastCall(t, site.orch, "mcp.tool_called"); e.Actor != "alice" ||
		!reflect.DeepEqual(e.Data["arguments"], map[string]any{"pack": "paperboat",
			"name": "db-backup", "env": "local"}) {
		t.Errorf("the record of the call: %s %+v", e.Actor, e.Data)
	}
}

func TestARunOfARunbookUnderAStandingApprovalStartsAtOnce(t *testing.T) {
	site := newMCPSite(t)
	if err := site.orch.SignStandingApproval("paperboat", "db-backup", "carol"); err != nil {
		t.Fatal(err)
	}
	wi := workItemOf(t, toolData(t, site.asPerson(t, "bob"), "run_runbook", map[string]any{
		"pack": "paperboat", "name": "db-backup", "env": "local"}))
	if wi.State != orchestrator.StateApproved {
		t.Errorf("the run is %s, want Approved under the standing approval", wi.State)
	}
}

func TestAnActionGetsTheRefusalOfItsRoute(t *testing.T) {
	site := newMCPSite(t)
	dave, alice := site.asPerson(t, "dave"), site.asPerson(t, "alice")
	for _, tc := range []struct {
		session   *mcp.ClientSession
		tool      string
		arguments map[string]any
		want      string
	}{
		{dave, "run_runbook", map[string]any{"pack": "paperboat", "name": "db-backup",
			"env": "local"}, "Refused (403 Forbidden): dave has role viewer"},
		{alice, "run_runbook", map[string]any{"pack": "paperboat", "name": "db-backup",
			"env": "moon"}, "Refused (400 Bad Request)"},
		{alice, "run_runbook", map[string]any{"pack": "paperboat", "name": "db-backup",
			"env": "local", "params": map[string]any{"nothing": "x"}}, "Refused (400"},
		{dave, "add_pack", map[string]any{"env": "local", "name": "nginx"},
			"Refused (403 Forbidden): dave has role viewer"},
		{dave, "remove_pack", map[string]any{"env": "local", "name": "paperboat"},
			"Refused (403 Forbidden): dave has role viewer"},
		{dave, "give_pack_inputs", map[string]any{"env": "local", "name": "paperboat",
			"values": map[string]any{"licence": "KEY-123"}}, "Refused (403 Forbidden)"},
		{alice, "give_pack_inputs", map[string]any{"env": "local", "name": "paperboat",
			"values": map[string]any{"licence": "KEY-123"}}, "Refused (400 Bad Request)"},
		{dave, "propose_change", map[string]any{"work_item": "WI-0001"}, "Refused (403"},
	} {
		text := toolRefusal(t, tc.session, tc.tool, tc.arguments)
		if !strings.HasPrefix(text, tc.want) || strings.Contains(text, "KEY-123") {
			t.Errorf("%s %v: %q, want %q and no value", tc.tool, tc.arguments, text, tc.want)
		}
	}
}

func TestAProposalOfAChangeAsksTheAuthorAndTheIncidentKeepsWaiting(t *testing.T) {
	site := newMCPSite(t)
	incident, err := site.orch.Create(orchestrator.NewWorkItem{Title: "Incident: errors",
		Kind: orchestrator.KindIncident, Env: "local", Trigger: "errors", Actor: "detector"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := site.orch.Transition(incident.ID, orchestrator.StateNeedsHuman,
		"investigator", "no routine runbook mitigates it"); err != nil {
		t.Fatal(err)
	}
	wi := workItemOf(t, toolData(t, site.asPerson(t, "alice"), "propose_change",
		map[string]any{"work_item": incident.ID, "note": "more api replicas"}))
	if wi.ID != incident.ID || wi.State != orchestrator.StateNeedsHuman {
		t.Errorf("the incident is %s %s, want %s in NeedsHuman", wi.ID, wi.State, incident.ID)
	}
	if e := lastCall(t, site.orch, "incident.change_requested"); e.Actor != "alice" ||
		e.Data["note"] != "more api replicas" {
		t.Errorf("the request of the change: %s %+v", e.Actor, e.Data)
	}
}

func TestAQuestionGetsTheAnswerOfTheExplainerAsData(t *testing.T) {
	site := newMCPSite(t)
	answer := toolData(t, site.asPerson(t, "dave"), "ask",
		map[string]any{"question": "What waits for a decision?"}).(map[string]any)
	if answer["role"] != "assistant" || answer["body"] == "" {
		t.Errorf("the answer: %v", answer)
	}
	if text := toolRefusal(t, site.asPerson(t, "dave"), "ask",
		map[string]any{"question": " "}); !strings.Contains(text, "the question is empty") {
		t.Errorf("an empty question: %q", text)
	}
}

func TestEachActionToolCallsItsRouteWithItsBody(t *testing.T) {
	fake := &fakeRoutes{}
	session := connect(t, withFakeRoutes(t, fake), http.Header{"X-Clanker-User": {"alice"}},
		mcpVersions[0])
	for _, tc := range []struct {
		tool      string
		arguments map[string]any
		want      seenCall
	}{
		{"run_runbook", map[string]any{"pack": "paperboat", "name": "restart-component",
			"env": "local", "params": map[string]any{"component": "api"}},
			seenCall{route: "POST /api/v1/runbooks/{pack}/{name}",
				path: map[string]string{"pack": "paperboat", "name": "restart-component"},
				body: `{"env":"local","params":{"component":"api"}}`}},
		{"add_pack", map[string]any{"env": "local", "name": "nginx"},
			seenCall{route: "POST /api/v1/environments/{env}/packs",
				path: map[string]string{"env": "local"}, body: `{"name":"nginx"}`}},
		{"remove_pack", map[string]any{"env": "local", "name": "nginx"},
			seenCall{route: "DELETE /api/v1/environments/{env}/packs/{name}",
				path: map[string]string{"env": "local", "name": "nginx"}, body: ""}},
		{"give_pack_inputs", map[string]any{"env": "local", "name": "connect",
			"values": map[string]any{"licence-key": "KEY-123"}},
			seenCall{route: "POST /api/v1/environments/{env}/packs/{name}/inputs",
				path: map[string]string{"env": "local", "name": "connect"},
				body: `{"values":{"licence-key":"KEY-123"}}`}},
		{"propose_change", map[string]any{"work_item": "WI-0004", "note": "two replicas"},
			seenCall{route: "POST /api/v1/work-items/{id}/propose-change",
				path: map[string]string{"id": "WI-0004"}, body: `{"note":"two replicas"}`}},
		{"ask", map[string]any{"question": "Why T3?", "work_item": "WI-0004"},
			seenCall{route: "POST /api/v1/chat", path: map[string]string{},
				body: `{"question":"Why T3?","work_item":"WI-0004"}`}},
	} {
		callTool(t, session, tc.tool, tc.arguments)
		fake.expect(t, tc.tool, tc.want)
		if seen := fake.last(t); seen.body != tc.want.body {
			t.Errorf("%s sent the body %s, want %s", tc.tool, seen.body, tc.want.body)
		}
	}
}

func TestTheRecordOfTheInputsOfAPackHasTheirKeysAndNoValue(t *testing.T) {
	site := newMCPSite(t)
	toolRefusal(t, site.asPerson(t, "alice"), "give_pack_inputs", map[string]any{
		"env": "local", "name": "paperboat",
		"values": map[string]any{"licence-key": "KEY-123", "admin-email": "x@example.com"}})
	e := lastCall(t, site.orch, "mcp.tool_called")
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{"admin-email", "licence-key"}
	if got := e.Data["arguments"].(map[string]any)["values"]; !reflect.DeepEqual(got, want) ||
		strings.Contains(string(raw), "KEY-123") {
		t.Errorf("the record of the inputs: %s", raw)
	}
}
