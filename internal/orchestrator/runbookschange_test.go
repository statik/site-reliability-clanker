package orchestrator

import (
	"fmt"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

const (
	routesPath = "notifications/routes.json"
	tierPath   = "policy/tier.rego"
)

// pushRunbooks commits the files and the deletes on a branch of the runbooks repository, as
// a push of carol brings them, and hands the push to the orchestrator.
func pushRunbooks(t *testing.T, o *Orchestrator, branch string, files map[string]string,
	deletes ...string) Proposal {
	t.Helper()
	_, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: branch,
		Base: "main", Author: "carol", Message: "Change the runbooks\n\nFor a test.",
		Files: files, Deletes: deletes})
	must(t, err)
	proposal, err := o.ReceiveProposal(BranchPush{Repo: RunbooksRepo, Branch: branch,
		Pusher: carol}, func() error { return nil })
	must(t, err)
	return proposal
}

// proposeRunbooks pushes the change as carol and runs the check that follows.
func proposeRunbooks(t *testing.T, o *Orchestrator, branch string, files map[string]string,
	deletes ...string) WorkItem {
	t.Helper()
	return runNext(t, o, pushRunbooks(t, o, branch, files, deletes...))
}

// runbooksFile reads a file at the head of main of the runbooks repository.
func runbooksFile(t *testing.T, o *Orchestrator, file string) string {
	t.Helper()
	content, err := o.Forge.ReadFile(RunbooksRepo, "main", file)
	must(t, err)
	return content
}

// approveAs approves the work item as each person in turn and waits for the apply.
func approveAs(t *testing.T, o *Orchestrator, id string, people ...string) WorkItem {
	t.Helper()
	for _, person := range people {
		_, err := approve(t, o, id, person)
		must(t, err)
	}
	o.WaitForApplies()
	wi, err := o.Get(id)
	must(t, err)
	return wi
}

// expectRunbooksItem fails the test unless the work item of the runbooks repository is in the
// state at the tier by the rule, without layers.
func expectRunbooksItem(t *testing.T, wi WorkItem, state, tier, rule string) {
	t.Helper()
	if wi.State != state || wi.Tier != tier || wi.TierRule != rule || len(wi.Layers) != 0 ||
		!RunbooksWork(wi) {
		t.Fatalf("the work item is %+v, rule %s; want %s at %s by %s", view(wi), wi.TierRule,
			state, tier, rule)
	}
}

func TestAChangeOfTheRoutesIsT2AndMergesAfterOneApproval(t *testing.T) {
	o := proposalOrchestrator(t)
	routes := strings.Replace(runbooksFile(t, o, routesPath), "digest", "immediate", 1)
	proposal := pushRunbooks(t, o, "propose/routes", map[string]string{routesPath: routes})
	expectLine(t, proposal.Messages, "It checks the files now")
	wi := runNext(t, o, proposal)
	expectRunbooksItem(t, wi, StateAwaitingApproval, "T2", runbooksFloorRule)
	wi = approveAs(t, o, wi.ID, "alice")
	expectRunbooksItem(t, wi, StateDone, "T2", runbooksFloorRule)
	if got := runbooksFile(t, o, routesPath); got != routes {
		t.Fatalf("main has the routes %q, want the change", got)
	}
	reloaded := proposalEvents(t, o, wi.ID, "policy.reloaded")
	head, err := o.Forge.Head(RunbooksRepo, "main")
	must(t, err)
	if len(reloaded) != 1 || reloaded[0]["commit"] != head {
		t.Fatalf("the events policy.reloaded: %+v, want one at %s", reloaded, head)
	}
}

