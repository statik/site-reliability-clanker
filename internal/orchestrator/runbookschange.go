package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// A pull request of the runbooks repository is a work item without layers (docs/GIT.md,
// runbooks/README.md): kind runbooks-change for a push of a branch propose/<name>, kind
// runbooks-update for the pull request of a release (runbooksrelease.go). It has no
// OpenTofu plan. Its plan is the check of the files at the head of its branch and the
// tier of the rules at main of the runbooks repository, never the rules of the branch. Its
// apply is the merge at the approved commit, and its verification loads the policy at the
// new head of main. The core reads the rules, the settings, the routes and the runbooks at
// the head of main each time that it needs them, so the merge is the reload.

// KindRunbooksChange is the kind of the work item of a pull request of the runbooks
// repository that a person proposed with a push.
const KindRunbooksChange = "runbooks-change"

// RunbooksWork reports whether a work item is a pull request of the runbooks repository.
func RunbooksWork(wi WorkItem) bool {
	return wi.Kind == KindRunbooksChange || wi.Kind == KindRunbooksUpdate
}

const (
	// runbooksFloorRule is the rule of the lowest tier of a change of the runbooks
	// repository: a person approves each change.
	runbooksFloorRule = "runbooks-change"
	// unclassifiedRule is the rule of a change that the tier rules at main do not classify.
	// Such a change is T3.
	unclassifiedRule = "unclassified-runbooks-change"
	// defaultDecisionRule is the rule of the default decision of tier.rego. Rules that give
	// it for a change of the runbooks repository have no section for that change.
	defaultDecisionRule = "no-changes"
	// approvalSettingsKind is the input kind of the tier rules for a change of the approval
	// settings, with the settings before and after it.
	approvalSettingsKind = "approval-settings"
)

// planRunbooks checks the files of the pull request of a runbooks work item and gives it
// its tier, then asks for the approvals. It first brings the branch up to date with main,
// so that the check covers the tree that the merge makes. A conflict or a failed check stops
// the work item: a proposal waits in ChangesRequested for a new push, the pull request of a
// release fails. again is true when an earlier check was approved.
func (o *Orchestrator) planRunbooks(ctx context.Context, wi WorkItem, again bool) (WorkItem,
	error) {
	paths, err := o.checkedRunbooks(&wi)
	if err != nil || paths == nil {
		return wi, err
	}
	decision := o.runbooksTier(ctx, wi, paths)
	wi.Tier, wi.TierRule = decision.Tier, decision.Rule
	if err := o.setState(&wi, StatePlanned, "orchestrator", "files checked"); err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "policy.evaluated", Actor: "policy", Env: wi.Env, WorkItem: wi.ID,
		Summary: fmt.Sprintf("%s is tier %s by rule %s", wi.Title, wi.Tier, wi.TierRule),
		Data: map[string]any{"tier": wi.Tier, "rule": wi.TierRule,
			"reasons": decision.Reasons, "paths": paths, "repo": RunbooksRepo}})
	wi.Explanation = runbooksExplanation(wi, paths, decision)
	wi.Summary = wi.Explanation.Sentence
	need, err := o.ApproversNeeded(wi)
	if err != nil {
		return wi, o.setState(&wi, StateFailed, "orchestrator", err.Error())
	}
	if wi, err = o.askApproval(wi, nil, need, again); err != nil {
		return wi, err
	}
	_, err = o.supersedeOlderUpdates(wi)
	return wi, err
}

// checkedRunbooks brings the branch of a runbooks work item up to date with main, checks its
// files and returns the paths that it changes. When the branch conflicts with main, a file
// does not pass the checks, or the change is empty, the work item stops with the reason and
// checkedRunbooks returns no paths.
func (o *Orchestrator) checkedRunbooks(wi *WorkItem) ([]string, error) {
	pr, err := o.Forge.SyncPull(wi.PRID)
	if err != nil {
		return nil, o.refuseRunbooks(wi, "forge", o.pullConflictReason(wi.PRID, err))
	}
	wi.Commit, wi.BaseCommit = pr.HeadCommit, pr.BaseCommit
	if err := o.CheckRunbooksFiles(wi.Commit); err != nil {
		return nil, o.refuseRunbooks(wi, "policy", fmt.Sprintf("the files at commit %s do "+
			"not pass the checks: %v", shortCommit(wi.Commit), err))
	}
	paths, err := o.Forge.ChangedPaths(RunbooksRepo, wi.BaseCommit, wi.Commit)
	if err == nil && len(paths) == 0 {
		err = fmt.Errorf("pull request #%d changes no file of the runbooks repository", pr.ID)
	}
	if err != nil {
		return nil, o.fail(wi, "forge", err)
	}
	return paths, nil
}

// refuseRunbooks stops a runbooks work item whose pull request cannot be checked or merged.
// A proposal waits for a new push of its author; another pull request fails.
func (o *Orchestrator) refuseRunbooks(wi *WorkItem, actor, reason string) error {
	pr, err := o.Forge.Pull(wi.PRID)
	if err == nil && IsProposal(pr.Branch) {
		return o.setState(wi, StateChangesRequested, actor, reason+". Fix the branch "+
			pr.Branch+" and push it again")
	}
	return o.setState(wi, StateFailed, actor, reason)
}

