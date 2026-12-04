package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/policy"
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
	waitAt(t, site, wi.ID, tier)
	return wi.ID
}

// waitAt puts a work item in AwaitingApproval at the tier.
func waitAt(t *testing.T, site *mcpSite, id, tier string) {
	t.Helper()
	if _, err := site.orch.DB.Exec(`UPDATE work_items SET state = $1, tier = $2 WHERE id = $3`,
		orchestrator.StateAwaitingApproval, tier, id); err != nil {
		t.Fatal(err)
	}
}

// setApprovals commits the approval settings file of the runbooks repository.
func setApprovals(t *testing.T, site *mcpSite, content string) {
	t.Helper()
	if _, err := site.orch.Forge.Commit(forge.CommitRequest{Repo: orchestrator.RunbooksRepo,
		Branch: "main", Author: "test", Message: "Change the approval settings",
		Files: map[string]string{policy.ApprovalsPath: content}}); err != nil {
		t.Fatal(err)
	}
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
		origin["client"] != "test-client" || refused.Data["via"] != "mcp" ||
		refused.Data["client"] != "test-client" {
		t.Errorf("%s: the refusal is recorded as %+v", id, refused)
	}
}

// approveThroughMCP approves a work item through MCP and returns the work item of the answer.
func approveThroughMCP(t *testing.T, site *mcpSite, person, id string) orchestrator.WorkItem {
	t.Helper()
	return workItemOf(t, toolData(t, site.asPerson(t, person), "decide_work_item",
		map[string]any{"work_item": id, "decision": "approve"}))
}

// expectMCPRefusal fails the test unless an approval through MCP of the person is refused
// with the text, ends with the page where the person approves, and changes nothing.
func expectMCPRefusal(t *testing.T, site *mcpSite, person, id, decision, text string) {
	t.Helper()
	got := toolRefusal(t, site.asPerson(t, person), "decide_work_item",
		map[string]any{"work_item": id, "decision": decision})
	link := "Approve it in the dashboard: https://clanker.example/work/" + id
	if !strings.HasPrefix(got, "Refused (403 Forbidden): ") || !strings.Contains(got, text) ||
		!strings.HasSuffix(got, link) {
		t.Errorf("%s %q by %s: %q, want %q", id, decision, person, got, text)
	}
	expectNoApproval(t, site, id)
	expectRefusalOn(t, site, id, person)
}

// A file without mcp_approve_tiers lets a person approve tiers T1, T2 and T3 through MCP.
// Each approval counts as the person, and t3_approvers sets how many a T3 change needs.
func TestTheDefaultLetsAPersonApproveT1ToT3ThroughMCP(t *testing.T) {
	site := newMCPSite(t)
	t.Cleanup(site.orch.WaitForApplies)
	run, err := site.orch.RequestRunbook(orchestrator.RunbookRequest{Env: "local",
		Pack: "paperboat", Name: "db-backup", Actor: "carol"})
	if err != nil || run.State != orchestrator.StateAwaitingApproval || run.Tier != "T1" {
		t.Fatalf("the run = %+v, %v", run, err)
	}
	t2, t3 := waitingChange(t, site, "T2"), waitingChange(t, site, "T3")
	for id, want := range map[string]string{run.ID: orchestrator.StateApproved,
		t2: orchestrator.StateApproved, t3: orchestrator.StateAwaitingApproval} {
		if wi := approveThroughMCP(t, site, "bob", id); wi.State != want {
			t.Errorf("%s after bob through MCP is %s, want %s", id, wi.State, want)
		}
		expectRecordedThroughMCP(t, site, id, "bob", "Bob Okafor")
	}
	if wi := approveThroughMCP(t, site, "alice", t3); wi.State != orchestrator.StateApproved {
		t.Errorf("%s after a second person through MCP is %s, want Approved", t3, wi.State)
	}
}

// expectRecordedThroughMCP fails the test unless the newest approval is of the person on the
// work item, through MCP with the client of the test.
func expectRecordedThroughMCP(t *testing.T, site *mcpSite, id, person, display string) {
	t.Helper()
	recorded := lastCall(t, site.orch, "approval.recorded")
	if recorded.WorkItem != id || recorded.Actor != person || recorded.Data["via"] != "mcp" ||
		recorded.Data["client"] != "test-client" ||
		!strings.HasSuffix(recorded.Summary, "by "+display+" through MCP with test-client") {
		t.Errorf("%s: the approval is recorded as %+v", id, recorded)
	}
}