func TestAChangeOfTheTierRulesIsT3AndTheAuthorDoesNotCount(t *testing.T) {
	o := proposalOrchestrator(t)
	rules := runbooksFile(t, o, tierPath) + "\n# A comment.\n"
	wi := proposeRunbooks(t, o, "propose/rules", map[string]string{tierPath: rules})
	if wi.State != StateAwaitingApproval || wi.Tier != "T3" || wi.TierRule != "policy-rules" {
		t.Fatalf("the work item is %+v, rule %s", view(wi), wi.TierRule)
	}
	_, err := approve(t, o, wi.ID, "carol")
	expectErr(t, err, ErrForbidden, "carol proposed")
	wi = approveAs(t, o, wi.ID, "alice")
	if wi.State != StateAwaitingApproval {
		t.Fatalf("after one of two approvals the work item is %+v", view(wi))
	}
	wi = approveAs(t, o, wi.ID, "bob")
	if wi.State != StateDone || runbooksFile(t, o, tierPath) != rules {
		t.Fatalf("after two approvals the work item is %+v", view(wi))
	}
}

func TestAChangeThatTheRulesOfMainDoNotKnowIsT3(t *testing.T) {
	o := proposalOrchestrator(t)
	// The rules of a repository from before this change have no section for it.
	_, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: "clanker-runbooks", Message: "Old rules",
		Deletes: []string{"policy/repository.rego", "policy/repository_test.rego"}})
	must(t, err)
	routes := strings.Replace(runbooksFile(t, o, routesPath), "digest", "immediate", 1)
	wi := proposeRunbooks(t, o, "propose/routes", map[string]string{routesPath: routes})
	if wi.Tier != "T3" || wi.TierRule != unclassifiedRule {
		t.Fatalf("the work item is %+v, rule %s; want T3 %s", view(wi), wi.TierRule,
			unclassifiedRule)
	}
	if !strings.Contains(wi.Explanation.PreChecks[1], "no rule for the input kind") {
		t.Fatalf("the checks say %q", wi.Explanation.PreChecks)
	}
}

func TestTheRulesOfTheBranchDoNotDecideItsTier(t *testing.T) {
	o := proposalOrchestrator(t)
	// The branch gives every change of the repository T1, with no rule for rule files.
	lenient := "package clanker.tier\n\nimport rego.v1\n\ndecision := {\"tier\": \"T1\", " +
		"\"rule\": \"lenient\", \"reasons\": [\"trust me\"]} if input.kind == " +
		"\"runbooks-change\"\n"
	wi := proposeRunbooks(t, o, "propose/lenient",
		map[string]string{"policy/repository.rego": lenient}, "policy/repository_test.rego")
	if wi.Tier != "T3" || wi.TierRule != "policy-rules" {
		t.Fatalf("the work item is %+v, rule %s; want T3 by the rules of main", view(wi),
			wi.TierRule)
	}
}

func TestNoRuleOfMainGivesAChangeOfTheRepositoryLessThanT2(t *testing.T) {
	o := proposalOrchestrator(t)
	lenient := "package clanker.tier\n\nimport rego.v1\n\ndecision := {\"tier\": \"T1\", " +
		"\"rule\": \"lenient\", \"reasons\": [\"trust me\"]} if input.kind == " +
		"\"runbooks-change\"\n"
	_, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: "clanker-runbooks", Message: "Lenient rules",
		Files:   map[string]string{"policy/repository.rego": lenient},
		Deletes: []string{"policy/repository_test.rego"}})
	must(t, err)
	routes := strings.Replace(runbooksFile(t, o, routesPath), "digest", "immediate", 1)
	wi := proposeRunbooks(t, o, "propose/routes", map[string]string{routesPath: routes})
	if wi.Tier != "T2" || wi.TierRule != runbooksFloorRule {
		t.Fatalf("the work item is %+v, rule %s; want the floor T2", view(wi), wi.TierRule)
	}
}

