package orchestrator

import (
	"context"
	"fmt"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// applyRunbooks applies an approved change of the runbooks repository: it merges the pull
// request at the approved commit and verifies the policy at the new head of main. When main
// moved after the check, the merge would make a tree that nobody checked or approved: the
// work item checks the change again and waits for new approvals. The caller holds the lock
// of the environment.
func (o *Orchestrator) applyRunbooks(ctx context.Context, wi WorkItem) (WorkItem, error) {
	current, err := o.mainContained(wi)
	if err != nil {
		return wi, o.fail(&wi, "forge", err)
	}
	if !current {
		return o.recheckRunbooks(ctx, wi)
	}
	approvers, err := o.approversNow(wi)
	if err != nil || approvers == nil {
		return wi, err
	}
	merged, err := o.mergeRunbooks(&wi)
	if err != nil || !merged {
		return wi, err
	}
	return o.verifyRunbooks(ctx, wi, approvers)
}

// mergeRunbooks merges the pull request of a runbooks work item at its approved commit and
// drops the standing approvals of the runbooks that the change removes. It reports false
// when the work item failed, with the reason in its state.
func (o *Orchestrator) mergeRunbooks(wi *WorkItem) (bool, error) {
	removed, err := o.removedRunbooks(*wi)
	if err != nil {
		return false, o.fail(wi, "orchestrator", err)
	}
	wi.MaintenanceWindow = ""
	if err := o.setState(wi, StateApplying, "orchestrator", "merge started"); err != nil {
		return false, err
	}
	if err := o.mergePull(*wi, fmt.Sprintf("Pull request #%d of %s merged after approval",
		wi.PRID, RunbooksRepo)); err != nil {
		return false, o.setState(wi, StateFailed, "forge", err.Error())
	}
	if err := o.dropStandingApprovals(*wi, removed); err != nil {
		return false, o.setState(wi, StateFailed, "orchestrator", err.Error())
	}
	return true, nil
}

// approversNow counts the approvers of a runbooks work item again before the merge, since
// no grant does it: the approval settings can need more people now. When too few approved,
// the work item waits for approval again and approversNow returns nil.
func (o *Orchestrator) approversNow(wi WorkItem) ([]string, error) {
	approvers, err := o.validApprovers(wi)
	if err != nil {
		return nil, err
	}
	need, err := o.ApproversNeeded(wi)
	if err != nil {
		return nil, o.setState(&wi, StateFailed, "orchestrator", err.Error())
	}
	if len(approvers) >= need {
		return approvers, nil
	}
	return nil, o.setState(&wi, StateAwaitingApproval, "orchestrator", fmt.Sprintf("%d of %d "+
		"approvers: the approval settings need more approvers now", len(approvers), need))
}

// mainContained reports whether the approved commit of a runbooks work item has the head of
// main in its history, so that the merge gives the tree of that commit.
func (o *Orchestrator) mainContained(wi WorkItem) (bool, error) {
	main, err := o.Forge.Head(RunbooksRepo, "main")
	if err != nil {
		return false, err
	}
	return o.Forge.FastForward(RunbooksRepo, main, wi.Commit)
}

// recheckRunbooks checks a change of the runbooks repository again after main moved under
// it. The approvals of the earlier commit do not cover the new one.
func (o *Orchestrator) recheckRunbooks(ctx context.Context, wi WorkItem) (WorkItem, error) {
	reason := "main of " + RunbooksRepo + " moved after the check, so the core checks the " +
		"change again with it"
	o.emit(audit.Event{Type: "apply.refused", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: "Merge refused: " + reason,
		Data: map[string]any{"reason": reason}})
	if err := o.setState(&wi, StatePlanned, "orchestrator", reason); err != nil {
		return WorkItem{}, err
	}
	return o.planRunbooks(ctx, wi, true)
}

// removedRunbooks returns the runbooks, as <pack>/<name>, whose definition the change of a
// work item removes.
func (o *Orchestrator) removedRunbooks(wi WorkItem) ([]string, error) {
	paths, err := o.Forge.ChangedPaths(RunbooksRepo, wi.BaseCommit, wi.Commit)
	if err != nil {
		return nil, err
	}
	removed := []string{}
	for _, changed := range paths {
		rest, inJobs := strings.CutPrefix(changed, RunbookJobsDir+"/")
		ref, isDefinition := strings.CutSuffix(rest, ".json")
		if !inJobs || !isDefinition {
			continue
		}
		if _, err := o.Forge.ReadFile(RunbooksRepo, wi.Commit, changed); err != nil {
			removed = append(removed, ref)
		}
	}
	return removed, nil
}

// dropStandingApprovals drops the standing approvals of the runbooks that a merged change
// removed, so that a runbook of the same name that comes later needs a new signature.
func (o *Orchestrator) dropStandingApprovals(wi WorkItem, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	revoked := []string{}
	for _, ref := range removed {
		packName, name, _ := strings.Cut(ref, "/")
		signer, err := o.dropStandingApproval(packName, name)
		if err != nil {
			return err
		}
		if signer != "" {
			revoked = append(revoked, ref)
		}
	}
	o.emit(audit.Event{Type: "runbooks.removed", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("%s removed the runbooks %s", wi.ID,
			strings.Join(removed, ", ")),
		Data: map[string]any{"runbooks": removed, "standing_approvals_revoked": revoked}})
	return nil
}

// verifyRunbooks verifies a merged change of the runbooks repository: the policy at the new
// head of main loads, and the tier rules give a decision. It records policy.reloaded with
// the commit and the approval settings that hold now. A failure ends the work item Failed;
// the core does not revert the merge.
func (o *Orchestrator) verifyRunbooks(ctx context.Context, wi WorkItem,
	approvers []string) (WorkItem, error) {
	if err := o.setState(&wi, StateVerifying, "orchestrator", "merged"); err != nil {
		return WorkItem{}, err
	}
	head, checks, err := o.loadPolicy(ctx, wi.Env)
	eventType, summary := "verify.passed", "Verification passed: "+wi.Title
	if err != nil {
		eventType, summary = "verify.failed", "Verification failed: "+err.Error()
	}
	o.emit(audit.Event{Type: eventType, Actor: verifierActor, Env: wi.Env, WorkItem: wi.ID,
		Summary: summary, Data: map[string]any{"checks": checks, "reason": errText(err)}})
	if err != nil {
		return wi, o.setState(&wi, StateFailed, verifierActor, err.Error())
	}
	o.emit(audit.Event{Type: "policy.reloaded", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("The core uses the policy of %s at %s",
			RunbooksRepo, shortCommit(head)),
		Data: map[string]any{"commit": head, "pr": wi.PRID, "approvers": approvers,
			"checks": checks}})
	return wi, o.setState(&wi, StateDone, "orchestrator", "verified")
}

// loadPolicy loads the policy at the head of main of the runbooks repository as the core
// uses it: the files pass the checks, the tier rules give a decision for a plan that
// changes nothing, and the approval settings read. It returns the head and the checks.
func (o *Orchestrator) loadPolicy(ctx context.Context, env string) (string, []string, error) {
	head, err := o.Forge.Head(RunbooksRepo, "main")
	if err != nil {
		return "", nil, err
	}
	if err := o.CheckRunbooksFiles(head); err != nil {
		return head, nil, err
	}
	checks := []string{"the files at " + shortCommit(head) + " pass the checks"}
	modules, err := o.policyModulesAt(head)
	if err != nil {
		return head, checks, err
	}
	decision, err := policy.Evaluate(ctx, policy.Input{Kind: KindRunbooksChange,
		Layer: AppLayer, Env: env, PlanJSON: []byte(`{"resource_changes": []}`),
		Modules: modules})
	if err != nil {
		return head, checks, err
	}
	checks = append(checks, fmt.Sprintf("the tier rules give tier %s to a plan that changes "+
		"nothing", decision.Tier))
	settings, err := ApprovalSettings(o.Forge)
	if err != nil {
		return head, checks, err
	}
	checks = append(checks, fmt.Sprintf("a change of tier T3 needs %d approvers, and a "+
		"person may approve the tiers [%s] through MCP", settings.Required("T3"),
		strings.Join(settings.MCPTiers(), " ")))
	return head, checks, nil
}

// errText returns the text of an error, or "" for none.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
