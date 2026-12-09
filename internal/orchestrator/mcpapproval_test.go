package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

// mcpOrigin is the origin of a decision through the MCP server with the client of the test.
var mcpOrigin = map[string]string{"platform": MCPPlatform, "client": "test-client"}

// approveThroughMCP approves a work item as the person, through the MCP server.
func approveThroughMCP(t *testing.T, o *Orchestrator, id, user string) (WorkItem, error) {
	t.Helper()
	return o.Decide(context.Background(), id, Decision{User: user, Decision: "approve",
		Origin: mcpOrigin})
}

// viaOf is the RequestedVia of a request of the person through MCP with the client of the
// test.
func viaOf(person string) RequestedVia {
	return RequestedVia{Platform: MCPPlatform, Client: "test-client", Person: person}
}

// requestThroughMCP asks for a run of a runbook as carol, through the MCP server.
func requestThroughMCP(t *testing.T, o *Orchestrator, name string,
	params map[string]string) WorkItem {
	t.Helper()
	via := viaOf("carol")
	wi, err := o.RequestRunbook(RunbookRequest{Pack: "paperboat", Env: "local", Name: name,
		Params: params, Actor: "carol", Via: &via})
	if err != nil || wi.State != StateAwaitingApproval {
		t.Fatalf("the request of %s = %+v, %v; want a run that waits", name, wi, err)
	}
	return wi
}

// workItemEvent returns the newest event of the type on the work item.
func workItemEvent(t *testing.T, o *Orchestrator, id, eventType string) audit.Event {
	t.Helper()
	events, err := o.Audit.Query(audit.Filter{WorkItem: id, Types: []string{eventType},
		Descending: true, Limit: 1})
	if err != nil || len(events) == 0 {
		t.Fatalf("%s has no event %s: %v", id, eventType, err)
	}
	return events[0]
}

// requestedVia returns the requested_via of the event workitem.created of a work item.
func requestedVia(t *testing.T, o *Orchestrator, id string) any {
	t.Helper()
	return workItemEvent(t, o, id, "workitem.created").Data["requested_via"]
}

