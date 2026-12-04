package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
)

// A person proposes a change by a push of a branch propose/<name> (docs/GIT.md). The first
// push opens a pull request against main and a work item. In the platform repository it is
// of kind change, which takes the path of every change: the plan, the scope guard, the plan
// guard, the permission rehearsal, the tier rules and the approvals. In the runbooks
// repository it is of kind runbooks-change: the check of its files, the tier rules and the
// approvals (runbookschange.go). A new push to the branch plans the same work item again.
// The person who pushed is the author: at tier T3 the approval of the author does not
// count, unless one person approves alone.

// ProposalPrefix starts the name of each branch with which a person proposes a change.
const ProposalPrefix = "propose/"

// KindChange is the kind of the work item of a pull request that a person opened.
const KindChange = "change"

// proposalActor makes the commits of the core on the branch of a proposal: the merge of main.
const proposalActor = "clanker-orchestrator"

// IsProposal reports whether a branch is the branch of a proposal.
func IsProposal(branch string) bool {
	name, found := strings.CutPrefix(branch, ProposalPrefix)
	return found && name != ""
}

// BranchPush is the push of one branch of a proposal by a person.
type BranchPush struct {
	// Repo is the repository of the branch: PlatformRepo or RunbooksRepo.
	Repo   string
	Branch string
	// Deletes is set when the push removes the branch.
	Deletes bool
	Pusher  User
}

// Proposal is what a push of a branch of a proposal did.
type Proposal struct {
	// WorkItem and PR are the work item and the pull request of the branch, or empty.
	WorkItem string
	PR       int64
	// Messages are lines for the person who pushed.
	Messages []string
	// Next is the work that follows the answer to the push: the plan, or the withdrawal of
	// the work item. It runs in the background. Nil when nothing follows.
	Next func(ctx context.Context) error
}

// waitingStates are the states of a work item of a proposal that a new push plans again.
var waitingStates = []string{StateDetected, StateDrafting, StatePlanned, StateAwaitingApproval,
	StateChangesRequested}

// applyingStates are the states in which a work item applies its commit, or soon will. A
// push to its branch then waits: the merge after the apply needs the planned commit.
var applyingStates = []string{StateApproved, StateScheduled, StateApplying, StateVerifying}

// onlyEnv returns the environment of the core. A push names no environment.
func (o *Orchestrator) onlyEnv() (string, error) {
	if len(o.Envs) != 1 {
		return "", fmt.Errorf("%w: this core has %d environments, and a push cannot name one",
			ErrConflict, len(o.Envs))
	}
	for name := range o.Envs {
		return name, nil
	}
	return "", nil
}

// ReceiveProposal handles a push of a branch of a proposal. It refuses the push while the
// work item of the branch applies; otherwise it stores the push with store and opens, plans
// again or withdraws the work item. The check of the state and the move of the branch hold
// the lock of the decisions on the work item, so that no approval comes between them. A
// refusal wraps ErrConflict.
func (o *Orchestrator) ReceiveProposal(p BranchPush, store func() error) (Proposal, error) {
	if _, known := proposalKinds[p.Repo]; !known {
		return Proposal{}, fmt.Errorf("%w: a person proposes a change only in %s or %s, not "+
			"in %q", ErrInvalid, PlatformRepo, RunbooksRepo, p.Repo)
	}
	pr, open, err := o.Forge.OpenPullFor(p.Repo, p.Branch)
	if err != nil {
		return Proposal{}, err
	}
	current, unlock, err := o.holdWorkItem(pr, open, p.Branch)
	if err != nil {
		return Proposal{}, err
	}
	defer unlock()
	if err := store(); err != nil {
		return Proposal{}, err
	}
	switch {
	case p.Deletes:
		return o.withdraw(p, pr, open, current)
	case !open:
		return o.openProposal(p)
	case slices.Contains(waitingStates, current.State):
		return o.replanProposal(p, pr, current), nil
	default:
		return o.nextRound(p, pr, current)
	}
}

