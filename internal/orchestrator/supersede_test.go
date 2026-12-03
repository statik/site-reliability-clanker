package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
)

var allLayers = []string{"10-network", "20-cluster", "30-data", "40-platform", "50-app"}

// step is one change of state of a stored work item, and who made it.
type step struct{ state, by string }

var (
	// failedInVerification is the path of a work item that applied its layers and failed in
	// its verification.
	failedInVerification = []step{{StateApplying, "orchestrator"},
		{StateVerifying, "orchestrator"}, {StateFailed, verifierActor}}
	// inVerification is the path of a work item that applied its layers and verifies now.
	inVerification = []step{{StateApplying, "orchestrator"}, {StateVerifying, "orchestrator"}}
	// failedInApply is the path of a work item whose apply failed.
	failedInApply = []step{{StateApplying, "orchestrator"}, {StateFailed, "runner"}}
)

// storeHistory stores a work item of the kind and environment with the layers, a successful
// apply job for each layer in applied, and the changes of state of the path.
func storeHistory(t *testing.T, o *Orchestrator, id, kind, env string, layers,
	applied []string, path []step) WorkItem {
	t.Helper()
	raw, err := json.Marshal(layers)
	if err != nil {
		t.Fatal(err)
	}
	wi := storeItem(t, o, id, kind, StateDetected, env, string(raw))
	for _, layer := range applied {
		if _, err := o.DB.Exec(`INSERT INTO jobs (work_item, layer, kind, status, started_at)
			VALUES ($1, $2, 'apply', 'succeeded', 'then')`, id, layer); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range path {
		if wi, err = o.Transition(id, change.state, change.by, "test"); err != nil {
			t.Fatal(err)
		}
	}
	return wi
}

func supersedeOrchestrator(t *testing.T) *Orchestrator {
	t.Helper()
	o, _ := runbookOrchestrator(t, nil)
	o.Envs["other"] = EnvConfig{Name: "other", Cloud: "local"}
	return o
}

func states(t *testing.T, o *Orchestrator, ids ...string) string {
	t.Helper()
	got := []string{}
	for _, id := range ids {
		got = append(got, id+" "+storedState(t, o, id))
	}
	return strings.Join(got, ", ")
}

// The case of the live run: a blank slate applied every layer and failed in its verification;
// a later update of one layer ended Done after its verification.
func TestALaterVerifiedUpdateOfOneLayerSupersedesAFailedBlankSlate(t *testing.T) {
	o := supersedeOrchestrator(t)
	storeHistory(t, o, "WI-0001", KindBlankSlate, "local", allLayers, allLayers,
		failedInVerification)
	later := storeHistory(t, o, "WI-0002", KindPlatformUpdate, "local",
		[]string{"40-platform"}, []string{"40-platform"}, inVerification)
	if err := o.verified(context.Background(), &later); err != nil {
		t.Fatal(err)
	}
	if got := states(t, o, "WI-0001", "WI-0002"); got != "WI-0001 Superseded, WI-0002 Done" {
		t.Fatalf("states %s", got)
	}
	failed, err := o.Get("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := o.Outcome(failed)
	want := "WI-0002 ended Done: its verification checked the whole environment after it " +
		"applied 40-platform"
	if err != nil || outcome.Reason != want || outcome.By != "orchestrator" ||
		outcome.From != StateFailed {
		t.Errorf("outcome = %+v, %v; want the reason %q", outcome, err, want)
	}
	superseded := eventsOf(t, o, "WI-0001")["workitem.superseded"]
	if len(superseded) != 1 || superseded[0].Data["superseded_by"] != "WI-0002" {
		t.Errorf("workitem.superseded = %+v, want one that names WI-0002", superseded)
	}
	if links, err := o.Links("WI-0001"); err != nil || links.SupersededBy != "WI-0002" {
		t.Errorf("links = %+v, %v; want superseded_by WI-0002", links, err)
	}
	again, err := o.CheckRunAgain(failed)
	if err != nil || again.Possible {
		t.Errorf("run again of a superseded work item = %+v, %v", again, err)
	}
	if verify, err := o.CheckVerifyAgain(failed); err != nil || verify.Possible {
		t.Errorf("verify again of a superseded work item = %+v, %v", verify, err)
	}
}

// Only a failure of the same environment, with layers, from before the later work item, and
// whose layers that it did not apply the later work item applied, is superseded.
func TestALaterVerifiedWorkItemSupersedesOnlyTheFailuresThatItCovers(t *testing.T) {
	o := supersedeOrchestrator(t)
	platform := []string{"40-platform"}
	storeHistory(t, o, "WI-0001", "change", "other", platform, platform, failedInVerification)
	storeHistory(t, o, "WI-0002", "change", "local", []string{"30-data", "40-platform",
		"50-app"}, nil, failedInApply)
	storeHistory(t, o, "WI-0003", KindIncident, "local", nil, nil,
		[]step{{StateDrafting, "detector"}, {StateFailed, "investigator"}})
	storeHistory(t, o, "WI-0004", "change", "local", []string{"30-data"}, []string{"30-data"},
		failedInVerification)
	storeHistory(t, o, "WI-0005", "change", "local", []string{"40-platform", "50-app"},
		[]string{"40-platform"}, failedInApply)
	storeHistory(t, o, "WI-0006", "change", "local", []string{"40-platform", "50-app"},
		[]string{"40-platform", "50-app"}, failedInVerification)
	later := storeHistory(t, o, "WI-0007", KindPlatformUpdate, "local",
		[]string{"40-platform", "50-app"}, platform, inVerification)
	storeHistory(t, o, "WI-0008", "change", "local", platform, platform, failedInVerification)
	if err := o.verified(context.Background(), &later); err != nil {
		t.Fatal(err)
	}
	// WI-0001: another environment. WI-0002: 30-data was not applied. WI-0003: no layer.
	// WI-0004: no shared layer. WI-0008: after the later work item.
	want := "WI-0001 Failed, WI-0002 Failed, WI-0003 Failed, WI-0004 Failed, " +
		"WI-0005 Superseded, WI-0006 Superseded, WI-0007 Done, WI-0008 Failed"
	if got := states(t, o, "WI-0001", "WI-0002", "WI-0003", "WI-0004", "WI-0005", "WI-0006",
		"WI-0007", "WI-0008"); got != want {
		t.Errorf("states\n%s\nwant\n%s", got, want)
	}
}

// At start, a failure is superseded by a work item that ended Done after its verification
// later, and not by one that is not Done, that ended Done without an apply, or that ended
// Done before the failure.
func TestTheStartSupersedesTheFailuresOfEarlierRuns(t *testing.T) {
	o := supersedeOrchestrator(t)
	platform := []string{"40-platform"}
	storeHistory(t, o, "WI-0001", KindBlankSlate, "local", allLayers, allLayers,
		failedInVerification)
	storeHistory(t, o, "WI-0002", "change", "other", platform, platform, failedInVerification)
	storeHistory(t, o, "WI-0003", "change", "other", platform, nil, []step{
		{StatePlanned, "orchestrator"}, {StateDone, "orchestrator"}})
	storeHistory(t, o, "WI-0004", "change", "other", platform, platform, append(inVerification,
		step{StateFailed, verifierActor}))
	late := storeHistory(t, o, "WI-0005", "change", "local", platform, platform,
		inVerification)
	storeHistory(t, o, "WI-0006", KindPlatformUpdate, "local", platform, platform,
		append(inVerification, step{StateDone, "orchestrator"}))
	// WI-0005 came before WI-0006 and failed after WI-0006 ended Done.
	if _, err := o.Transition(late.ID, StateFailed, verifierActor, "test"); err != nil {
		t.Fatal(err)
	}
	marked, err := o.SupersedeFailures()
	if err != nil || strings.Join(marked, ",") != "WI-0001" {
		t.Fatalf("marked %v, %v; want WI-0001", marked, err)
	}
	want := "WI-0001 Superseded, WI-0002 Failed, WI-0005 Failed"
	if got := states(t, o, "WI-0001", "WI-0002", "WI-0005"); got != want {
		t.Errorf("states %s, want %s", got, want)
	}
	if again, err := o.SupersedeFailures(); err != nil || len(again) != 0 {
		t.Errorf("a second start marked %v, %v; want nothing", again, err)
	}
}

// Through the pipeline: a deployment whose apply failed runs again, and the run again that
// ends Done after its verification supersedes it.
func TestARunAgainThatEndsDoneSupersedesTheFailedWorkItem(t *testing.T) {
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	o.Runners = &applyFailsOnce{}
	t.Cleanup(o.WaitForApplies)
	addPeople(t, o)
	first, err := planNew(t, o, sandbox.Name, []string{"10-network"})
	if err != nil {
		t.Fatal(err)
	}
	approveFully(t, o, first.ID)
	o.WaitForApplies()
	if state := storedState(t, o, first.ID); state != StateFailed {
		t.Fatalf("the first apply ended %s, want Failed", state)
	}
	again, err := o.RunAgain(first.ID, carol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.PlanWorkItem(context.Background(), again.ID); err != nil {
		t.Fatal(err)
	}
	approveFully(t, o, again.ID)
	o.WaitForApplies()
	want := first.ID + " Superseded, " + again.ID + " Done"
	if got := states(t, o, first.ID, again.ID); got != want {
		t.Fatalf("states %s, want %s", got, want)
	}
	links, err := o.Links(first.ID)
	if err != nil || links.SupersededBy != again.ID || links.RetriedBy != again.ID {
		t.Errorf("links = %+v, %v; want %s", links, err, again.ID)
	}
}

// updateOrchestrator has the environment on AWS with layers 00-bootstrap and 10-network
// applied, the approvers, and runners whose plans change an output. It also returns the
// runners of releaseOrchestrator, whose plans change nothing.
func updateOrchestrator(t *testing.T) (*Orchestrator, Executor) {
	t.Helper()
	o := releaseOrchestrator(t, "00-bootstrap", "10-network")
	unchanged := o.Runners
	o.Runners = &outputRunners{}
	addPeople(t, o)
	t.Cleanup(o.WaitForApplies)
	return o, unchanged
}

// proposeUpdate opens the pull request of release n, which changes layer 10-network, and
// its work item.
func proposeUpdate(t *testing.T, o *Orchestrator, n int) WorkItem {
	t.Helper()
	update, found, err := o.ProposeRelease(sandbox.Name, fmt.Sprintf("v%d", n),
		platformTree(map[string]string{"platform/stacks/aws/10-network/main.tf": fmt.Sprintf(
			"module \"network\" { v = %d }\n", n)}))
	if err != nil || !found || update.WorkItem.ID == "" {
		t.Fatalf("release v%d: %+v, %v, %v", n, update, found, err)
	}
	return update.WorkItem
}

// planUpdate opens the pull request of release n and plans its work item, which must end in
// the state want.
func planUpdate(t *testing.T, o *Orchestrator, n int, want string) WorkItem {
	t.Helper()
	wi, err := o.PlanWorkItem(context.Background(), proposeUpdate(t, o, n).ID)
	if err != nil || wi.State != want {
		t.Fatalf("release v%d: state %s, %v; want %s", n, wi.State, err, want)
	}
	return wi
}

// moveTo moves a work item through the states, as the pipeline would.
func moveTo(t *testing.T, o *Orchestrator, id string, states ...string) {
	t.Helper()
	for _, state := range states {
		if _, err := o.Transition(id, state, "orchestrator", "test"); err != nil {
			t.Fatal(err)
		}
	}
}

// pullState returns the state of the pull request of a work item.
func pullState(t *testing.T, o *Orchestrator, wi WorkItem) string {
	t.Helper()
	pr, err := o.Forge.Pull(wi.PRID)
	if err != nil {
		t.Fatal(err)
	}
	return pr.State
}

// checkSuperseded checks that newer superseded the older update: older ended Superseded by
// the orchestrator with a reason that names newer, its pull request is closed, its plans are
// superseded, and the audit log records it. The pull request of newer is not closed.
func checkSuperseded(t *testing.T, o *Orchestrator, older, newer WorkItem) {
	t.Helper()
	wi, err := o.Get(older.ID)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := o.Outcome(wi)
	if err != nil || outcome.State != StateSuperseded || outcome.By != "orchestrator" ||
		!strings.HasPrefix(outcome.Reason, newer.ID+" updates the platform code to a newer") {
		t.Errorf("outcome of %s = %+v, %v; want Superseded by %s", older.ID, outcome, err,
			newer.ID)
	}
	checkClosed(t, o, older, newer)
	checkSupersededRecord(t, o, older, newer)
}

// checkClosed checks that the pull request of the older update is closed and its plans are
// superseded, and that the pull request of newer is not closed.
func checkClosed(t *testing.T, o *Orchestrator, older, newer WorkItem) {
	t.Helper()
	if state := pullState(t, o, older); state != "closed" {
		t.Errorf("pull request of %s is %s, want closed", older.ID, state)
	}
	if state := pullState(t, o, newer); state == "closed" {
		t.Errorf("pull request of %s is closed, want open or merged", newer.ID)
	}
	if plans, err := o.Plans(older.ID, false); err != nil || len(plans) != 0 {
		t.Errorf("current plans of %s = %d, %v; want none", older.ID, len(plans), err)
	}
}

// checkSupersededRecord checks that the links and the audit log of the older update name
// newer.
func checkSupersededRecord(t *testing.T, o *Orchestrator, older, newer WorkItem) {
	t.Helper()
	links, err := o.Links(older.ID)
	if err != nil || links.SupersededBy != newer.ID {
		t.Errorf("links of %s = %+v, %v; want superseded by %s", older.ID, links, err, newer.ID)
	}
	events, err := o.Audit.Query(audit.Filter{WorkItem: older.ID,
		Types: []string{"workitem.superseded"}})
	if err != nil || len(events) != 1 || events[0].Actor != "orchestrator" {
		t.Errorf("workitem.superseded events of %s = %+v, %v; want one", older.ID, events, err)
	}
}

// The live case: the update of release v2 waits for approval when the core brings release
// v3. The update of v3 has the changes of v2, so v2 needs no decision any more.
func TestANewerUpdateOfThePlatformCodeSupersedesAnOlderOneThatWaits(t *testing.T) {
	o, _ := updateOrchestrator(t)
	older := planUpdate(t, o, 2, StateAwaitingApproval)
	newer := planUpdate(t, o, 3, StateAwaitingApproval)
	checkSuperseded(t, o, older, newer)
	if state := storedState(t, o, newer.ID); state != StateAwaitingApproval {
		t.Errorf("%s is %s, want AwaitingApproval", newer.ID, state)
	}
}

// Each state before the apply is superseded, also a plan that ends Done because it changes
// nothing, and a work item that waits to be planned: its plan does not start again.
func TestANewerUpdateSupersedesAnOlderOneInEachStateBeforeTheApply(t *testing.T) {
	for _, states := range [][]string{{StateChangesRequested}, {StateApproved},
		{StateApproved, StateScheduled}} {
		t.Run(states[len(states)-1], func(t *testing.T) {
			o, _ := updateOrchestrator(t)
			older := planUpdate(t, o, 2, StateAwaitingApproval)
			moveTo(t, o, older.ID, states...)
			checkSuperseded(t, o, older, planUpdate(t, o, 3, StateAwaitingApproval))
		})
	}
	t.Run("newer Done", func(t *testing.T) {
		o, unchanged := updateOrchestrator(t)
		older := planUpdate(t, o, 2, StateAwaitingApproval)
		o.Runners = unchanged
		checkSuperseded(t, o, older, planUpdate(t, o, 3, StateDone))
	})
	t.Run(StateDrafting, func(t *testing.T) {
		o, _ := updateOrchestrator(t)
		older := proposeUpdate(t, o, 2)
		checkSuperseded(t, o, older, planUpdate(t, o, 3, StateAwaitingApproval))
		wi, err := o.PlanWorkItem(context.Background(), older.ID)
		if err != nil || wi.State != StateSuperseded {
			t.Errorf("a plan of %s after it was superseded: %s, %v", older.ID, wi.State, err)
		}
	})
}

// An older update that applies or verifies is left alone. Another older one that waits is
// superseded in the same plan.
func TestANewerUpdateLeavesAloneAnOlderOneThatApplies(t *testing.T) {
	for _, states := range [][]string{{StateApproved, StateApplying},
		{StateApproved, StateApplying, StateVerifying}} {
		t.Run(states[len(states)-1], func(t *testing.T) {
			o, _ := updateOrchestrator(t)
			busy := planUpdate(t, o, 2, StateAwaitingApproval)
			moveTo(t, o, busy.ID, states...)
			waiting := planUpdate(t, o, 3, StateAwaitingApproval)
			newer := planUpdate(t, o, 4, StateAwaitingApproval)
			checkSuperseded(t, o, waiting, newer)
			if state := storedState(t, o, busy.ID); state != states[len(states)-1] {
				t.Errorf("%s is %s, want %s", busy.ID, state, states[len(states)-1])
			}
			if state := pullState(t, o, busy); state != "open" {
				t.Errorf("pull request of %s is %s, want open", busy.ID, state)
			}
		})
	}
}

// openReleasePull opens the pull request of release n, which changes layer 10-network,
// without a work item, as a start that stopped after it opened the pull request does.
func openReleasePull(t *testing.T, o *Orchestrator, n int) {
	t.Helper()
	p, found, err := o.Forge.PrepareRelease(PlatformRepo, platformTree(map[string]string{
		"platform/stacks/aws/10-network/main.tf": fmt.Sprintf(
			"module \"network\" { v = %d }\n", n)}), fmt.Sprintf("v%d", n))
	if err != nil || !found {
		t.Fatalf("release v%d: %v, %v", n, found, err)
	}
	if _, err := o.Forge.OpenPull(forge.PullRequest{Repo: PlatformRepo, Branch: p.Branch,
		Title: p.Release, Author: forge.ReleaseAuthor}, "now"); err != nil {
		t.Fatal(err)
	}
}

// An older update that runs again as another work item is left alone: the run again has its
// pull request. Here the run again applied and merged it.
func TestANewerUpdateLeavesAloneAnOlderOneThatRunsAgain(t *testing.T) {
	o, _ := updateOrchestrator(t)
	ctx := context.Background()
	older := planUpdate(t, o, 2, StateAwaitingApproval)
	if _, err := o.Decide(ctx, older.ID, Decision{User: "alice", Decision: "request_changes",
		Comment: "later"}); err != nil {
		t.Fatal(err)
	}
	again, err := o.RunAgain(older.ID, carol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.PlanWorkItem(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	approveFully(t, o, again.ID)
	o.WaitForApplies()
	planUpdate(t, o, 3, StateAwaitingApproval)
	want := older.ID + " ChangesRequested, " + again.ID + " Done"
	if got := states(t, o, older.ID, again.ID); got != want {
		t.Errorf("states %s, want %s", got, want)
	}
	if links, err := o.Links(older.ID); err != nil || links.SupersededBy != "" {
		t.Errorf("links of %s = %+v, %v; want no superseded_by", older.ID, links, err)
	}
}

// The order of the pull requests decides which update is older, not the order of the work
// items: a start finishes the pull requests that earlier starts left without a work item
// from the newest one.
func TestTheOrderOfThePullRequestsDecidesWhichUpdateIsOlder(t *testing.T) {
	o, _ := updateOrchestrator(t)
	openReleasePull(t, o, 2)
	openReleasePull(t, o, 3)
	updates, err := o.FinishReleases(sandbox.Name)
	if err != nil || len(updates) != 2 || updates[0].Pull.Title != "v3" {
		t.Fatalf("updates %+v, %v; want v3, then v2", updates, err)
	}
	newer, older := updates[0].WorkItem, updates[1].WorkItem
	for _, wi := range []WorkItem{older, newer} {
		if planned, err := o.PlanWorkItem(context.Background(), wi.ID); err != nil ||
			planned.State != StateAwaitingApproval {
			t.Fatalf("%s: state %s, %v; want AwaitingApproval", wi.ID, planned.State, err)
		}
	}
	checkSuperseded(t, o, older, newer)
	if state := storedState(t, o, newer.ID); state != StateAwaitingApproval {
		t.Errorf("%s of release v3 is %s, want AwaitingApproval", newer.ID, state)
	}
}

// The update of another environment is left alone: the core of each environment decides on
// its own updates.
func TestANewerUpdateLeavesAloneTheUpdateOfAnotherEnvironment(t *testing.T) {
	o, _ := updateOrchestrator(t)
	o.Envs["other"] = EnvConfig{Name: "other", Cloud: "local"}
	older := planUpdate(t, o, 2, StateAwaitingApproval)
	other, err := o.Create(NewWorkItem{Title: "Update the platform code to release v2",
		Kind: KindPlatformUpdate, Env: "other", Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	// It has the pull request of the older update, so only its environment differs.
	other.PRID, other.Layers = older.PRID, older.Layers
	if err := o.save(other); err != nil {
		t.Fatal(err)
	}
	moveTo(t, o, other.ID, StateDrafting, StatePlanned, StateAwaitingApproval)
	newer := planUpdate(t, o, 3, StateAwaitingApproval)
	checkSuperseded(t, o, older, newer)
	if state := storedState(t, o, other.ID); state != StateAwaitingApproval {
		t.Errorf("%s of the other environment is %s, want AwaitingApproval", other.ID, state)
	}
}

// A decision on a superseded update is refused with a reason that names the newer update,
// and recorded as refused.
func TestADecisionOnASupersededUpdateIsRefused(t *testing.T) {
	o, _ := updateOrchestrator(t)
	older := planUpdate(t, o, 2, StateAwaitingApproval)
	newer := planUpdate(t, o, 3, StateAwaitingApproval)
	for _, decision := range []Decision{{User: "alice", Decision: "approve"},
		{User: "bob", Decision: "reject", Comment: "not this one"}} {
		_, err := o.Decide(context.Background(), older.ID, decision)
		want := older.ID + " does not wait for approval: " + newer.ID + " superseded it"
		if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s on %s: %v; want a conflict that says %q", decision.Decision,
				older.ID, err, want)
		}
	}
	checkNothingDecided(t, o, older.ID, 2)
}

// checkNothingDecided checks that a superseded work item has no decision and stays
// Superseded, and that the audit log has the refusals.
func checkNothingDecided(t *testing.T, o *Orchestrator, id string, refusals int) {
	t.Helper()
	if approvals, err := o.Approvals(id); err != nil || len(approvals) != 0 {
		t.Errorf("approvals of %s = %+v, %v; want none", id, approvals, err)
	}
	refused, err := o.Audit.Query(audit.Filter{WorkItem: id,
		Types: []string{"approval.refused"}})
	if err != nil || len(refused) != refusals {
		t.Errorf("approval.refused events of %s = %+v, %v; want %d", id, refused, err, refusals)
	}
	if state := storedState(t, o, id); state != StateSuperseded {
		t.Errorf("%s is %s after the decisions, want Superseded", id, state)
	}
}