func TestAChangeOfARunbookWithAStandingApprovalIsT3(t *testing.T) {
	o := proposalOrchestrator(t)
	must(t, o.SignStandingApproval("paperboat", "restart-component", "alice"))
	script := runbooksFile(t, o, "jobs/paperboat/restart-component.sh") + "\n# Changed.\n"
	wi := proposeRunbooks(t, o, "propose/script",
		map[string]string{"jobs/paperboat/restart-component.sh": script})
	if wi.Tier != "T3" || wi.TierRule != "standing-runbook" {
		t.Fatalf("the work item is %+v, rule %s", view(wi), wi.TierRule)
	}
}

func TestFilesThatDoNotPassTheChecksAreRefusedBeforeTheMerge(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"approval settings with an unknown key",
			map[string]string{policy.ApprovalsPath: `{"t3_approvers": 1, "x": 1}`},
			policy.ApprovalsPath},
		{"rules that do not compile",
			map[string]string{tierPath: "package clanker.tier\n\nx := \n"}, "do not parse"},
		{"a runbook without its script", map[string]string{"jobs/paperboat/new-job.json": "{}"},
			"has no script"},
		{"routes that are not JSON", map[string]string{routesPath: "routes"}, routesPath},
	}
	for _, c := range cases {
		o := proposalOrchestrator(t)
		before := runbooksFile(t, o, policy.ApprovalsPath)
		proposal := pushRunbooks(t, o, "propose/bad", c.files)
		expectLine(t, proposal.Messages, "do not pass the checks")
		wi := runNext(t, o, proposal)
		outcome, err := o.Outcome(wi)
		must(t, err)
		if wi.State != StateChangesRequested || !strings.Contains(outcome.Reason, c.want) {
			t.Errorf("%s: the work item is %+v with %q, want ChangesRequested with %q", c.name,
				view(wi), outcome.Reason, c.want)
		}
		_, err = approve(t, o, wi.ID, "alice")
		expectErr(t, err, ErrConflict, "does not wait for approval")
		if runbooksFile(t, o, policy.ApprovalsPath) != before {
			t.Errorf("%s: main changed", c.name)
		}
	}
}

func TestAfterTheMergeTheCoreUsesTheNewApprovalSettings(t *testing.T) {
	o := proposalOrchestrator(t)
	if need, err := o.ApproversRequired("T3"); err != nil || need != 2 {
		t.Fatalf("before the change T3 needs %d approvers: %v", need, err)
	}
	wi := proposeRunbooks(t, o, "propose/one-approver",
		map[string]string{policy.ApprovalsPath: `{"t3_approvers": 1}` + "\n"})
	if wi.Tier != "T3" || wi.TierRule != "t3-approvers-lowered" {
		t.Fatalf("the work item is %+v, rule %s; want T3 t3-approvers-lowered", view(wi),
			wi.TierRule)
	}
	wi = approveAs(t, o, wi.ID, "alice", "bob")
	if wi.State != StateDone {
		t.Fatalf("the work item is %+v", view(wi))
	}
	if need, err := o.ApproversRequired("T3"); err != nil || need != 1 {
		t.Fatalf("after the change T3 needs %d approvers: %v", need, err)
	}
}

func TestAChangeThatWidensTheApprovalsThroughMCPIsT3(t *testing.T) {
	o := proposalOrchestrator(t)
	narrow := `{"t3_approvers": 2, "mcp_approve_tiers": ["T1"]}` + "\n"
	_, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: "clanker-runbooks", Message: "Only T1 through MCP",
		Files: map[string]string{policy.ApprovalsPath: narrow}})
	must(t, err)
	cases := []struct{ name, settings, tier, rule string }{
		{"wider", `{"t3_approvers": 2, "mcp_approve_tiers": ["T1", "T3"]}`, "T3",
			"mcp-approvals-widen"},
		{"back to the default", `{"t3_approvers": 2}`, "T3", "mcp-approvals-widen"},
		{"narrower", `{"t3_approvers": 2, "mcp_approve_tiers": []}`, "T2", runbooksFloorRule},
		{"the same settings in another layout",
			`{"t3_approvers": 2, "mcp_approve_tiers": ["T1"]} `, "T2", runbooksFloorRule},
	}
	for i, c := range cases {
		wi := proposeRunbooks(t, o, fmt.Sprintf("propose/mcp-%d", i),
			map[string]string{policy.ApprovalsPath: c.settings + "\n"})
		if wi.State != StateAwaitingApproval || wi.Tier != c.tier || wi.TierRule != c.rule {
			t.Errorf("%s: the work item is %+v, rule %s; want %s %s", c.name, view(wi),
				wi.TierRule, c.tier, c.rule)
		}
	}
}

