package api

import (
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// waitingChange makes a change of the tier that waits for approval and returns its ID.
func waitingChange(t *testing.T, site *mcpSite, tier string) string {
	t.Helper()
	wi, err := site.orch.Create(orchestrator.NewWorkItem{Title: "Change the network",
		Kind: orchestrator.KindChange, Env: "local", Layers: []string{"10-network"},
		Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := site.orch.DB.Exec(`UPDATE work_items SET state = $1, tier = $2 WHERE id = $3`,
		orchestrator.StateAwaitingApproval, tier, wi.ID); err != nil {
		t.Fatal(err)
	}
	return wi.ID
}

// expectNoApproval fails the test unless the work item still waits and has no decision.
func expectNoApproval(t *testing.T, site *mcpSite, id string) {
	t.Helper()
	wi, err := site.orch.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	approvals, err := site.orch.Approvals(id)
	if err != nil || len(approvals) != 0 || wi.State != orchestrator.StateAwaitingApproval {
		t.Errorf("%s is %s with the decisions %+v (%v), want it waiting with none", id,
			wi.State, approvals, err)
	}
}

// expectRefusalOn fails the test unless the newest refusal of a decision is on the work
// item, by the person, through MCP with the client of the test.
func expectRefusalOn(t *testing.T, site *mcpSite, id, person string) {
	t.Helper()
	refused := lastCall(t, site.orch, "approval.refused")
	origin, _ := refused.Data["origin"].(map[string]any)
	if refused.WorkItem != id || refused.Actor != person || origin["platform"] != "mcp" ||
		origin["client"] != "test-client" {
		t.Errorf("%s: the refusal is recorded as %+v", id, refused)
	}
}

func TestAnApprovalThroughMCPIsRefusedAtEveryTierWithThePageWhereAPersonApproves(t *testing.T) {
	site := newMCPSite(t)
	alice := site.asPerson(t, "alice")
	run := workItemOf(t, toolData(t, alice, "run_runbook", map[string]any{
		"pack": "paperboat", "name": "db-backup", "env": "local"}))
	bob := site.asPerson(t, "bob")
	for _, tc := range []struct {
		id, decision, want string
	}{
		{waitingChange(t, site, "T3"), "approve", "has tier T3 and 0 of the 2 approvals"},
		{waitingChange(t, site, "T2"), "approve", "has tier T2 and 0 of the 1 approvals"},
		{run.ID, "approve", "has tier T1"},
		{waitingChange(t, site, "T3"), " Approve", "has tier T3"},
	} {
		text := toolRefusal(t, bob, "decide_work_item", map[string]any{"work_item": tc.id,
			"decision": tc.decision})
		want := "Refused (403 Forbidden): approvals are not given through MCP"
		link := "Approve it in the dashboard: https://clanker.example/work/" + tc.id
		if !strings.HasPrefix(text, want) || !strings.Contains(text, tc.want) ||
			!strings.HasSuffix(text, link) {
			t.Errorf("%s %q: %q", tc.id, tc.decision, text)
		}
		expectNoApproval(t, site, tc.id)
		expectRefusalOn(t, site, tc.id, "bob")
	}
	if text := toolRefusal(t, bob, "decide_work_item", map[string]any{"work_item": "WI-9999",
		"decision": "approve"}); !strings.HasPrefix(text, "Refused (404 Not Found)") {
		t.Errorf("the approval of a work item that does not exist: %q", text)
	}
}

func TestARejectionThroughMCPGoesThroughTheRouteAndNamesTheClient(t *testing.T) {
	site := newMCPSite(t)
	id := waitingChange(t, site, "T3")
	wi := workItemOf(t, toolData(t, site.asPerson(t, "alice"), "decide_work_item",
		map[string]any{"work_item": id, "decision": "reject", "comment": "not this week"}))
	if wi.State != orchestrator.StateRejected {
		t.Fatalf("%s is %s, want Rejected", id, wi.State)
	}
	recorded := lastCall(t, site.orch, "approval.recorded")
	origin, _ := recorded.Data["origin"].(map[string]any)
	if recorded.Actor != "alice" || recorded.Data["decision"] != "reject" ||
		origin["platform"] != "mcp" || origin["client"] != "test-client" ||
		origin["credential_name"] != "assistant" {
		t.Errorf("the decision is recorded as %+v", recorded)
	}
}

func TestADecisionThroughMCPGetsTheRefusalOfTheRoute(t *testing.T) {
	site := newMCPSite(t)
	alice, dave := site.asPerson(t, "alice"), site.asPerson(t, "dave")
	run := workItemOf(t, toolData(t, alice, "run_runbook", map[string]any{
		"pack": "paperboat", "name": "db-backup", "env": "local"}))
	change := waitingChange(t, site, "T2")
	for _, tc := range []struct {
		name      string
		arguments map[string]any
		want      string
	}{
		{"a reject with no comment", map[string]any{"work_item": change,
			"decision": "reject"}, "Refused (400 Bad Request): a comment is required"},
		{"a decision that does not exist", map[string]any{"work_item": change,
			"decision": "maybe"}, "Refused (400 Bad Request): decision \"maybe\""},
		{"changes to a run of a runbook", map[string]any{"work_item": run.ID,
			"decision": "request_changes", "comment": "x"}, "Refused (400 Bad Request)"},
	} {
		if text := toolRefusal(t, alice, "decide_work_item", tc.arguments); !strings.HasPrefix(
			text, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, text, tc.want)
		}
	}
	if text := toolRefusal(t, dave, "decide_work_item", map[string]any{"work_item": change,
		"decision": "reject", "comment": "no"}); !strings.HasPrefix(text,
		"Refused (403 Forbidden): dave has role viewer") {
		t.Errorf("a viewer rejects: %q", text)
	}
	expectNoApproval(t, site, change)
}
