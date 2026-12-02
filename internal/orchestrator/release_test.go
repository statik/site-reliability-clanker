package orchestrator

import (
	"context"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
)

const (
	clusterStack  = "platform/stacks/aws/20-cluster/main.tf"
	clusterModule = "platform/modules/aws/cluster/main.tf"
)

// awsPlatform is the platform code of a release on AWS in the tests. The stacks use local
// modules. A test of layer 40-platform uses the cluster module, but the stack does not.
var awsPlatform = map[string]string{
	"platform/README.md": "Platform\n",
	"platform/stacks/aws/00-bootstrap/main.tf": "module \"state\" {\n" +
		"  source = \"../../../modules/aws/bucket\"\n}\n",
	"platform/stacks/aws/10-network/main.tf": "module \"network\" {}\n",
	clusterStack: "module \"cluster\" {\n  source = \"../../../modules/aws/cluster\"\n" +
		"  size   = 1\n}\n",
	"platform/stacks/aws/30-data/main.tf": "module \"bucket\" {\n" +
		"  source = \"../../../modules/aws/bucket\"\n}\n",
	"platform/stacks/aws/40-platform/main.tf": "module \"gateway\" {}\n",
	"platform/stacks/aws/40-platform/tests/plan.tftest.hcl": "run \"x\" {\n  module {\n" +
		"    source = \"../../../modules/aws/cluster\"\n  }\n}\n",
	clusterModule:                         "resource \"a\" {}\n",
	"platform/modules/aws/bucket/main.tf": "resource \"b\" {}\n",
}

// platformTree returns the files of awsPlatform with the changes, as the sources of a
// release.
func platformTree(changes map[string]string) map[string]fs.FS {
	files := maps.Clone(awsPlatform)
	maps.Copy(files, changes)
	tree := fstest.MapFS{}
	for name, content := range files {
		tree[name] = &fstest.MapFile{Data: []byte(content), Mode: 0o644}
	}
	return map[string]fs.FS{".": tree}
}

// releaseOrchestrator has the environment on AWS with outputs of the layers in applied,
// and a platform repository whose first release is awsPlatform, with its branch upstream.
func releaseOrchestrator(t *testing.T, applied ...string) *Orchestrator {
	t.Helper()
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, applied...)
	merge(t, o, "first", awsPlatform)
	// The import of the first release puts the files of main on upstream. It changes no
	// layer, so it merges without a plan.
	update, found, err := o.ProposeRelease(sandbox.Name, "v1", platformTree(nil))
	if err != nil || !found || !update.Merged {
		t.Fatalf("the first release: %+v, %v, %v", update, found, err)
	}
	return o
}

// merge commits the files on a branch and merges it into main, as an approved pull
// request does.
func merge(t *testing.T, o *Orchestrator, branch string, files map[string]string) {
	t.Helper()
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: branch,
		Base: "main", Author: "alice", Message: "Change " + branch, Files: files}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Forge.Merge(PlatformRepo, branch, "alice", "Merge "+branch); err != nil {
		t.Fatal(err)
	}
}

