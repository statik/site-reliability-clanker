package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

const (
	appVars     = "platform/stacks/local/50-app/terraform.tfvars"
	networkVars = "platform/stacks/local/10-network/terraform.tfvars"
)

// proposalOrchestrator has the local environment with the layers below 10-network and
// 50-app applied, a broker that gives each grant a credential, runners whose plans create
// one output, and the people alice, bob and carol. A plan of 50-app is of tier T2, a plan of
// 10-network of tier T3.
func proposalOrchestrator(t *testing.T) *Orchestrator {
	t.Helper()
	o, _ := cloudOrchestrator(t, localEnv, &sessionIssuer{}, "00-bootstrap", "40-platform")
	o.Runners = &outputRunners{}
	t.Cleanup(o.WaitForApplies)
	addPeople(t, o)
	return o
}

// pushTo commits the files on the branch, as a push of carol brings them.
func pushTo(t *testing.T, o *Orchestrator, branch string, files map[string]string) string {
	t.Helper()
	commit, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: branch,
		Base: "main", Author: "carol", Message: "Run two replicas\n\nFor the load.",
		Files: files})
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

// receive hands the push of the branch by the person to the orchestrator. The commits are
// in the forge already, so the store does nothing.
func receive(t *testing.T, o *Orchestrator, branch string, pusher User, deletes bool) (
	Proposal, error) {
	t.Helper()
	return o.ReceiveProposal(BranchPush{Repo: PlatformRepo, Branch: branch, Pusher: pusher,
		Deletes: deletes},
		func() error { return nil })
}

// proposeAndPlan pushes the files on the branch as carol and runs the plan that follows.
func proposeAndPlan(t *testing.T, o *Orchestrator, branch string,
	files map[string]string) WorkItem {
	t.Helper()
	pushTo(t, o, branch, files)
	proposal, err := receive(t, o, branch, carol, false)
	if err != nil {
		t.Fatal(err)
	}
	return runNext(t, o, proposal)
}