func TestAnEmptyListRefusesEveryApprovalThroughMCPWithThePageWhereAPersonApproves(t *testing.T) {
	site := newMCPSite(t)
	setApprovals(t, site, `{"t3_approvers": 2, "mcp_approve_tiers": []}`)
	run := workItemOf(t, toolData(t, site.asPerson(t, "alice"), "run_runbook", map[string]any{
		"pack": "paperboat", "name": "db-backup", "env": "local"}))
	none := "approvals are not given through MCP, so that an AI client cannot approve a " +
		"change without you. "
	for _, tc := range []struct {
		id, decision, want string
	}{
		{waitingChange(t, site, "T3"), "approve", none + "WI-0002 has tier T3 and 0 of the 2"},
		{waitingChange(t, site, "T2"), "approve", none + "WI-0003 has tier T2 and 0 of the 1"},
		{run.ID, "approve", none + run.ID + " has tier T1"},
		{waitingChange(t, site, "T3"), " Approve", none + "WI-0004 has tier T3"},
	} {
		expectMCPRefusal(t, site, "bob", tc.id, tc.decision, tc.want)
	}
	if text := toolRefusal(t, site.asPerson(t, "bob"), "decide_work_item",
		map[string]any{"work_item": "WI-9999", "decision": "approve"}); !strings.HasPrefix(text,
		"Refused (404 Not Found)") {
		t.Errorf("the approval of a work item that does not exist: %q", text)
	}
}

func TestATierThatTheSettingsDoNotAllowIsRefusedThroughMCP(t *testing.T) {
	site := newMCPSite(t)
	t.Cleanup(site.orch.WaitForApplies)
	setApprovals(t, site, `{"t3_approvers": 2, "mcp_approve_tiers": ["T2"]}`)
	t3, t2, untiered := waitingChange(t, site, "T3"), waitingChange(t, site, "T2"),
		waitingChange(t, site, "")
	expectMCPRefusal(t, site, "bob", t3, "approve", "approvals of tier T3 are not given "+
		"through MCP: the approval settings (policy/approvals.json) allow only T2. "+t3+
		" has tier T3 and 0 of the 2 approvals that it needs")
	expectMCPRefusal(t, site, "bob", untiered, "approve", "approvals of a work item with no "+
		"tier yet are not given through MCP")
	if wi := approveThroughMCP(t, site, "bob", t2); wi.State != orchestrator.StateApproved {
		t.Errorf("%s after bob through MCP is %s, want Approved", t2, wi.State)
	}
}