// holdWorkItem takes the lock of the decisions on the work item of the open pull request of
// a branch and returns the work item and the unlock. It refuses a push to the branch while
// the work item applies. A branch with no work item gives an empty one.
func (o *Orchestrator) holdWorkItem(pr forge.PullRequest, open bool, branch string) (WorkItem,
	func(), error) {
	if !open || pr.WorkItem == "" {
		return WorkItem{}, func() {}, nil
	}
	unlock := o.lockDecisions(pr.WorkItem)
	current, err := o.Get(pr.WorkItem)
	if err == nil && slices.Contains(applyingStates, current.State) {
		err = fmt.Errorf("%w: %s is approved and applies %s now (state %s). Push again after "+
			"it ends", ErrConflict, current.ID, branch, current.State)
	}
	if err != nil {
		unlock()
		return WorkItem{}, nil, err
	}
	return current, unlock, nil
}

// proposalKinds are the kinds of the work item of a proposal in each repository.
var proposalKinds = map[string]string{PlatformRepo: KindChange, RunbooksRepo: KindRunbooksChange}

// pushedTrigger is the trigger of the work item of a push.
func pushedTrigger(p BranchPush, commit string) string {
	return fmt.Sprintf("%s pushed %s (commit %s)", p.Pusher.Display, p.Branch, shortCommit(commit))
}

// openProposal opens the pull request of a new branch of a proposal and its work item. The
// subject of the newest commit is the title of both.
func (o *Orchestrator) openProposal(p BranchPush) (Proposal, error) {
	env, err := o.onlyEnv()
	if err != nil {
		return Proposal{}, err
	}
	log, err := o.Forge.Log(p.Repo, p.Branch, 1)
	if err != nil || len(log) == 0 {
		return Proposal{}, fmt.Errorf("read the newest commit of %s: %w", p.Branch, err)
	}
	title := log[0].Subject
	if strings.TrimSpace(title) == "" {
		title = "Change on " + p.Branch
	}
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: p.Repo, Branch: p.Branch,
		Title: title, Body: fmt.Sprintf("Pushed by %s to %s of %s.", p.Pusher.Display, p.Branch,
			p.Repo), Author: p.Pusher.Name}, o.now())
	if err != nil {
		return Proposal{}, err
	}
	wi, err := o.Create(NewWorkItem{Title: title, Kind: proposalKinds[p.Repo], Env: env,
		Trigger: pushedTrigger(p, pr.HeadCommit), Actor: p.Pusher.Name})
	if err != nil {
		return Proposal{}, err
	}
	return o.startRound(p, pr, wi, fmt.Sprintf("Proposed as work item %s with pull request "+
		"#%d. It %s now, then waits for approval.", wi.ID, pr.ID, planVerb(p.Repo)))
}

// startRound links a new work item to the pull request and plans it in the background.
func (o *Orchestrator) startRound(p BranchPush, pr forge.PullRequest, wi WorkItem,
	message string) (Proposal, error) {
	if err := o.Forge.SetPullWorkItem(pr.ID, wi.ID); err != nil {
		return Proposal{}, err
	}
	return Proposal{WorkItem: wi.ID, PR: pr.ID, Messages: o.pushLines(p, message),
		Next: func(ctx context.Context) error {
			return o.planProposal(ctx, wi.ID, pr.ID, p.Pusher.Name)
		}}, nil
}

// planVerb says what the work item of a proposal does first in a repository.
func planVerb(repo string) string {
	if repo == RunbooksRepo {
		return "checks the files"
	}
	return "plans"
}

// replanProposal plans the work item of a branch again for its new commit.
func (o *Orchestrator) replanProposal(p BranchPush, pr forge.PullRequest, wi WorkItem) Proposal {
	message := wi.ID + " plans the new commit."
	if p.Repo == RunbooksRepo {
		message = wi.ID + " checks the files of the new commit."
	}
	return Proposal{WorkItem: wi.ID, PR: pr.ID, Messages: o.pushLines(p,
		message+" Approvals of an earlier commit do not count."),
		Next: func(ctx context.Context) error {
			return o.planProposal(ctx, wi.ID, pr.ID, p.Pusher.Name)
		}}
}

