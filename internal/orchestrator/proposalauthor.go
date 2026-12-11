package orchestrator

import (
	"fmt"
	"log/slog"
	"slices"
)

// The author of a proposal is the person who pushed its branch, as the pull request records
// it, never the author that a commit names. At tier T3 the approval of the author does not
// count and is refused, unless the approval settings let one person approve alone. The
// broker checks the same rule when it issues the grant of an apply.

// ChangeAuthor returns the person who proposed the change of a work item with a push, and
// whether that person may approve it: at tier T3 only when one person approves alone. name
// is empty for a work item that no push proposed.
func (o *Orchestrator) ChangeAuthor(wi WorkItem) (name string, mayApprove bool, err error) {
	if wi.PRID == 0 {
		return "", false, nil
	}
	pr, err := o.Forge.Pull(wi.PRID)
	if err != nil {
		return "", false, err
	}
	if !IsProposal(pr.Branch) || pr.Author == "" {
		return "", false, nil
	}
	if wi.Tier != "T3" {
		return pr.Author, true, nil
	}
	settings, err := ApprovalSettings(o.Forge)
	if err != nil {
		return "", false, err
	}
	return pr.Author, settings.OnePersonAlone(), nil
}

// grantRequester returns the person whom the grant of an apply does not count as an
// approver: the author of a proposal that may not approve it, or "".
func (o *Orchestrator) grantRequester(wi WorkItem) (string, error) {
	author, mayApprove, err := o.ChangeAuthor(wi)
	if err != nil || mayApprove {
		return "", err
	}
	return author, nil
}

// countedApprovers leaves out of the approvers the person who asked for a run of a runbook
// and the author of a proposal, each when that person may not approve.
func (o *Orchestrator) countedApprovers(wi WorkItem, approvers []string) ([]string, error) {
	approvers, err := o.runApprovers(wi, approvers)
	if err != nil {
		return nil, err
	}
	author, err := o.grantRequester(wi)
	if err != nil || author == "" {
		return approvers, err
	}
	return slices.DeleteFunc(approvers, func(name string) bool { return name == author }), nil
}

// checkProposalDecision refuses an approval of a proposal while its branch has a commit that
// the plans do not cover: a push came after the plan, and the work item plans again. It
// refuses the approval of the author at tier T3 too, unless one person approves alone. The
// author can still reject the change.
func (o *Orchestrator) checkProposalDecision(wi WorkItem, user User, d Decision) error {
	if d.Decision != "approve" || wi.PRID == 0 {
		return nil
	}
	pr, err := o.Forge.Pull(wi.PRID)
	if err != nil || !IsProposal(pr.Branch) {
		return err
	}
	if err := o.checkProposalHead(wi, pr.Repo, pr.Branch); err != nil {
		return err
	}
	return o.checkAuthorDecision(wi, user)
}

// checkAuthorDecision refuses the approval of the author of a proposal that may not approve
// it.
func (o *Orchestrator) checkAuthorDecision(wi WorkItem, user User) error {
	author, mayApprove, err := o.ChangeAuthor(wi)
	if err != nil {
		return fmt.Errorf("%w: who may approve %s is not known: %v", ErrConflict, wi.ID, err)
	}
	if author == user.Name && !mayApprove {
		return fmt.Errorf("%w: %s proposed %s, and the approval settings need other people to "+
			"approve a change of tier %s. Another approver decides; %s can still reject it",
			ErrForbidden, user.Name, wi.ID, wi.Tier, user.Name)
	}
	return nil
}

// checkProposalHead refuses a decision while the branch of a proposal is not at the commit
// that the plans of its work item cover.
func (o *Orchestrator) checkProposalHead(wi WorkItem, repo, branch string) error {
	head, err := o.Forge.Head(repo, branch)
	if err != nil {
		return fmt.Errorf("%w: the branch %s of %s is gone: %v", ErrConflict, branch, wi.ID, err)
	}
	if head != wi.Commit {
		return fmt.Errorf("%w: %s has a newer commit than the plans of %s, which plans it "+
			"again. Decide on the new plans", ErrConflict, branch, wi.ID)
	}
	return nil
}

// proposalFacts adds the author and the branch of a proposal to the data of a request for
// approval, so that the chat and the email name them. A request whose pull request cannot be
// read goes out without them; the page of the work item shows the pull request.
func (o *Orchestrator) proposalFacts(wi WorkItem, data map[string]any) {
	author, branch := o.Proposer(wi)
	if branch == "" {
		return
	}
	data["author"], data["branch"], data["pr"] = author, branch, wi.PRID
}

// Proposer returns the author, by display name, and the branch of a change that a person
// proposed with a push. Both are empty for another change, and when the pull request
// cannot be read.
func (o *Orchestrator) Proposer(wi WorkItem) (author, branch string) {
	if wi.PRID == 0 || o.Forge == nil {
		return "", ""
	}
	pr, err := o.Forge.Pull(wi.PRID)
	if err != nil {
		slog.Warn("the request for approval names no author", "work_item", wi.ID, "error", err)
		return "", ""
	}
	if !IsProposal(pr.Branch) {
		return "", ""
	}
	author = pr.Author
	if user, err := o.GetUser(pr.Author); err == nil {
		author = user.Display
	}
	return author, pr.Branch
}