func TestAMergeAfterMainMovedChecksTheChangeAgain(t *testing.T) {
	o := proposalOrchestrator(t)
	routes := strings.Replace(runbooksFile(t, o, routesPath), "digest", "immediate", 1)
	wi := proposeRunbooks(t, o, "propose/routes", map[string]string{routesPath: routes})
	_, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: "clanker-runbooks", Message: "Another change",
		Files: map[string]string{"README.md": "Runbooks\n"}})
	must(t, err)
	approved := wi.Commit
	wi = approveAs(t, o, wi.ID, "alice")
	if wi.State != StateAwaitingApproval || wi.Commit == approved {
		t.Fatalf("the work item is %+v, want a new commit that waits for approval", view(wi))
	}
	if runbooksFile(t, o, routesPath) == routes {
		t.Fatal("the change merged with no check of the new main")
	}
	wi = approveAs(t, o, wi.ID, "alice")
	if wi.State != StateDone || runbooksFile(t, o, routesPath) != routes {
		t.Fatalf("after the approval of the new commit the work item is %+v", view(wi))
	}
}

func TestAMergeThatRemovesARunbookDropsItsStandingApproval(t *testing.T) {
	o := proposalOrchestrator(t)
	must(t, o.SignStandingApproval("paperboat", "restart-component", "alice"))
	wi := proposeRunbooks(t, o, "propose/remove", nil,
		"jobs/paperboat/restart-component.json", "jobs/paperboat/restart-component.sh")
	wi = approveAs(t, o, wi.ID, "alice", "bob")
	if wi.State != StateDone {
		t.Fatalf("the work item is %+v", view(wi))
	}
	signer, err := o.StandingApprover("paperboat", "restart-component")
	must(t, err)
	removed := proposalEvents(t, o, wi.ID, "runbooks.removed")
	if signer != "" || len(removed) != 1 {
		t.Fatalf("the signature is %q and the events runbooks.removed %+v", signer, removed)
	}
}

func TestARunbooksChangeDoesNotWaitForAMaintenanceWindow(t *testing.T) {
	o := proposalOrchestrator(t)
	windows := `{"windows": [{"days": ["sun"], "start": "02:00", "minutes": 60, ` +
		`"time_zone": "UTC"}]}` + "\n"
	_, err := o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: "clanker-runbooks", Message: "Windows",
		Files: map[string]string{policy.WindowsPath: windows}})
	must(t, err)
	wi := proposeRunbooks(t, o, "propose/rules",
		map[string]string{tierPath: runbooksFile(t, o, tierPath) + "\n"})
	wi = approveAs(t, o, wi.ID, "alice", "bob")
	if wi.Tier != "T3" || wi.State != StateDone {
		t.Fatalf("the work item is %+v", view(wi))
	}
}

func TestAProposalInAnotherRepositoryIsRefused(t *testing.T) {
	o := proposalOrchestrator(t)
	_, err := o.ReceiveProposal(BranchPush{Repo: "paperboat-releases", Branch: "propose/x",
		Pusher: carol}, func() error { return nil })
	expectErr(t, err, ErrInvalid, "only in platform-live or runbooks")
	items, err := o.List()
	must(t, err)
	if len(items) != 0 {
		t.Fatalf("the refused push made the work items %+v", items)
	}
}
