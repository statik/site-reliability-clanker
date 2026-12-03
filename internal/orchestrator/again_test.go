package orchestrator

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// applyFailsOnce answers as outputRunners do, except that the first apply fails.
type applyFailsOnce struct {
	outputRunners
	once   sync.Mutex
	failed bool
}

func (r *applyFailsOnce) Run(ctx context.Context, job jobspec.Job) (jobspec.Result, error) {
	if job.Spec.Kind == jobspec.KindApply {
		r.once.Lock()
		first := !r.failed
		r.failed = true
		r.once.Unlock()
		if first {
			return jobspec.Result{}, errors.New("the apply of " + job.Spec.Layer + " failed")
		}
	}
	return r.outputRunners.Run(ctx, job)
}

var carol = User{Name: "carol", Display: "Carol Reyes", Role: "admin"}

// addPeople adds the approvers alice and bob and the admin carol.
func addPeople(t *testing.T, o *Orchestrator) {
	t.Helper()
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('bob', 'Bob Okafor', 'approver', 'bob@example.com'),
		('carol', 'Carol Reyes', 'admin', 'carol@example.com')`); err != nil {
		t.Fatal(err)
	}
}

// approveFully approves the work item with alice, then with bob when it still waits.
func approveFully(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	for _, user := range []string{"alice", "bob"} {
		if storedState(t, o, id) != StateAwaitingApproval {
			return
		}
		if _, err := approve(t, o, id, user); err != nil {
			t.Fatal(err)
		}
	}
}

// storeItem stores a work item of the kind in the state, with the layers as JSON.
func storeItem(t *testing.T, o *Orchestrator, id, kind, state, env, layers string) WorkItem {
	t.Helper()
	if _, err := o.DB.Exec(`INSERT INTO work_items (id, title, kind, env, layers, state,
		created_at, updated_at) VALUES ($1, 'Work on '||$1, $2, $3, $4, $5, 'then', 'then')`,
		id, kind, env, layers, state); err != nil {
		t.Fatal(err)
	}
	wi, err := o.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return wi
}

func TestAFailedDeploymentRunsAgainAsANewWorkItemThatNeedsANewApproval(t *testing.T) {
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	o.Runners = &applyFailsOnce{}
	t.Cleanup(o.WaitForApplies)
	addPeople(t, o)
	first, err := planNew(t, o, sandbox.Name, []string{"10-network"})
	if err != nil || first.State != StateAwaitingApproval {
		t.Fatalf("state %s, %v; want %s", first.State, err, StateAwaitingApproval)
	}
	approveFully(t, o, first.ID)
	o.WaitForApplies()
	failed, err := o.Get(first.ID)
	if err != nil || failed.State != StateFailed {
		t.Fatalf("state %s, %v; want the apply to fail", failed.State, err)
	}
	outcome, err := o.Outcome(failed)
	if err != nil || outcome.By != "runner" || outcome.From != StateApplying ||
		!strings.Contains(outcome.Reason, "the apply of 10-network failed") {
		t.Fatalf("outcome = %+v, %v; want the runner and the error of the apply", outcome, err)
	}

	again, err := o.RunAgain(first.ID, carol)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID == first.ID || again.RetryOf != first.ID || again.Kind != first.Kind ||
		again.Env != first.Env || again.Title != first.Title ||
		strings.Join(again.Layers, ",") != "10-network" || again.State != StateDetected {
		t.Fatalf("new work item = %+v, want a copy of %s in state Detected", again, first.ID)
	}
	if again.Trigger != "Run again of "+first.ID+" by Carol Reyes" {
		t.Errorf("trigger = %q", again.Trigger)
	}
	if unchanged, err := o.Get(first.ID); err != nil || unchanged.State != StateFailed ||
		unchanged.UpdatedAt != failed.UpdatedAt {
		t.Errorf("the failed work item changed: %+v, %v", unchanged, err)
	}
	if links, err := o.Links(first.ID); err != nil || links.RetriedBy != again.ID {
		t.Errorf("links of %s = %+v, %v; want %s", first.ID, links, err, again.ID)
	}
	recorded := eventsOf(t, o, first.ID)["workitem.run_again"]
	if len(recorded) != 1 || recorded[0].Data["run_again_as"] != again.ID ||
		recorded[0].Actor != "carol" {
		t.Errorf("run_again events of %s = %+v", first.ID, recorded)
	}
	created := eventsOf(t, o, again.ID)["workitem.created"]
	if len(created) != 1 || created[0].Data["retry_of"] != first.ID {
		t.Errorf("created events of %s = %+v, want retry_of %s", again.ID, created, first.ID)
	}

	planned, err := o.PlanWorkItem(context.Background(), again.ID)
	if err != nil || planned.State != StateAwaitingApproval {
		t.Fatalf("state %s, %v; want a new request for approval", planned.State, err)
	}
	// The old approvals cover the same commit and the same plan hash. They must not count.
	old, err := o.Approvals(first.ID)
	if err != nil || len(old) == 0 {
		t.Fatalf("approvals of %s = %+v, %v", first.ID, old, err)
	}
	plans, err := o.Plans(again.ID, false)
	if err != nil || old[0].Commit != planned.Commit ||
		!maps.Equal(old[0].PlanHashes, planHashes(plans)) {
		t.Fatalf("the test needs the same commit and plans: %+v and %+v, %v", old[0], plans,
			err)
	}
	if valid, err := o.ValidApprovers(planned); err != nil || len(valid) != 0 {
		t.Errorf("valid approvers of %s = %v, %v; want none", again.ID, valid, err)
	}

	if _, err := o.RunAgain(first.ID, carol); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "already runs again as "+again.ID) {
		t.Errorf("a second run again of %s: %v, want a refusal that names %s", first.ID, err,
			again.ID)
	}
	if _, err := o.RunAgain(again.ID, carol); !errors.Is(err, ErrConflict) {
		t.Errorf("run again of %s, which waits for approval: %v, want a refusal", again.ID, err)
	}
}

func TestAWorkItemRunsAgainOnlyWhenNoOpenWorkChangesOneOfItsLayers(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv, "other": {Name: "other", Cloud: "local"}}
	storeItem(t, o, "WI-0001", KindBlankSlate, StateFailed, "local", `["30-data","40-platform"]`)
	storeItem(t, o, "WI-0002", "app-upgrade", StateAwaitingApproval, "local", `["50-app"]`)
	storeItem(t, o, "WI-0003", "drift", StateApplying, "other", `["30-data"]`)
	storeItem(t, o, "WI-0004", "drift", StateDetected, "local", `["40-platform"]`)
	storeItem(t, o, "WI-0005", "drift", StateFailed, "local", `["30-data"]`)

	failed, err := o.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	check, err := o.CheckRunAgain(failed)
	if err != nil || check.Possible || check.Blocker != "WI-0004" ||
		!strings.Contains(check.Reason, "changes layer 40-platform of local") {
		t.Fatalf("check = %+v, %v; want WI-0004 to block it", check, err)
	}
	if _, err := o.RunAgain("WI-0001", carol); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "WI-0004") {
		t.Fatalf("run again: %v, want a refusal that names WI-0004", err)
	}
	if items, err := o.List(); err != nil || len(items) != 5 {
		t.Fatalf("%d work items, %v; a refusal must create none", len(items), err)
	}
	if _, err := o.Transition("WI-0004", StateRejected, "alice", "not now"); err != nil {
		t.Fatal(err)
	}
	again, err := o.RunAgain("WI-0001", carol)
	if err != nil || again.ID != "WI-0006" {
		t.Fatalf("run again after WI-0004 ended: %+v, %v", again, err)
	}
	// The new work item is open now and changes 30-data, so WI-0005 must wait for it.
	if _, err := o.RunAgain("WI-0005", carol); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "WI-0006") {
		t.Errorf("run again of WI-0005: %v, want a refusal that names WI-0006", err)
	}
}

// A stopped deployment of layers runs again. A run of a runbook runs again only with the
// record of its inputs (see runbookrun_test.go), and other work without layers never does.
func TestOnlyAStoppedDeploymentOfLayersOrRunOfARunbookRunsAgain(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv}
	cases := []struct {
		id, kind, state, layers string
		possible                bool
		cause                   error
		reason                  string
	}{
		{"WI-0001", "runbook:paperboat/db-backup", StateFailed, `[]`, false, ErrConflict,
			"no record of the inputs"},
		{"WI-0002", KindBlankSlate, StateDone, `["10-network"]`, false, ErrConflict, "state Done"},
		{"WI-0003", KindBlankSlate, StateRolledBack, `["20-cluster"]`, false, ErrConflict,
			"state RolledBack"},
		{"WI-0004", "drift", StateChangesRequested, `["30-data"]`, true, nil, ""},
		{"WI-0005", KindBlankSlate, StateFailed, `["40-platform"]`, true, nil, ""},
		{"WI-0006", KindDebugSession, StateFailed, `[]`, false, ErrInvalid, "changes no layer"},
	}
	for _, c := range cases {
		wi := storeItem(t, o, c.id, c.kind, c.state, "local", c.layers)
		check, err := o.CheckRunAgain(wi)
		if err != nil || check.Possible != c.possible || !strings.Contains(check.Reason, c.reason) {
			t.Errorf("%s (%s, %s): %+v, %v", c.id, c.kind, c.state, check, err)
		}
		if c.possible {
			continue
		}
		if _, err := o.RunAgain(c.id, carol); !errors.Is(err, c.cause) {
			t.Errorf("run again of %s: %v, want %v", c.id, err, c.cause)
		}
	}
}

func TestAWorkItemThatFailedInTheVerificationDoesNotRunAgain(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv}
	storeItem(t, o, "WI-0001", KindBlankSlate, StateVerifying, "local", `["50-app"]`)
	failed, err := o.Transition("WI-0001", StateFailed, "verifier", "the health check failed")
	if err != nil {
		t.Fatal(err)
	}
	check, err := o.CheckRunAgain(failed)
	if err != nil || check.Possible || !strings.Contains(check.Reason, "debug session") {
		t.Errorf("check = %+v, %v; want a refusal that points to a debug session", check, err)
	}
}

// pullOn commits the files on a new branch of the platform repository and opens a pull
// request for it.
func pullOn(t *testing.T, o *Orchestrator, branch string, files map[string]string) forge.PullRequest {
	t.Helper()
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: branch,
		Base: "main", Author: "clanker-author", Message: "Change " + branch,
		Files: files}); err != nil {
		t.Fatal(err)
	}
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: PlatformRepo, Branch: branch,
		Title: "Change " + branch, Author: "clanker-author"}, o.now())
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

// failedChange attaches the pull request to a new work item and fails it in its apply.
func failedChange(t *testing.T, o *Orchestrator, pr forge.PullRequest) WorkItem {
	t.Helper()
	wi, err := o.Create(NewWorkItem{Title: pr.Title, Kind: "app-upgrade", Env: "local",
		Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.AttachPull(wi.ID, pr.ID, "test"); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{StateApplying, StateFailed} {
		if wi, err = o.Transition(wi.ID, state, "runner", "the apply failed"); err != nil {
			t.Fatal(err)
		}
	}
	return wi
}

func TestAChangeRunsAgainWithItsOpenPullRequestBroughtUpToDate(t *testing.T) {
	o, _ := cloudOrchestrator(t, localEnv, nil)
	open := failedChange(t, o, pullOn(t, o, "upgrade",
		map[string]string{"platform/stacks/local/50-app/terraform.tfvars": "version = \"2\"\n"}))
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Another change", Files: map[string]string{
			"NOTES.md": "Another change merged after the pull request\n"}}); err != nil {
		t.Fatal(err)
	}
	main, err := o.Forge.Head(PlatformRepo, "main")
	if err != nil {
		t.Fatal(err)
	}
	again, err := o.RunAgain(open.ID, carol)
	if err != nil {
		t.Fatal(err)
	}
	if again.PRID != open.PRID || again.State != StateDrafting || again.RetryOf != open.ID ||
		strings.Join(again.Layers, ",") != "50-app" {
		t.Fatalf("new work item = %+v, want the pull request of %s attached", again, open.ID)
	}
	if again.BaseCommit != main || again.Commit == open.Commit {
		t.Errorf("new work item has base %s and commit %s; want base %s and a new commit",
			again.BaseCommit, again.Commit, main)
	}
	if pr, err := o.Forge.Pull(open.PRID); err != nil || pr.WorkItem != again.ID {
		t.Errorf("the pull request belongs to %q, %v; want %s", pr.WorkItem, err, again.ID)
	}

	closed := failedChange(t, o, pullOn(t, o, "closed",
		map[string]string{"platform/stacks/local/40-platform/terraform.tfvars": "a = 1\n"}))
	if err := o.Forge.ClosePull(closed.PRID); err != nil {
		t.Fatal(err)
	}
	check, err := o.CheckRunAgain(closed)
	if err != nil || check.Possible || !strings.Contains(check.Reason, "is closed") {
		t.Errorf("check = %+v, %v; want a refusal for the closed pull request", check, err)
	}
}

func TestARunAgainWhoseBranchConflictsKeepsThePullRequest(t *testing.T) {
	o, _ := cloudOrchestrator(t, localEnv, nil)
	path := "platform/stacks/local/50-app/terraform.tfvars"
	old := failedChange(t, o, pullOn(t, o, "upgrade", map[string]string{path: "version = \"2\"\n"}))
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Another version",
		Files: map[string]string{path: "version = \"3\"\n"}}); err != nil {
		t.Fatal(err)
	}
	// Each run again fails to bring the branch up to date, and must keep the pull request:
	// without it, the next run again would plan main and find nothing to change.
	for range 2 {
		again, err := o.RunAgain(old.ID, carol)
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := o.Outcome(again)
		if err != nil || again.State != StateFailed || again.PRID != old.PRID ||
			outcome.By != "forge" {
			t.Fatalf("run again of %s = %+v, outcome %+v, %v; want Failed by the forge with "+
				"pull request #%d", old.ID, again, outcome, err, old.PRID)
		}
		check, err := o.CheckRunAgain(again)
		if err != nil || !check.Possible {
			t.Fatalf("check of %s = %+v, %v; want it to run again", again.ID, check, err)
		}
		old = again
	}
}

func TestStartWorkRefusesWhileOpenWorkChangesTheSameLayers(t *testing.T) {
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv}
	start := NewWorkItem{Title: "Blank slate", Kind: KindBlankSlate, Env: "local",
		Layers: Layers, Trigger: "test", Actor: "carol"}
	first, err := o.StartWork(start)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartWork(start); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), first.ID) {
		t.Fatalf("a second start: %v, want a refusal that names %s", err, first.ID)
	}
	if _, err := o.Transition(first.ID, StateFailed, "runner", "the plan failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartWork(start); err != nil {
		t.Errorf("a start after %s failed: %v", first.ID, err)
	}
}

func TestAFirstDeploymentStartsOnlyWithNoOpenWorkAndNoApplication(t *testing.T) {
	o, _ := cloudOrchestrator(t, localEnv, nil)
	blocker := func() string {
		t.Helper()
		items, err := o.List()
		if err != nil {
			t.Fatal(err)
		}
		text, err := o.StartBlocker("local", items)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if got := blocker(); got != "" {
		t.Fatalf("blocker of an empty environment = %q, want none", got)
	}
	// Work that stopped, and work that changes no layer, does not block.
	storeItem(t, o, "WI-0001", KindBlankSlate, StateChangesRequested, "local", `["10-network"]`)
	storeItem(t, o, "WI-0002", "incident", StateDrafting, "local", `[]`)
	if got := blocker(); got != "" {
		t.Errorf("blocker = %q, want none", got)
	}
	storeItem(t, o, "WI-0003", "drift", StateAwaitingApproval, "local", `["30-data"]`)
	if got := blocker(); !strings.HasPrefix(got, "WI-0003 is open") {
		t.Errorf("blocker = %q, want WI-0003", got)
	}
	if _, err := o.Transition("WI-0003", StateRejected, "alice", "not now"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(o.DB, "local", o.App.Layer, map[string]any{"url": "x"},
		"then"); err != nil {
		t.Fatal(err)
	}
	if got := blocker(); got != "layer "+o.App.Layer+" of local is applied" {
		t.Errorf("blocker = %q, want the applied application layer", got)
	}
}

func TestAFailedBlankSlateDoesNotRunAgainOnceTheEnvironmentIsDeployed(t *testing.T) {
	o, _ := cloudOrchestrator(t, localEnv, nil)
	blankSlate := storeItem(t, o, "WI-0001", KindBlankSlate, StateFailed, "local",
		`["10-network","50-app"]`)
	drift := storeItem(t, o, "WI-0002", "drift", StateFailed, "local", `["50-app"]`)
	if check, err := o.CheckRunAgain(blankSlate); err != nil || !check.Possible {
		t.Fatalf("check before the deployment = %+v, %v; want possible", check, err)
	}
	// Another work item deployed the environment since.
	if err := store.SetLayerOutputs(o.DB, "local", o.App.Layer, map[string]any{"url": "x"},
		"then"); err != nil {
		t.Fatal(err)
	}
	check, err := o.CheckRunAgain(blankSlate)
	if err != nil || check.Possible || !strings.Contains(check.Reason, "would change nothing") {
		t.Errorf("check of the blank slate = %+v, %v; want a refusal", check, err)
	}
	if check, err := o.CheckRunAgain(drift); err != nil || !check.Possible {
		t.Errorf("check of the drift = %+v, %v; want possible", check, err)
	}
}

func TestAPullRequestThatTouchesNoLayerFailsTheWorkItem(t *testing.T) {
	o, _ := cloudOrchestrator(t, localEnv, nil)
	pr := pullOn(t, o, "docs", map[string]string{"NOTES.md": "Only notes\n"})
	wi, err := o.Create(NewWorkItem{Title: pr.Title, Kind: "change", Env: "local",
		Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.AttachPull(wi.ID, pr.ID, "test"); err == nil ||
		!strings.Contains(err.Error(), "touches no layer") {
		t.Fatalf("attach: %v, want the reason", err)
	}
	failed, err := o.Get(wi.ID)
	if err != nil || failed.State != StateFailed {
		t.Fatalf("state %s, %v; want Failed, not a wait in Detected", failed.State, err)
	}
	if outcome, err := o.Outcome(failed); err != nil || outcome.By != "orchestrator" ||
		!strings.Contains(outcome.Reason, "touches no layer") {
		t.Errorf("outcome = %+v, %v", outcome, err)
	}
}

func TestAPlanThatFindsNoCommitFailsTheWorkItem(t *testing.T) {
	// This forge has no platform repository, so there is no commit to plan.
	o := approvalOrchestrator(t, noSettingsFile)
	o.Envs = map[string]EnvConfig{"local": localEnv}
	wi, err := o.Create(NewWorkItem{Title: "Blank slate", Kind: KindBlankSlate, Env: "local",
		Layers: []string{"10-network"}, Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.PlanWorkItem(context.Background(), wi.ID); err == nil {
		t.Fatal("plan without a commit: no error")
	}
	failed, err := o.Get(wi.ID)
	if err != nil || failed.State != StateFailed {
		t.Fatalf("state %s, %v; want Failed, not a wait in Detected", failed.State, err)
	}
	if outcome, err := o.Outcome(failed); err != nil || outcome.By != "forge" ||
		!strings.Contains(outcome.Reason, "find the commit to plan") {
		t.Errorf("outcome = %+v, %v", outcome, err)
	}
}