// With one person who approves alone, the AI client of that person could start work through
// MCP and approve it there. Such an approval is refused, at every tier that the settings
// allow; another person approves through MCP.
func TestAPersonDoesNotApproveThroughMCPWhatTheyAskedForThroughMCP(t *testing.T) {
	site := newMCPSite(t)
	t.Cleanup(site.orch.WaitForApplies)
	setApprovals(t, site, `{"t3_approvers": 1}`)
	run := workItemOf(t, toolData(t, site.asPerson(t, "alice"), "run_runbook", map[string]any{
		"pack": "paperboat", "name": "db-backup", "env": "local"}))
	expectRequestedVia(t, site, run.ID, "alice")
	change, err := site.orch.Create(orchestrator.NewWorkItem{Title: "Add nginx",
		Kind: orchestrator.KindPackAdd, Env: "local", Actor: "alice",
		RequestedVia: &orchestrator.RequestedVia{Platform: "mcp", Client: "other-client",
			Person: "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	waitAt(t, site, change.ID, "T3")
	// The client of the request does not matter: the person does.
	for _, id := range []string{run.ID, change.ID} {
		expectMCPRefusal(t, site, "alice", id, "approve", "you asked for "+id+" through MCP, "+
			"so its approval is not given through MCP: an AI client must not approve the "+
			"work that it started. ")
	}
	if wi := approveThroughMCP(t, site, "bob", run.ID); wi.State != orchestrator.StateApproved {
		t.Errorf("%s after bob through MCP is %s, want Approved", run.ID, wi.State)
	}
}

// lastCallOn returns the newest audit event of a type on the work item.
func lastCallOn(t *testing.T, site *mcpSite, id, eventType string) audit.Event {
	t.Helper()
	events, err := site.orch.Audit.Query(audit.Filter{WorkItem: id, Types: []string{eventType},
		Descending: true, Limit: 1})
	if err != nil || len(events) == 0 {
		t.Fatalf("%s has no event %s: %v", id, eventType, err)
	}
	return events[0]
}

// expectRequestedVia fails the test unless the work item records that the person asked for
// it through MCP with the client of the test.
func expectRequestedVia(t *testing.T, site *mcpSite, id, person string) {
	t.Helper()
	created := lastCallOn(t, site, id, "workitem.created")
	via, _ := created.Data["requested_via"].(map[string]any)
	if via["platform"] != "mcp" || via["client"] != "test-client" || via["person"] != person {
		t.Errorf("%s: requested_via = %v", id, created.Data["requested_via"])
	}
}

// The rule of the person who asked for a run holds for an approval through MCP: the person
// who asked in the dashboard, with two approvers for T3, may only reject it.
func TestThePersonWhoAskedForARunDoesNotApproveItThroughMCP(t *testing.T) {
	site := newMCPSite(t)
	run, err := site.orch.RequestRunbook(orchestrator.RunbookRequest{Env: "local",
		Pack: "paperboat", Name: "db-backup", Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if text := toolRefusal(t, site.asPerson(t, "alice"), "decide_work_item", map[string]any{
		"work_item": run.ID, "decision": "approve"}); !strings.HasPrefix(text,
		"Refused (403 Forbidden): alice asked for "+run.ID) {
		t.Errorf("alice approves her own run through MCP: %q", text)
	}
	expectNoApproval(t, site, run.ID)
}

// An unknown tier in the settings fails the load: no approval through MCP, and the API of
// the settings says why.
func TestAnUnknownTierInTheSettingsRefusesEachApprovalThroughMCP(t *testing.T) {
	site := newMCPSite(t)
	setApprovals(t, site, `{"t3_approvers": 2, "mcp_approve_tiers": ["T1", "T5"]}`)
	id := waitingChange(t, site, "T2")
	if text := toolRefusal(t, site.asPerson(t, "bob"), "decide_work_item", map[string]any{
		"work_item": id, "decision": "approve"}); !strings.HasPrefix(text, "Failed (500") ||
		!strings.Contains(text, `policy/approvals.json has the tier "T5" in mcp_approve_tiers`) {
		t.Errorf("an approval with the tier T5 in the settings: %q", text)
	}
	expectNoApproval(t, site, id)
	if status, body := getSettings(t, site); status != http.StatusInternalServerError ||
		!strings.Contains(body, `the tier \"T5\"`) {
		t.Errorf("the settings answer %d %s", status, body)
	}
}

// getSettings reads the approval settings through the API as carol.
func getSettings(t *testing.T, site *mcpSite) (int, string) {
	t.Helper()
	_, secret := site.tokens.give("carol@example.com", "script")
	request, err := http.NewRequest(http.MethodGet, site.url+"/api/v1/settings/approvals", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var body json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}

func TestTheAPIShowsTheApprovalSettings(t *testing.T) {
	site := newMCPSite(t)
	for content, want := range map[string]string{
		`{"t3_approvers": 2}`: `{"repository":"runbooks","file":"policy/approvals.json",` +
			`"t3_approvers":2,"one_person_alone":false,"mcp_approve_tiers":["T1","T2","T3"]}`,
		`{"t3_approvers": 1, "mcp_approve_tiers": []}`: `{"repository":"runbooks",` +
			`"file":"policy/approvals.json","t3_approvers":1,"one_person_alone":true,` +
			`"mcp_approve_tiers":[]}`,
		`{"mcp_approve_tiers": ["T3", "T1"], "t3_approvers": 2}`: `{"repository":"runbooks",` +
			`"file":"policy/approvals.json","t3_approvers":2,"one_person_alone":false,` +
			`"mcp_approve_tiers":["T1","T3"]}`,
	} {
		setApprovals(t, site, content)
		if status, body := getSettings(t, site); status != http.StatusOK || body != want {
			t.Errorf("%s: the API answers %d %s, want %s", content, status, body, want)
		}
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
		origin["credential_name"] != "assistant" || recorded.Data["via"] != "mcp" {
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
		{"approve in another spelling", map[string]any{"work_item": change,
			"decision": " Approve"}, "Refused (400 Bad Request): decision \" Approve\""},
		{"changes to a run of a runbook", map[string]any{"work_item": run.ID,
			"decision": "request_changes", "comment": "x"}, "Refused (400 Bad Request)"},
	} {
		if text := toolRefusal(t, alice, "decide_work_item", tc.arguments); !strings.HasPrefix(
			text, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, text, tc.want)
		}
	}
	for _, decision := range []map[string]any{{"decision": "reject", "comment": "no"},
		{"decision": "approve"}} {
		decision["work_item"] = change
		if text := toolRefusal(t, dave, "decide_work_item", decision); !strings.HasPrefix(text,
			"Refused (403 Forbidden): dave has role viewer") {
			t.Errorf("a viewer decides %v: %q", decision["decision"], text)
		}
	}
	expectNoApproval(t, site, change)
}
