package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// With a sign-in, a person proposes a change by a push to a branch propose/<name> of the
// platform repository or of the runbooks repository, and nothing else: every other
// reference is the core's. The gate
// already let only an approver or an admin through. The first push of a branch makes the
// person its owner; only the owner pushes to it again, force-pushes or removes it. Each push
// and each refusal is an audit event with the person.

// proposeHint says how to propose a change instead of what a push tried.
const proposeHint = "To propose a change, push a branch of your own whose name starts " +
	"with " + orchestrator.ProposalPrefix + ": git push origin HEAD:" +
	orchestrator.ProposalPrefix + "<name>"

// receiver returns the rules of a push: those of a person who signed in, or the protected
// branches of the demo, where git has no sign-in.
func (s *Server) receiver() forge.Receiver {
	if s.Identify == nil {
		return nil
	}
	return s.receivePush
}

// pushRule returns the branch that a push of user may change, or why the push is refused.
func (s *Server) pushRule(user orchestrator.User, push forge.Push) (forge.RefUpdate, string) {
	if push.Repo != orchestrator.PlatformRepo && push.Repo != orchestrator.RunbooksRepo {
		return forge.RefUpdate{}, fmt.Sprintf("a push changes only the repositories %s and %s, "+
			"not %s. %s", orchestrator.PlatformRepo, orchestrator.RunbooksRepo, push.Repo,
			proposeHint)
	}
	if len(push.Updates) != 1 {
		return forge.RefUpdate{}, "push one branch at a time. " + proposeHint
	}
	update := push.Updates[0]
	branch, isBranch := update.Branch()
	if !isBranch || !orchestrator.IsProposal(branch) {
		return forge.RefUpdate{}, fmt.Sprintf("%s belongs to the core: it changes main and its "+
			"own branches only after an approval. %s", update.Ref, proposeHint)
	}
	if update.Creates() {
		return update, ""
	}
	if refusal := s.ownerRefusal(user, push.Repo, branch); refusal != "" {
		return forge.RefUpdate{}, refusal
	}
	return update, ""
}

// ownerRefusal says why a person may not move or remove a branch that exists, or is empty
// when the person is its owner.
func (s *Server) ownerRefusal(user orchestrator.User, repo, branch string) string {
	owner, err := s.Forge.BranchOwner(repo, branch)
	if err != nil {
		return err.Error()
	}
	if owner == user.Name {
		return ""
	}
	if owner == "" {
		owner = "nobody"
	}
	return fmt.Sprintf("%s belongs to %s, and only its owner pushes to it or removes it. Push "+
		"your change to a branch of your own, such as %s-%s", branch, owner, branch, user.Name)
}

// pushAction names what a push did to a branch for the audit log: create, update, force
// (an update that drops commits) or delete.
func (s *Server) pushAction(repo string, update forge.RefUpdate) string {
	switch {
	case update.Creates():
		return "create"
	case update.Deletes():
		return "delete"
	}
	forward, err := s.Forge.FastForward(repo, update.Old, update.New)
	if err == nil && !forward {
		return "force"
	}
	return "update"
}

// refusePush records a refused push and answers it.
func (s *Server) refusePush(user orchestrator.User, push forge.Push,
	reason string) forge.PushResult {
	refs := []string{}
	for _, update := range push.Updates {
		refs = append(refs, update.Ref)
	}
	s.Audit.MustAppend(audit.Event{Type: "git.push_refused", Actor: user.Name,
		Summary: fmt.Sprintf("Push of %s to %s refused: %s", strings.Join(refs, ", "),
			push.Repo, reason),
		Data: map[string]any{"repo": push.Repo, "refs": refs, "reason": reason}})
	return forge.PushResult{Refused: reason}
}

// receivePush decides on a push of a person who signed in. An accepted push opens, plans
// again or withdraws the work item of its branch.
func (s *Server) receivePush(r *http.Request, push forge.Push,
	store func() error) forge.PushResult {
	user, err := s.currentUser(r)
	if err != nil {
		return forge.PushResult{Refused: err.Error()}
	}
	update, refusal := s.pushRule(user, push)
	if refusal != "" {
		return s.refusePush(user, push, refusal)
	}
	branch, _ := update.Branch()
	action := ""
	proposal, err := s.Orch.ReceiveProposal(orchestrator.BranchPush{Repo: push.Repo,
		Branch: branch, Deletes: update.Deletes(), Pusher: user}, func() error {
		if err := store(); err != nil {
			return err
		}
		// The new commit is in the forge now, so its history tells a force push.
		action = s.pushAction(push.Repo, update)
		return s.recordOwner(push.Repo, branch, user, update)
	})
	if err != nil {
		return s.refusePush(user, push, err.Error())
	}
	s.Audit.MustAppend(audit.Event{Type: "git.pushed", Actor: user.Name,
		WorkItem: proposal.WorkItem,
		Summary:  fmt.Sprintf("%s pushed %s to %s (%s)", user.Display, branch, push.Repo, action),
		Data: map[string]any{"repo": push.Repo, "branch": branch, "old": update.Old,
			"new": update.New, "action": action, "pr": proposal.PR}})
	if proposal.Next != nil {
		s.background("the proposal "+branch, proposal.Next)
	}
	return forge.PushResult{Messages: s.pushMessages(proposal)}
}

// recordOwner makes the person the owner of a branch that the push made, and forgets the
// owner of a branch that the push removed.
func (s *Server) recordOwner(repo, branch string, user orchestrator.User,
	update forge.RefUpdate) error {
	switch {
	case update.Creates():
		now := store.FormatTime(s.Orch.Clock.Now())
		return s.Forge.SetBranchOwner(repo, branch, user.Name, now)
	case update.Deletes():
		return s.Forge.SetBranchOwner(repo, branch, "", "")
	}
	return nil
}

// pushMessages returns the lines that git shows after the push, with the link of the work
// item.
func (s *Server) pushMessages(proposal orchestrator.Proposal) []string {
	lines := append([]string{}, proposal.Messages...)
	if proposal.WorkItem != "" && s.PublicURL != "" {
		lines = append(lines, "Open it: "+s.PublicURL+"/work/"+proposal.WorkItem)
	}
	return lines
}

// postPullAllowed refuses a pull request that a person opens through the API when people
// sign in: a push to a branch propose/<name> opens it, with its owner as the author.
func (s *Server) postPullAllowed() error {
	if s.Identify == nil {
		return nil
	}
	return forbidden(fmt.Errorf("with a sign-in, a push opens the pull request. %s",
		proposeHint))
}

// addAuthor adds the author of a change that a push proposed to the detail of its work
// item, with whether that person may approve it: the field has the form of requester.
func (s *Server) addAuthor(detail map[string]any, wi orchestrator.WorkItem) error {
	name, mayApprove, err := s.Orch.ChangeAuthor(wi)
	if err != nil || name == "" {
		return err
	}
	detail["author"] = requester{Name: name, MayApprove: mayApprove}
	return nil
}