// runNext runs the work that follows a push and returns the work item of the proposal.
func runNext(t *testing.T, o *Orchestrator, proposal Proposal) WorkItem {
	t.Helper()
	if proposal.Next != nil {
		if err := proposal.Next(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	wi, err := o.Get(proposal.WorkItem)
	if err != nil {
		t.Fatal(err)
	}
	return wi
}

// must fails the test on an error.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// expectErr fails the test unless err wraps target and holds the text.
func expectErr(t *testing.T, err, target error, text string) {
	t.Helper()
	if !errors.Is(err, target) || !strings.Contains(err.Error(), text) {
		t.Fatalf("error = %v, want %v with %q", err, target, text)
	}
}

// expectLine fails the test unless one of the lines holds the text.
func expectLine(t *testing.T, lines []string, text string) {
	t.Helper()
	if !strings.Contains(strings.Join(lines, "\n"), text) {
		t.Fatalf("the lines %q have no %q", lines, text)
	}
}

// itemView is what a test checks of a work item.
type itemView struct{ ID, State, Tier, Kind, Layers, Commit string }

func view(wi WorkItem) itemView {
	return itemView{ID: wi.ID, State: wi.State, Tier: wi.Tier, Kind: wi.Kind,
		Layers: strings.Join(wi.Layers, ","), Commit: wi.Commit}
}

// expectView fails the test unless the work item is as wanted.
func expectView(t *testing.T, wi WorkItem, want itemView) {
	t.Helper()
	if got := view(wi); got != want {
		t.Fatalf("the work item is %+v, want %+v", got, want)
	}
}

// proposalEvents returns the data of the events of the type of a work item.
func proposalEvents(t *testing.T, o *Orchestrator, id, eventType string) []map[string]any {
	t.Helper()
	events, err := o.Audit.Query(audit.Filter{WorkItem: id, Types: []string{eventType}})
	must(t, err)
	data := []map[string]any{}
	for _, event := range events {
		data = append(data, event.Data)
	}
	return data
}

func TestAPushOfAProposalOpensAPullRequestWithTheAuthor(t *testing.T) {
	o := proposalOrchestrator(t)
	pushTo(t, o, "propose/replicas", map[string]string{appVars: "api_replicas = 2\n"})
	proposal, err := receive(t, o, "propose/replicas", carol, false)
	must(t, err)
	expectLine(t, proposal.Messages, "Proposed as work item "+proposal.WorkItem)
	pr, err := o.Forge.Pull(proposal.PR)
	must(t, err)
	want := forge.PullRequest{Author: "carol", Title: "Run two replicas",
		WorkItem: proposal.WorkItem, Branch: "propose/replicas"}
	if got := (forge.PullRequest{Author: pr.Author, Title: pr.Title, WorkItem: pr.WorkItem,
		Branch: pr.Branch}); got != want {
		t.Fatalf("the pull request is %+v, want %+v", got, want)
	}
}

func TestTheWorkItemOfAProposalPlansTheTouchedLayerAndNamesTheAuthor(t *testing.T) {
	o := proposalOrchestrator(t)
	commit := pushTo(t, o, "propose/replicas", map[string]string{appVars: "api_replicas = 2\n"})
	proposal, err := receive(t, o, "propose/replicas", carol, false)
	must(t, err)
	wi := runNext(t, o, proposal)
	expectView(t, wi, itemView{ID: proposal.WorkItem, State: StateAwaitingApproval, Tier: "T2",
		Kind: KindChange, Layers: AppLayer, Commit: commit})
	expectLine(t, []string{wi.Trigger}, "Carol Reyes pushed propose/replicas")
	requests := proposalEvents(t, o, wi.ID, "approval.requested")
	if len(requests) != 1 {
		t.Fatalf("the requests for approval: %+v", requests)
	}
	got := []any{requests[0]["author"], requests[0]["branch"]}
	if !slices.Equal(got, []any{"Carol Reyes", "propose/replicas"}) {
		t.Fatalf("the request for approval names %v", got)
	}
}

func TestTheAuthorMayApproveTheirOwnT2Change(t *testing.T) {
	o := proposalOrchestrator(t)
	wi := proposeAndPlan(t, o, "propose/replicas",
		map[string]string{appVars: "api_replicas = 2\n"})
	author, mayApprove, err := o.ChangeAuthor(wi)
	must(t, err)
	if author != "carol" || !mayApprove {
		t.Fatalf("the author = %q, may approve %v", author, mayApprove)
	}
	wi, err = approve(t, o, wi.ID, "carol")
	must(t, err)
	if wi.State == StateAwaitingApproval {
		t.Fatalf("after the approval of the author the work item is %+v", view(wi))
	}
}

func TestANewPushPlansTheSameWorkItemAgainAndOldApprovalsDoNotCount(t *testing.T) {
	o := proposalOrchestrator(t)
	first := proposeAndPlan(t, o, "propose/replicas",
		map[string]string{appVars: "api_replicas = 2\n"})
	second := pushTo(t, o, "propose/replicas", map[string]string{appVars: "api_replicas = 3\n"})
	proposal, err := receive(t, o, "propose/replicas", carol, false)
	must(t, err)
	expectLine(t, proposal.Messages, first.ID+" plans the new commit")
	// Until the new plan, nobody approves the plan of the first commit.
	_, err = approve(t, o, first.ID, "alice")
	expectErr(t, err, ErrConflict, "newer commit")
	wi := runNext(t, o, proposal)
	expectView(t, wi, itemView{ID: first.ID, State: StateAwaitingApproval, Tier: "T2",
		Kind: KindChange, Layers: AppLayer, Commit: second})
	plans, err := o.Plans(wi.ID, true)
	must(t, err)
	superseded := []bool{}
	for _, plan := range plans {
		superseded = append(superseded, plan.Superseded)
	}
	if !slices.Equal(superseded, []bool{true, false}) {
		t.Fatalf("the plans are superseded: %v; want the old one only", superseded)
	}
	updated := proposalEvents(t, o, wi.ID, "pr.updated")
	if len(updated) != 2 || updated[1]["commit"] != second {
		t.Fatalf("the events pr.updated: %+v", updated)
	}
	wi, err = approve(t, o, wi.ID, "alice")
	must(t, err)
	if wi.State == StateAwaitingApproval {
		t.Fatalf("after the approval of the new plan the work item is %+v", view(wi))
	}
}

func TestANewPushThatTouchesAnotherLayerLeavesNoPlanOfTheOldLayer(t *testing.T) {
	o := proposalOrchestrator(t)
	wi := proposeAndPlan(t, o, "propose/move", map[string]string{appVars: "api_replicas = 2\n"})
	_, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "propose/move",
		Author: "carol", Message: "Change the network instead", Deletes: []string{appVars},
		Files: map[string]string{networkVars: "cidr = 1\n"}})
	must(t, err)
	proposal, err := receive(t, o, "propose/move", carol, false)
	must(t, err)
	wi = runNext(t, o, proposal)
	plans, err := o.Plans(wi.ID, false)
	must(t, err)
	layers := []string{}
	for _, plan := range plans {
		layers = append(layers, plan.Layer)
	}
	if !slices.Equal(layers, []string{"10-network"}) || wi.Tier != "T3" {
		t.Fatalf("the current plans are of %v at tier %s; want only 10-network at T3", layers,
			wi.Tier)
	}
}