// failedApply records an apply of the layer that failed, as one that created a part of
// the layer does.
func failedApply(t *testing.T, o *Orchestrator, layer string) {
	t.Helper()
	wi, err := o.Create(NewWorkItem{Title: "Deploy", Kind: KindBlankSlate, Env: sandbox.Name,
		Layers: sandbox.BlankSlateLayers(), Trigger: "test", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.DB.Exec(`INSERT INTO jobs (work_item, layer, kind, status, started_at)
		VALUES ($1, $2, 'apply', 'failed', 'then')`, wi.ID, layer); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Transition(wi.ID, StateFailed, "runner", "the node group failed"); err != nil {
		t.Fatal(err)
	}
}

// releaseEvents returns the audit events of the kind about the release.
func releaseEvents(t *testing.T, o *Orchestrator, kind, release string) []audit.Event {
	t.Helper()
	events, err := o.Audit.Query(audit.Filter{Types: []string{kind}})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(events, func(e audit.Event) bool {
		return e.Data["release"] != release
	})
}

// The live case: layer 10 is applied, layer 20 failed in its apply, the layers above were
// never applied. A release that changes 00-bootstrap, the cluster module, 20 and 30 plans
// 10 and 20 only.
func TestTheUpdateOfAReleasePlansOnlyTheLayersWithState(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network")
	failedApply(t, o, "20-cluster")
	update, found, err := o.ProposeRelease(sandbox.Name, "v2", platformTree(map[string]string{
		"platform/stacks/aws/00-bootstrap/main.tf": "module \"state\" {}\n",
		"platform/stacks/aws/10-network/main.tf":   "module \"network\" { v = 2 }\n",
		clusterModule:                              "resource \"a\" { fixed = true }\n",
		"platform/stacks/aws/30-data/main.tf":      "module \"bucket\" { v = 2 }\n"}))
	if err != nil || !found {
		t.Fatalf("found %v, %v", found, err)
	}
	wi := update.WorkItem
	if wi.Kind != KindPlatformUpdate || wi.State != StateDrafting ||
		!slices.Equal(wi.Layers, []string{"10-network", "20-cluster"}) {
		t.Fatalf("work item %s kind %s state %s layers %v", wi.ID, wi.Kind, wi.State, wi.Layers)
	}
	if pr, err := o.Forge.Pull(wi.PRID); err != nil || pr.WorkItem != wi.ID ||
		wi.Title != "Update the platform code to release v2" || pr.ID != update.Pull.ID {
		t.Fatalf("work item %+v, pull request %+v, %v", wi, pr, err)
	}
	for _, want := range []string{"Layer 00-bootstrap is applied by the installer",
		"The work item plans 10-network, 20-cluster in environment aws-sandbox",
		"Layer 30-data has no state in environment aws-sandbox",
		"This core manages one environment, aws-sandbox"} {
		if !strings.Contains(wi.Trigger, want) || !strings.Contains(update.Pull.Body, want) {
			t.Errorf("the trigger and the description do not say %q:\n%s", want, wi.Trigger)
		}
	}
	if events := releaseEvents(t, o, "platform.update_proposed", "v2"); len(events) != 1 ||
		events[0].Data["bootstrap"] != true {
		t.Fatalf("platform.update_proposed events: %+v", events)
	}
	// A restart with the same release does nothing new.
	if _, found, err := o.ProposeRelease(sandbox.Name, "v2", platformTree(map[string]string{
		"platform/stacks/aws/00-bootstrap/main.tf": "module \"state\" {}\n",
		"platform/stacks/aws/10-network/main.tf":   "module \"network\" { v = 2 }\n",
		clusterModule:                              "resource \"a\" { fixed = true }\n",
		"platform/stacks/aws/30-data/main.tf":      "module \"bucket\" { v = 2 }\n"})); found ||
		err != nil {
		t.Fatalf("a restart proposed the release again: %v, %v", found, err)
	}
	if items, _ := o.List(); len(items) != 2 {
		t.Fatalf("%d work items, want the blank slate and the update", len(items))
	}
}

func TestAWorkItemOfAReleaseRunsAgainWithTheSameLayers(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network")
	update, _, err := o.ProposeRelease(sandbox.Name, "v2", platformTree(map[string]string{
		"platform/stacks/aws/00-bootstrap/main.tf": "module \"state\" {}\n",
		"platform/stacks/aws/10-network/main.tf":   "module \"network\" { v = 2 }\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Transition(update.WorkItem.ID, StateFailed, "runner", "test"); err != nil {
		t.Fatal(err)
	}
	again, err := o.RunAgain(update.WorkItem.ID, carol)
	if err != nil || again.State != StateDrafting || again.Kind != KindPlatformUpdate ||
		!slices.Equal(again.Layers, []string{"10-network"}) {
		t.Fatalf("run again: %s %s %v, %v", again.State, again.Kind, again.Layers, err)
	}
}

func TestAHandWrittenChangeToTheBootstrapLayerIsStillRefused(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network")
	for name, path := range map[string]string{"stack": "platform/stacks/aws/00-bootstrap/main.tf",
		"module": "platform/modules/aws/bucket/main.tf"} {
		wi := attachChange(t, o, "hand/"+name, map[string]string{path: "# changed\n"})
		if wi.State != StateFailed {
			t.Fatalf("%s: a hand-written change to 00-bootstrap is in state %s", name, wi.State)
		}
		outcome, err := o.Outcome(wi)
		if err != nil || !strings.Contains(outcome.Reason, "clanker bootstrap") {
			t.Fatalf("%s: reason %q, %v", name, outcome.Reason, err)
		}
	}
}

// attachChange opens a pull request for a hand-written change and attaches it to a new
// work item of kind change, as the API does for a pushed branch.
func attachChange(t *testing.T, o *Orchestrator, branch string, files map[string]string) WorkItem {
	t.Helper()
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: branch,
		Base: "main", Author: "alice", Message: "Change", Files: files}); err != nil {
		t.Fatal(err)
	}
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: PlatformRepo, Branch: branch,
		Title: "Change", Author: "alice"}, "now")
	if err != nil {
		t.Fatal(err)
	}
	wi, err := o.Create(NewWorkItem{Title: "Change", Kind: "change", Env: sandbox.Name,
		Trigger: "test", Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	// A refused change fails the work item and AttachPull returns it with the error.
	attached, _ := o.AttachPull(wi.ID, pr.ID, "alice")
	return attached
}

func TestAChangeToAModuleTouchesTheLayersWhoseStackUsesIt(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network", "20-cluster")
	wi := attachChange(t, o, "hand/cluster", map[string]string{clusterModule: "# changed\n"})
	// The test of 40-platform uses the module too, but a test is not applied.
	if wi.State != StateDrafting || !slices.Equal(wi.Layers, []string{"20-cluster"}) {
		t.Fatalf("state %s layers %v, want 20-cluster", wi.State, wi.Layers)
	}
}

func TestAReleaseThatChangesNoLayerWithStateMergesWithoutAPlan(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap")
	update, found, err := o.ProposeRelease(sandbox.Name, "v2", platformTree(map[string]string{
		clusterStack: "module \"cluster\" {\n  source = \"../../../modules/aws/cluster\"\n" +
			"  size   = 2\n}\n"}))
	if err != nil || !found || !update.Merged || update.WorkItem.ID != "" {
		t.Fatalf("update %+v, found %v, %v", update, found, err)
	}
	pr, err := o.Forge.Pull(update.Pull.ID)
	if err != nil || pr.State != "merged" {
		t.Fatalf("pull request %+v, %v", pr, err)
	}
	if got, _ := o.Forge.ReadFile(PlatformRepo, "main", clusterStack); !strings.Contains(got,
		"size   = 2") {
		t.Fatalf("main has %q, want the release", got)
	}
	if items, _ := o.List(); len(items) != 0 {
		t.Fatalf("%d work items, want none", len(items))
	}
	if !strings.Contains(pr.Body, "so the core merges it without a plan") {
		t.Fatalf("the description does not say why:\n%s", pr.Body)
	}
}

func TestAConflictIsInTheTitleAndTheTriggerOfTheWorkItem(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network", "20-cluster")
	merge(t, o, "hand", map[string]string{clusterStack: "module \"cluster\" {\n" +
		"  source = \"../../../modules/aws/cluster\"\n  size   = 5\n}\n"})
	update, _, err := o.ProposeRelease(sandbox.Name, "v2", platformTree(map[string]string{
		clusterStack: "module \"cluster\" {\n  source = \"../../../modules/aws/cluster\"\n" +
			"  size   = 2\n}\n",
		clusterModule: "resource \"a\" { fixed = true }\n"}))
	if err != nil {
		t.Fatal(err)
	}
	wi := update.WorkItem
	if !slices.Equal(update.Conflicts, []string{clusterStack}) ||
		wi.Title != "Update the platform code to release v2 (1 file conflicts)" ||
		!strings.Contains(wi.Trigger, "Conflicts: main and the release both changed "+
			clusterStack) || !slices.Equal(wi.Layers, []string{"20-cluster"}) {
		t.Fatalf("conflicts %v, work item %q layers %v:\n%s", update.Conflicts, wi.Title,
			wi.Layers, wi.Trigger)
	}
	if got, _ := o.Forge.ReadFile(PlatformRepo, wi.Commit, clusterStack); !strings.Contains(got,
		"size   = 5") {
		t.Fatalf("the branch has %q, want the version of main", got)
	}
	if events := releaseEvents(t, o, "platform.update_conflicts", "v2"); len(events) != 1 {
		t.Fatalf("platform.update_conflicts events: %+v", events)
	}
}

func TestARestartFinishesAReleasePullRequestWithoutAWorkItem(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network")
	// A start that stopped after it opened the pull request.
	p, found, err := o.Forge.PrepareRelease(PlatformRepo, platformTree(map[string]string{
		"platform/stacks/aws/10-network/main.tf": "module \"network\" { v = 2 }\n"}), "v2")
	if err != nil || !found {
		t.Fatal(found, err)
	}
	if _, err := o.Forge.OpenPull(forge.PullRequest{Repo: PlatformRepo, Branch: p.Branch,
		Title: "Update", Author: forge.ReleaseAuthor}, "now"); err != nil {
		t.Fatal(err)
	}
	updates, err := o.FinishReleases(sandbox.Name)
	if err != nil || len(updates) != 1 || updates[0].WorkItem.State != StateDrafting {
		t.Fatalf("updates %+v, %v", updates, err)
	}
	if again, err := o.FinishReleases(sandbox.Name); err != nil || len(again) != 0 {
		t.Fatalf("a second start finished %+v, %v", again, err)
	}
}

func TestTheCoreDoesNotRollBackAnUpdateOfThePlatformCode(t *testing.T) {
	o := releaseOrchestrator(t)
	if reason := o.rollbackRefusal(WorkItem{Kind: KindPlatformUpdate}); !strings.Contains(
		reason, "does not roll back an update of the platform code") {
		t.Fatalf("refusal %q", reason)
	}
}

// mainHas reports whether the file on main has the text.
func mainHas(t *testing.T, o *Orchestrator, path, text string) bool {
	t.Helper()
	content, err := o.Forge.ReadFile(PlatformRepo, "main", path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(content, text)
}

func TestAnApprovedUpdateIsAppliedAndMergedWithTheCodeOfTheLayersWithoutState(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network")
	o.Runners = &outputRunners{}
	addPeople(t, o)
	t.Cleanup(o.WaitForApplies)
	update, _, err := o.ProposeRelease(sandbox.Name, "v2", platformTree(map[string]string{
		"platform/stacks/aws/10-network/main.tf": "module \"network\" { v = 2 }\n",
		"platform/stacks/aws/30-data/main.tf":    "module \"bucket\" { v = 2 }\n"}))
	if err != nil {
		t.Fatal(err)
	}
	wi, err := o.PlanWorkItem(context.Background(), update.WorkItem.ID)
	if err != nil || wi.State != StateAwaitingApproval {
		t.Fatalf("state %s, %v; want AwaitingApproval", wi.State, err)
	}
	approveFully(t, o, wi.ID)
	o.WaitForApplies()
	if state := storedState(t, o, wi.ID); state != StateDone {
		t.Fatalf("state %s, want Done", state)
	}
	pr, err := o.Forge.Pull(update.Pull.ID)
	if err != nil || pr.State != "merged" {
		t.Fatalf("pull request %s, %v; want merged", pr.State, err)
	}
	if !mainHas(t, o, "platform/stacks/aws/10-network/main.tf", "v = 2") ||
		!mainHas(t, o, "platform/stacks/aws/30-data/main.tf", "v = 2") {
		t.Fatal("main must have the release, also the code of the layer without state")
	}
}

func TestAnUpdateWhosePlansChangeNothingMerges(t *testing.T) {
	o := releaseOrchestrator(t, "00-bootstrap", "10-network")
	update, _, err := o.ProposeRelease(sandbox.Name, "v2", platformTree(map[string]string{
		"platform/stacks/aws/10-network/main.tf": "module \"network\" {}\n# Release 2\n"}))
	if err != nil {
		t.Fatal(err)
	}
	wi, err := o.PlanWorkItem(context.Background(), update.WorkItem.ID)
	if err != nil || wi.State != StateDone {
		t.Fatalf("state %s, %v; want Done", wi.State, err)
	}
	if pr, err := o.Forge.Pull(update.Pull.ID); err != nil || pr.State != "merged" {
		t.Fatalf("pull request %s, %v; want merged", pr.State, err)
	}
	if !mainHas(t, o, "platform/stacks/aws/10-network/main.tf", "# Release 2") {
		t.Fatal("main must have the release")
	}
}