// nextRound gives the open pull request of a branch whose work item ended a new work item.
// A failed work item runs again as the new one, so that nobody runs it again on its own.
func (o *Orchestrator) nextRound(p BranchPush, pr forge.PullRequest, ended WorkItem) (Proposal,
	error) {
	env, err := o.onlyEnv()
	if err != nil {
		return Proposal{}, err
	}
	head, err := o.Forge.Head(p.Repo, p.Branch)
	if err != nil {
		return Proposal{}, err
	}
	retry := ""
	if ended.State == StateFailed {
		retry = ended.ID
	}
	wi, err := o.Create(NewWorkItem{Title: pr.Title, Kind: proposalKinds[p.Repo], Env: env,
		Trigger: pushedTrigger(p, head), Actor: p.Pusher.Name, RetryOf: retry})
	if err != nil {
		return Proposal{}, err
	}
	message := fmt.Sprintf("Work item %s plans the new commit of pull request #%d.", wi.ID,
		pr.ID)
	if ended.ID != "" {
		message = fmt.Sprintf("Work item %s plans the new commit of pull request #%d; %s "+
			"ended %s.", wi.ID, pr.ID, ended.ID, ended.State)
	}
	return o.startRound(p, pr, wi, message)
}

// withdraw closes the pull request of a branch that a push removed. A work item that waits
// ends Rejected in the background: the change is withdrawn.
func (o *Orchestrator) withdraw(p BranchPush, pr forge.PullRequest, open bool,
	current WorkItem) (Proposal, error) {
	if !open {
		return Proposal{Messages: []string{"The branch is removed. It had no open pull " +
			"request."}}, nil
	}
	if err := o.Forge.ClosePull(pr.ID); err != nil {
		return Proposal{}, err
	}
	o.emit(audit.Event{Type: "pr.closed", Actor: p.Pusher.Name, Env: current.Env,
		WorkItem: current.ID, Summary: fmt.Sprintf("Pull request #%d closed: %s removed %s",
			pr.ID, p.Pusher.Display, p.Branch),
		Data: map[string]any{"pr": pr.ID, "branch": p.Branch}})
	proposal := Proposal{WorkItem: current.ID, PR: pr.ID,
		Messages: []string{fmt.Sprintf("Pull request #%d is closed.", pr.ID)}}
	if !slices.Contains(waitingStates, current.State) {
		return proposal, nil
	}
	proposal.Messages = append(proposal.Messages, current.ID+" is withdrawn.")
	proposal.Next = func(context.Context) error {
		return o.withdrawWork(current.ID, p)
	}
	return proposal, nil
}

// withdrawWork ends a waiting work item of a removed branch as Rejected. It holds the lock of
// the environment, so that no plan of the work item runs, and the lock of its decisions.
func (o *Orchestrator) withdrawWork(id string, p BranchPush) error {
	wi, err := o.Get(id)
	if err != nil {
		return err
	}
	unlockEnv := o.lockEnv(wi.Env)
	defer unlockEnv()
	unlock := o.lockDecisions(id)
	defer unlock()
	if wi, err = o.Get(id); err != nil || !slices.Contains(waitingStates, wi.State) {
		return err
	}
	return o.setState(&wi, StateRejected, p.Pusher.Name, fmt.Sprintf("withdrawn: %s removed "+
		"the branch %s", p.Pusher.Display, p.Branch))
}

// rebaseText says how the author brings a branch that conflicts with main up to date.
func rebaseText(branch string, paths []string) string {
	return fmt.Sprintf("%s conflicts with main in %s. Rebase it on main and push it again: "+
		"git fetch origin; git rebase origin/main; git push --force-with-lease origin "+
		"HEAD:%s", branch, strings.Join(paths, ", "), branch)
}