func TestAPushWhileTheWorkItemAppliesIsRefusedAndStoresNothing(t *testing.T) {
	o := proposalOrchestrator(t)
	for _, state := range []string{StateApproved, StateScheduled, StateApplying, StateVerifying} {
		branch := "propose/" + strings.ToLower(state)
		wi := proposeAndPlan(t, o, branch, map[string]string{appVars: state + " = 1\n"})
		_, err := o.Transition(wi.ID, state, "test", "test")
		must(t, err)
		stored := false
		_, err = o.ReceiveProposal(BranchPush{Repo: PlatformRepo, Branch: branch,
			Pusher: carol},
			func() error { stored = true; return nil })
		expectErr(t, err, ErrConflict, "Push again")
		if stored {
			t.Errorf("a push while %s is %s was stored", wi.ID, state)
		}
		_, err = o.Transition(wi.ID, StateDone, "test", "test")
		must(t, err)
	}
}

// recordApproval stores an approval of the person of the current commit and plans, as if a
// decision had passed.
func recordApproval(t *testing.T, o *Orchestrator, wi WorkItem, approver string) {
	t.Helper()
	plans, err := o.Plans(wi.ID, false)
	must(t, err)
	_, err = o.DB.Exec(`INSERT INTO approvals (work_item, approver, decision, comment,
		commit_sha, plan_hashes, at) VALUES ($1, $2, 'approve', '', $3, $4, 'now')`, wi.ID,
		approver, wi.Commit, mustJSON(t, planHashes(plans)))
	must(t, err)
}

// expectApprovers fails the test unless the approvers that count are want.
func expectApprovers(t *testing.T, o *Orchestrator, wi WorkItem, want ...string) {
	t.Helper()
	approvers, err := o.ValidApprovers(wi)
	must(t, err)
	if !slices.Equal(approvers, want) {
		t.Fatalf("the approvers that count = %v, want %v", approvers, want)
	}
}

func TestTheAuthorDoesNotApproveTheirOwnT3ChangeUnlessOnePersonApprovesAlone(t *testing.T) {
	o := proposalOrchestrator(t)
	wi := proposeAndPlan(t, o, "propose/network", map[string]string{networkVars: "cidr = 1\n"})
	expectView(t, wi, itemView{ID: wi.ID, State: StateAwaitingApproval, Tier: "T3",
		Kind: KindChange, Layers: "10-network", Commit: wi.Commit})
	_, err := approve(t, o, wi.ID, "carol")
	expectErr(t, err, ErrForbidden, "carol proposed "+wi.ID)
	// An approval of the author that is in the records does not count either.
	recordApproval(t, o, wi, "carol")
	expectApprovers(t, o, wi)
	wi, err = approve(t, o, wi.ID, "alice")
	must(t, err)
	expectView(t, wi, itemView{ID: wi.ID, State: StateAwaitingApproval, Tier: "T3",
		Kind: KindChange, Layers: "10-network", Commit: wi.Commit})
	setSettings(t, o, `{"t3_approvers": 1}`)
	author, mayApprove, err := o.ChangeAuthor(wi)
	must(t, err)
	if author != "carol" || !mayApprove {
		t.Fatalf("with one approver alone, the author = %q, may approve %v", author, mayApprove)
	}
	expectApprovers(t, o, wi, "carol", "alice")
}