// The addition and the removal of a pack, and the inputs of a host pack, record that the
// person asked for them through MCP; the same work in the dashboard records nothing.
func TestTheWorkThatAPersonStartsThroughMCPRecordsIt(t *testing.T) {
	want := map[string]any{"platform": MCPPlatform, "client": "test-client", "person": "alice"}
	ctx := WithRequestedVia(context.Background(), viaOf("alice"))
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	add, err := o.AddPack(ctx, "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	must(t, o.mergePull(add, "merged"))
	must(t, o.packsMerged(ctx, add))
	must(t, o.setState(&add, StateDone, "test", "test"))
	remove, err := o.RemovePack(ctx, "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	hosts, _, _ := hostOrchestrator(t)
	given, err := hosts.GiveInputs(ctx, sandbox.Name, "ledger",
		map[string]string{"license-file": encoded(testLicenceFile)}, "alice")
	if err != nil || given.WorkItem == nil {
		t.Fatalf("GiveInputs() = %+v, %v", given, err)
	}
	for _, c := range []struct {
		o  *Orchestrator
		id string
	}{{o, add.ID}, {o, remove.ID}, {hosts, given.WorkItem.ID}} {
		if got := requestedVia(t, c.o, c.id); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: requested_via = %v, want %v", c.id, got, want)
		}
	}
	other := packsOrchestrator(t, "127-0-0-1.sslip.io")
	dashboard, err := other.AddPack(context.Background(), "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	other.WaitForApplies()
	if got := requestedVia(t, other, dashboard.ID); got != nil {
		t.Errorf("an addition in the dashboard has requested_via %v", got)
	}
}

// An approval through MCP counts as the approval of the person, t3_approvers still sets how
// many people a tier T3 run needs, and the broker names both in the grant.
func TestAnApprovalThroughMCPCountsAndTheBrokerChecksItAgain(t *testing.T) {
	o, runners := approverOrchestrator(t)
	setSettings(t, o, `{"t3_approvers": 2}`)
	wi, err := o.RequestRunbook(RunbookRequest{Pack: "paperboat", Env: "local",
		Name: "drop-database", Actor: "carol"})
	if err != nil || wi.Tier != "T3" {
		t.Fatalf("request = %+v, %v", wi, err)
	}
	if wi, err = approveThroughMCP(t, o, wi.ID, "alice"); err != nil ||
		wi.State != StateAwaitingApproval {
		t.Fatalf("after alice through MCP: %s, %v; want it to wait for a second person",
			wi.State, err)
	}
	recorded := workItemEvent(t, o, wi.ID, "approval.recorded")
	if recorded.Actor != "alice" || recorded.Data["via"] != MCPPlatform ||
		recorded.Data["client"] != "test-client" ||
		!strings.HasSuffix(recorded.Summary, "approve by Alice Ng through MCP with test-client") {
		t.Errorf("the approval is recorded as %+v", recorded)
	}
	if _, err := approveThroughMCP(t, o, wi.ID, "bob"); err != nil {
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

// expectMCPRefusal fails the test unless an approval through MCP is refused with the text and
// recorded as approval.refused with the way, and the work item still waits.
func expectMCPRefusal(t *testing.T, o *Orchestrator, id, user, text string) {
	t.Helper()
	_, err := approveThroughMCP(t, o, id, user)
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), text) {
		t.Errorf("%s through MCP on %s = %v, want a refusal with %q", user, id, err, text)
	}
	refused := workItemEvent(t, o, id, "approval.refused")
	if refused.Actor != user || refused.Data["via"] != MCPPlatform ||
		!strings.Contains(refused.Summary, text) {
		t.Errorf("the refusal is recorded as %+v", refused)
	}
	if state := storedState(t, o, id); state != StateAwaitingApproval {
		t.Errorf("%s is %s after the refusal, want it to wait", id, state)
	}
}

func TestAnApprovalThroughMCPOfATierThatTheSettingsDoNotNameIsRefused(t *testing.T) {
	o, _ := approverOrchestrator(t)
	for settings, want := range map[string]string{
		`{"t3_approvers": 2, "mcp_approve_tiers": []}`: "approvals are not given through MCP, " +
			"so that an AI client cannot approve a change without you",
		`{"t3_approvers": 2, "mcp_approve_tiers": ["T2", "T3"]}`: "approvals of tier T1 are " +
			"not given through MCP: the approval settings (policy/approvals.json) allow only " +
			"T2, T3",
	} {
		setSettings(t, o, settings)
		wi := requestRestart(t, o)
		expectMCPRefusal(t, o, wi.ID, "alice", want)
		// The same approval in the dashboard counts.
		if _, err := approve(t, o, wi.ID, "alice"); err != nil {
			t.Errorf("%s: alice in the dashboard: %v", settings, err)
		}
	}
}

// With one person who approves alone, the person who asked for a run may approve it. Through
// MCP that person may not, when the request came through MCP too, at every tier.
func TestAPersonDoesNotApproveThroughMCPWhatTheyAskedForThroughMCP(t *testing.T) {
	o, _ := approverOrchestrator(t)
	setSettings(t, o, `{"t3_approvers": 1}`)
	for name, params := range map[string]map[string]string{"restart-component": restartWorker,
		"drop-database": nil} {
		wi := requestThroughMCP(t, o, name, params)
		created := workItemEvent(t, o, wi.ID, "workitem.created")
		via, _ := created.Data["requested_via"].(map[string]any)
		if via["platform"] != MCPPlatform || via["person"] != "carol" ||
			via["client"] != "test-client" {
			t.Errorf("%s: requested_via = %v", wi.ID, created.Data["requested_via"])
		}
		expectMCPRefusal(t, o, wi.ID, "carol", "you asked for "+wi.ID+" through MCP")
		// The same person in the dashboard approves it, and another person through MCP
		// approves the next one.
		if wi, err := approve(t, o, wi.ID, "carol"); err != nil || wi.State != StateApproved {
			t.Errorf("carol in the dashboard on %s: %s, %v", wi.ID, wi.State, err)
		}
		next := requestThroughMCP(t, o, name, params)
		if wi, err := approveThroughMCP(t, o, next.ID, "alice"); err != nil ||
			wi.State != StateApproved {
			t.Errorf("alice through MCP on %s: %s, %v", next.ID, wi.State, err)
		}
	}
}

// The rule of the person who asked for a run holds through MCP as in the dashboard.
func TestThePersonWhoAskedInTheDashboardDoesNotApproveThroughMCP(t *testing.T) {
	o, _ := approverOrchestrator(t)
	setSettings(t, o, `{"t3_approvers": 2}`)
	wi := requestRestart(t, o)
	_, err := approveThroughMCP(t, o, wi.ID, "carol")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "carol asked for "+wi.ID) {
		t.Errorf("carol through MCP = %v, want the rule of the person who asked", err)
	}
}

// The author of a change of tier T3 that a push proposed does not approve it through MCP.
func TestTheAuthorRuleHoldsForAnApprovalThroughMCP(t *testing.T) {
	o := proposalOrchestrator(t)
	wi := proposeAndPlan(t, o, "propose/network", map[string]string{networkVars: "cidr = 1\n"})
	_, err := approveThroughMCP(t, o, wi.ID, "carol")
	expectErr(t, err, ErrForbidden, "carol proposed "+wi.ID)
	expectApprovers(t, o, wi)
	if _, err := approveThroughMCP(t, o, wi.ID, "alice"); err != nil {
		t.Errorf("alice through MCP: %v", err)
	}
	expectApprovers(t, o, wi, "alice")
}

// An approval through MCP while the settings file is not valid is refused, with the reason
// of the file.
func TestAnApprovalThroughMCPWithSettingsThatAreNotValidIsRefused(t *testing.T) {
	o, _ := approverOrchestrator(t)
	wi := requestRestart(t, o)
	setSettings(t, o, `{"t3_approvers": 2, "mcp_approve_tiers": ["T4"]}`)
	_, err := approveThroughMCP(t, o, wi.ID, "alice")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), `the tier "T4"`) {
		t.Errorf("alice through MCP = %v, want the error of the settings file", err)
	}
	if _, err := o.MCPApprovalRefusal(wi, "alice"); err == nil ||
		!strings.Contains(err.Error(), "policy/approvals.json") {
		t.Errorf("the rule reads %v, want the error of the settings file", err)
	}
}