// pushLines returns the message, and the conflict of the branch with main when it has one.
// A failure to compare is a line too: the plan of the work item says more. For the runbooks
// repository it adds the problems of the files of the branch, which the work item finds
// again when it checks the merge with main.
func (o *Orchestrator) pushLines(p BranchPush, message string) []string {
	lines := []string{message}
	paths, err := o.Forge.Conflicts(p.Repo, p.Branch)
	switch {
	case err != nil:
		lines = append(lines, "The core could not compare the branch with main: "+err.Error())
	case len(paths) > 0:
		lines = append(lines, rebaseText(p.Branch, paths))
	}
	if p.Repo != RunbooksRepo {
		return lines
	}
	head, err := o.Forge.Head(p.Repo, p.Branch)
	if err == nil {
		err = o.CheckRunbooksFiles(head)
	}
	if err != nil {
		lines = append(lines, "The files of the branch do not pass the checks: "+
			strings.Join(strings.Fields(err.Error()), " "))
	}
	return lines
}

// ConflictReason returns the reason of a work item whose pull request does not merge with
// main: for the branch of a proposal it says how to rebase, for another branch it is the
// error.
func ConflictReason(branch string, err error) string {
	var conflict *forge.ConflictError
	if IsProposal(branch) && errors.As(err, &conflict) {
		return rebaseText(branch, conflict.Paths)
	}
	return err.Error()
}

// pullConflictReason returns the reason of a work item whose pull request does not merge
// with main, with how to rebase for the branch of a proposal. When the pull request cannot be
// read, the reason is the error of the merge alone.
func (o *Orchestrator) pullConflictReason(prID int64, err error) string {
	pr, readErr := o.Forge.Pull(prID)
	if readErr != nil {
		return err.Error()
	}
	return ConflictReason(pr.Branch, err)
}

// planProposal plans a work item of a proposal for the newest commit of its branch. Under
// the lock of the environment, so that no earlier plan of the work item still runs, it
// supersedes the plans of the work item, brings the branch up to date with main and links
// the pull request again. A conflict with main moves the work item to ChangesRequested with
// how to rebase. Then it plans.
func (o *Orchestrator) planProposal(ctx context.Context, id string, prID int64,
	actor string) error {
	wi, err := o.Get(id)
	if err != nil {
		return err
	}
	attached, err := o.attachProposal(wi.Env, id, prID, actor)
	if err != nil || !attached {
		return err
	}
	_, err = o.PlanWorkItem(ctx, id)
	return err
}

// attachProposal links the newest commit of the pull request to the work item. It reports
// false when the work item no longer waits, or when the branch conflicts with main.
func (o *Orchestrator) attachProposal(env, id string, prID int64, actor string) (bool, error) {
	unlockEnv := o.lockEnv(env)
	defer unlockEnv()
	unlock := o.lockDecisions(id)
	defer unlock()
	wi, err := o.Get(id)
	if err != nil || !slices.Contains(waitingStates, wi.State) {
		return false, err
	}
	if _, err := o.DB.Exec(`UPDATE plans SET superseded = 1 WHERE work_item = $1`,
		id); err != nil {
		return false, fmt.Errorf("supersede the plans of %s: %w", id, err)
	}
	pull, err := o.Forge.Pull(prID)
	if err != nil {
		return false, err
	}
	if _, err := o.Forge.UpdatePull(prID, proposalActor); err != nil {
		return false, o.setState(&wi, StateChangesRequested, "forge",
			ConflictReason(pull.Branch, err))
	}
	pr, paths, err := o.pullLayers(&wi, prID)
	if err != nil {
		return false, o.fail(&wi, "orchestrator", fmt.Errorf("attach pull request %d to %s: %w",
			prID, id, err))
	}
	o.emit(audit.Event{Type: "pr.updated", Actor: actor, Env: wi.Env, WorkItem: wi.ID,
		Summary: fmt.Sprintf("Pull request #%d at %s: %s", pr.ID, shortCommit(pr.HeadCommit),
			pr.Title),
		Data: map[string]any{"pr": pr.ID, "repo": pr.Repo, "branch": pr.Branch,
			"commit": pr.HeadCommit, "paths": paths, "author": pr.Author}})
	return true, o.setState(&wi, StateDrafting, actor, "the plan of commit "+
		shortCommit(pr.HeadCommit)+" starts")
}