// runbooksTier gives a change of the runbooks repository its tier from the tier rules at
// main of that repository. A person approves each change, so the tier is at least T2. When
// the rules give no decision for the change, or cannot be evaluated, the change is T3: the
// rules of a repository from before this change have no section for it.
func (o *Orchestrator) runbooksTier(ctx context.Context, wi WorkItem,
	paths []string) policy.Decision {
	result := policy.Decision{Tier: "T2", Rule: runbooksFloorRule,
		Reasons: []string{"a person approves each change of the runbooks repository"}}
	modules, err := o.policyModules()
	if err != nil {
		return raiseTier(result, unclassified(err))
	}
	inputs, err := o.runbooksInputs(wi, paths)
	if err != nil {
		return raiseTier(result, unclassified(err))
	}
	for _, input := range inputs {
		decision, err := policy.Classify(ctx, modules, input)
		if err == nil && decision.Rule == defaultDecisionRule {
			err = fmt.Errorf("the tier rules at main of %s have no rule for the input kind %s",
				RunbooksRepo, input["kind"])
		}
		if err != nil {
			decision = unclassified(err)
		}
		result = raiseTier(result, decision)
	}
	return result
}

// unclassified is the decision for a change that the tier rules do not classify.
func unclassified(cause error) policy.Decision {
	return policy.Decision{Tier: "T3", Rule: unclassifiedRule,
		Reasons: []string{cause.Error() + ", so the change is tier T3"}}
}

// raiseTier returns the decision with the higher tier. Two decisions of one tier keep the
// rule of the first and the reasons of both.
func raiseTier(current, next policy.Decision) policy.Decision {
	switch {
	case next.Tier > current.Tier:
		return next
	case next.Tier == current.Tier:
		current.Reasons = append(slices.Clone(current.Reasons), next.Reasons...)
	}
	return current
}

// runbooksInputs returns the inputs of the tier rules for a change of the runbooks
// repository: the changed paths with the runbooks that have a standing approval, and the
// approval settings before and after the change when they change.
func (o *Orchestrator) runbooksInputs(wi WorkItem, paths []string) ([]map[string]any, error) {
	standing, err := o.standingRunbooks()
	if err != nil {
		return nil, err
	}
	inputs := []map[string]any{{"kind": KindRunbooksChange, "paths": paths,
		"standing": standing}}
	if !slices.Contains(paths, policy.ApprovalsPath) {
		return inputs, nil
	}
	before, err := o.approvalsObject(wi.BaseCommit)
	if err != nil {
		return nil, err
	}
	after, err := o.approvalsObject(wi.Commit)
	if err != nil || reflect.DeepEqual(before, after) {
		return inputs, err
	}
	return append(inputs, map[string]any{"kind": approvalSettingsKind,
		"approvals": map[string]any{"before": before, "after": after}}), nil
}

// approvalsObject returns the approval settings at a commit of the runbooks repository as
// the JSON object of the file. A repository without the file, or with a file that is not
// a JSON object, gives the empty object: the settings of a repository with no file.
func (o *Orchestrator) approvalsObject(commit string) (map[string]any, error) {
	source, err := o.Forge.ReadFile(RunbooksRepo, commit, policy.ApprovalsPath)
	if errors.Is(err, forge.ErrFileNotFound) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", policy.ApprovalsPath, shortCommit(commit),
			err)
	}
	object := map[string]any{}
	if err := json.Unmarshal([]byte(source), &object); err != nil {
		return map[string]any{}, nil
	}
	return object, nil
}

// standingRunbooks returns the runbooks that have a standing approval, as <pack>/<name>.
func (o *Orchestrator) standingRunbooks() ([]string, error) {
	rows, err := o.DB.Query(`SELECT key FROM kv WHERE key LIKE 'standing_approval.%'
		ORDER BY key`)
	if err != nil {
		return nil, fmt.Errorf("list the standing approvals: %w", err)
	}
	defer rows.Close()
	refs := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("list the standing approvals: %w", err)
		}
		if ref, found := strings.CutPrefix(key, standingPrefix); found {
			refs = append(refs, ref)
		}
	}
	return refs, rows.Err()
}

// runbooksExplanation is the text of the approval page of a change of the runbooks
// repository. It comes from the files and the tier rules, without a model.
func runbooksExplanation(wi WorkItem, paths []string, decision policy.Decision) Explanation {
	return Explanation{
		Sentence: fmt.Sprintf("%s: %d files of the %s repository change: %s.", wi.Title,
			len(paths), RunbooksRepo, strings.Join(paths, ", ")),
		Why:        wi.Trigger,
		Downtime:   "None: the change runs nothing",
		UserEffect: "None",
		CostChange: "None",
		Duration:   "The merge takes seconds",
		PreChecks: []string{"The rule files compile, and the approval settings, the " +
			"maintenance windows, the notification routes and the runbooks parse",
			"The tier comes from the rules at main of the runbooks repository: " +
				strings.Join(decision.Reasons, "; ")},
		Backup: "No backup step: main keeps the commit from before the change",
		Rollback: "No automatic rollback. To undo the change, propose a change that reverts " +
			"it",
		Verification: "The core loads the policy at the new head of main",
		IfDeferred: "The change stays in the queue. The rules and the settings of main stay " +
			"in force.",
		Source: "template",
	}
}