// commitToMain commits a file on main, as the merge of another change does.
func commitToMain(t *testing.T, o *Orchestrator, path, content string) string {
	t.Helper()
	commit, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Change " + path, Files: map[string]string{path: content}})
	must(t, err)
	return commit
}

// expectOutcome fails the test unless the last change of state of the work item went to
// the state, by the actor, with the text in its reason.
func expectOutcome(t *testing.T, o *Orchestrator, wi WorkItem, state, by, text string) {
	t.Helper()
	outcome, err := o.Outcome(wi)
	must(t, err)
	if outcome.State != state || outcome.By != by {
		t.Fatalf("the outcome is %+v, want %s by %s", outcome, state, by)
	}
	expectLine(t, []string{outcome.Reason}, text)
}

func TestAConflictWithMainAsksTheAuthorToRebase(t *testing.T) {
	o := proposalOrchestrator(t)
	pushTo(t, o, "propose/readme", map[string]string{"README.md": "Platform of the branch\n"})
	commitToMain(t, o, "README.md", "Platform of main\n")
	proposal, err := receive(t, o, "propose/readme", carol, false)
	must(t, err)
	expectLine(t, proposal.Messages, "conflicts with main in README.md")
	expectLine(t, proposal.Messages, "git rebase origin/main")
	wi := runNext(t, o, proposal)
	expectOutcome(t, o, wi, StateChangesRequested, "forge",
		"git push --force-with-lease origin HEAD:propose/readme")
}

func TestABranchThatStartedFromAnOlderMainIsPlannedWithMain(t *testing.T) {
	o := proposalOrchestrator(t)
	pushTo(t, o, "propose/replicas", map[string]string{appVars: "api_replicas = 2\n"})
	main := commitToMain(t, o, "NOTES.md", "merged after the branch started\n")
	proposal, err := receive(t, o, "propose/replicas", carol, false)
	must(t, err)
	wi := runNext(t, o, proposal)
	head, err := o.Forge.Head(PlatformRepo, "propose/replicas")
	must(t, err)
	expectView(t, wi, itemView{ID: proposal.WorkItem, State: StateAwaitingApproval, Tier: "T2",
		Kind: KindChange, Layers: AppLayer, Commit: head})
	if wi.BaseCommit != main {
		t.Fatalf("the work item has the base %s, want main at %s", wi.BaseCommit, main)
	}
	paths, err := o.Forge.ChangedPaths(PlatformRepo, wi.BaseCommit, wi.Commit)
	must(t, err)
	if !slices.Equal(paths, []string{appVars}) {
		t.Fatalf("the diff of the pull request has %v, want only the change", paths)
	}
}

func TestRemovingTheBranchWithdrawsTheWaitingWorkItem(t *testing.T) {
	o := proposalOrchestrator(t)
	wi := proposeAndPlan(t, o, "propose/replicas",
		map[string]string{appVars: "api_replicas = 2\n"})
	proposal, err := receive(t, o, "propose/replicas", carol, true)
	must(t, err)
	expectLine(t, proposal.Messages, wi.ID+" is withdrawn")
	pr, err := o.Forge.Pull(wi.PRID)
	must(t, err)
	if pr.State != "closed" {
		t.Fatalf("the pull request is %s", pr.State)
	}
	expectOutcome(t, o, runNext(t, o, proposal), StateRejected, "carol", "withdrawn")
	// A branch with no open pull request is just removed.
	again, err := receive(t, o, "propose/replicas", carol, true)
	must(t, err)
	if again.WorkItem != "" || again.Next != nil {
		t.Fatalf("the removal of a branch with no pull request: %+v", again)
	}
}

func TestAPushAfterTheWorkItemFailedRunsItAgainAsANewOne(t *testing.T) {
	o := proposalOrchestrator(t)
	failed := proposeAndPlan(t, o, "propose/replicas",
		map[string]string{appVars: "api_replicas = 2\n"})
	_, err := o.Transition(failed.ID, StateFailed, "runner", "the apply failed")
	must(t, err)
	pushTo(t, o, "propose/replicas", map[string]string{appVars: "api_replicas = 3\n"})
	proposal, err := receive(t, o, "propose/replicas", carol, false)
	must(t, err)
	expectLine(t, proposal.Messages, failed.ID+" ended Failed")
	wi := runNext(t, o, proposal)
	if got := []string{wi.RetryOf, wi.State}; !slices.Equal(got,
		[]string{failed.ID, StateAwaitingApproval}) || wi.PRID != failed.PRID {
		t.Fatalf("the new work item: %+v", view(wi))
	}
	check, err := o.CheckRunAgain(failed)
	must(t, err)
	if check.Possible {
		t.Fatalf("the failed work item can still run again: %+v", check)
	}
}

// staleApplies run the jobs as outputRunners do, except that each apply finds a stale plan:
// the state of its layer changed since the plan.
type staleApplies struct{ outputRunners }

func (r *staleApplies) Run(ctx context.Context, job jobspec.Job) (jobspec.Result, error) {
	if job.Spec.Kind == jobspec.KindApply {
		return jobspec.Result{}, fmt.Errorf("%w: the state has a new serial", jobspec.ErrStalePlan)
	}
	return r.outputRunners.Run(ctx, job)
}

func TestAConflictWithMainAtTheApplyAsksTheAuthorToRebase(t *testing.T) {
	o := proposalOrchestrator(t)
	wi := proposeAndPlan(t, o, "propose/replicas",
		map[string]string{appVars: "api_replicas = 2\n"})
	// An update of the platform code merges a change of the same line while the change waits.
	commitToMain(t, o, appVars, "api_replicas = 5\n")
	o.Runners = &staleApplies{}
	_, err := approve(t, o, wi.ID, "alice")
	must(t, err)
	o.WaitForApplies()
	wi, err = o.Get(wi.ID)
	must(t, err)
	expectOutcome(t, o, wi, StateChangesRequested, "forge",
		"git rebase origin/main; git push --force-with-lease origin HEAD:propose/replicas")
}

// heldPlans run the jobs as outputRunners do, except that the first plan waits until the
// test releases it.
type heldPlans struct {
	outputRunners
	started, release chan struct{}
	once             sync.Once
}

func (h *heldPlans) Run(ctx context.Context, job jobspec.Job) (jobspec.Result, error) {
	if job.Spec.Kind == jobspec.KindPlan {
		h.once.Do(func() {
			close(h.started)
			<-h.release
		})
	}
	return h.outputRunners.Run(ctx, job)
}

// nextInBackground runs the work that follows a push in a goroutine and returns its end.
func nextInBackground(proposal Proposal) chan error {
	done := make(chan error, 1)
	go func() { done <- proposal.Next(context.Background()) }()
	return done
}

func TestAPushDuringThePlanOfTheFirstPushPlansTheNewCommit(t *testing.T) {
	o := proposalOrchestrator(t)
	held := &heldPlans{started: make(chan struct{}), release: make(chan struct{})}
	o.Runners = held
	pushTo(t, o, "propose/replicas", map[string]string{appVars: "api_replicas = 2\n"})
	first, err := receive(t, o, "propose/replicas", carol, false)
	must(t, err)
	firstDone := nextInBackground(first)
	<-held.started
	second := pushTo(t, o, "propose/replicas", map[string]string{appVars: "api_replicas = 3\n"})
	again, err := receive(t, o, "propose/replicas", carol, false)
	must(t, err)
	if again.WorkItem != first.WorkItem {
		t.Fatalf("the second push opened %s, want %s planned again", again.WorkItem,
			first.WorkItem)
	}
	secondDone := nextInBackground(again)
	close(held.release)
	must(t, <-firstDone)
	must(t, <-secondDone)
	wi, err := o.Get(first.WorkItem)
	must(t, err)
	expectView(t, wi, itemView{ID: first.WorkItem, State: StateAwaitingApproval, Tier: "T2",
		Kind: KindChange, Layers: AppLayer, Commit: second})
	_, err = approve(t, o, wi.ID, "alice")
	must(t, err)
}

func TestOnlyABranchWithANameAfterTheProposalPrefixIsAProposal(t *testing.T) {
	for branch, want := range map[string]bool{"propose/replicas": true, "propose/a/b": true,
		"propose/": false, "propose": false, "main": false, "rollback/WI-0001": false,
		"human/propose/x": false} {
		if got := IsProposal(branch); got != want {
			t.Errorf("IsProposal(%q) = %v, want %v", branch, got, want)
		}
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
