package orchestrator

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

const restartScript = "jobs/paperboat/restart-component.sh"

// runbooksTree returns the release tree of the runbooks repository of the example pack, with
// the files set to the content, as a release with a new version of the pack builds it.
func runbooksTree(t *testing.T, files map[string]string) map[string]fs.FS {
	t.Helper()
	copied := fstest.MapFS{}
	for dir, tree := range packtest.Runbooks(t) {
		err := fs.WalkDir(tree, ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := fs.ReadFile(tree, name)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			copied[strings.TrimPrefix(dir+"/"+name, "./")] = &fstest.MapFile{Data: data,
				Mode: info.Mode()}
			return err
		})
		must(t, err)
	}
	for name, content := range files {
		mode := fs.FileMode(0o644)
		if known, ok := copied[name]; ok {
			mode = known.Mode
		}
		copied[name] = &fstest.MapFile{Data: []byte(content), Mode: mode}
	}
	return map[string]fs.FS{".": copied}
}

// runbooksOrchestrator is proposalOrchestrator with the branch upstream of the runbooks
// repository at the head of main, as the start of a core gives it.
func runbooksOrchestrator(t *testing.T) *Orchestrator {
	t.Helper()
	o := proposalOrchestrator(t)
	must(t, o.StartRunbooksUpstream())
	return o
}

// proposeRunbooksRelease opens the pull request of the runbooks of a release and plans its
// work item.
func proposeRunbooksRelease(t *testing.T, o *Orchestrator, release string,
	files map[string]string) (PlatformUpdate, WorkItem) {
	t.Helper()
	update, found, err := o.ProposeRunbooksRelease(localEnv.Name, release,
		runbooksTree(t, files))
	must(t, err)
	if !found {
		t.Fatalf("release %s proposed nothing", release)
	}
	wi, err := o.PlanWorkItem(context.Background(), update.WorkItem.ID)
	must(t, err)
	return update, wi
}

func TestANewVersionOfAPackBringsItsChangedRunbooksThroughAPullRequest(t *testing.T) {
	o := runbooksOrchestrator(t)
	script := runbooksFile(t, o, restartScript) + "\n# The version 2 of the pack.\n"
	update, wi := proposeRunbooksRelease(t, o, "v2", map[string]string{restartScript: script})
	paths, err := o.Forge.ChangedPaths(RunbooksRepo, update.Pull.BaseCommit,
		update.Pull.HeadCommit)
	must(t, err)
	got := []string{update.Pull.Repo, update.Pull.Author, wi.Kind, strings.Join(paths, " ")}
	want := []string{RunbooksRepo, forge.ReleaseAuthor, KindRunbooksUpdate, restartScript}
	if !slices.Equal(got, want) {
		t.Fatalf("the repository, the author, the kind and the paths are %q, want %q", got,
			want)
	}
	expectRunbooksItem(t, wi, StateAwaitingApproval, "T2", runbooksFloorRule)
	if runbooksFile(t, o, restartScript) == script {
		t.Fatal("the runbook changed before the approval")
	}
	wi = approveAs(t, o, wi.ID, "alice")
	expectRunbooksItem(t, wi, StateDone, "T2", runbooksFloorRule)
	if runbooksFile(t, o, restartScript) != script {
		t.Fatal("main does not have the runbook of the new version")
	}
	_, found, err := o.ProposeRunbooksRelease(localEnv.Name, "v2",
		runbooksTree(t, map[string]string{restartScript: script}))
	must(t, err)
	if found {
		t.Fatal("a start with the same release proposed it again")
	}
}

func TestANewVersionOfARunbookWithAStandingApprovalIsT3(t *testing.T) {
	o := runbooksOrchestrator(t)
	must(t, o.SignStandingApproval("paperboat", "restart-component", "alice"))
	script := runbooksFile(t, o, restartScript) + "\n# The version 2 of the pack.\n"
	_, wi := proposeRunbooksRelease(t, o, "v2", map[string]string{restartScript: script})
	if wi.Tier != "T3" || wi.TierRule != "standing-runbook" {
		t.Fatalf("the work item is %+v, rule %s", view(wi), wi.TierRule)
	}
}

func TestAReleaseKeepsTheChangesOfPeopleOnMain(t *testing.T) {
	o := runbooksOrchestrator(t)
	routes := strings.Replace(runbooksFile(t, o, routesPath), "digest", "immediate", 1)
	wi := proposeRunbooks(t, o, "propose/routes", map[string]string{routesPath: routes})
	if wi = approveAs(t, o, wi.ID, "alice"); wi.State != StateDone {
		t.Fatalf("the change of the routes is %+v", view(wi))
	}
	script := runbooksFile(t, o, restartScript) + "\n# The version 2 of the pack.\n"
	update, release := proposeRunbooksRelease(t, o, "v2",
		map[string]string{restartScript: script})
	if len(update.Conflicts) != 0 {
		t.Fatalf("the release conflicts in %v", update.Conflicts)
	}
	if release = approveAs(t, o, release.ID, "alice"); release.State != StateDone {
		t.Fatalf("the update is %+v", view(release))
	}
	if runbooksFile(t, o, routesPath) != routes || runbooksFile(t, o, restartScript) != script {
		t.Fatal("main lost the change of the routes or did not get the new script")
	}
}

func TestANewerReleaseSupersedesAWaitingUpdateOfTheRunbooks(t *testing.T) {
	o := runbooksOrchestrator(t)
	script := runbooksFile(t, o, restartScript)
	_, older := proposeRunbooksRelease(t, o, "v2", map[string]string{restartScript: script +
		"\n# v2\n"})
	_, newer := proposeRunbooksRelease(t, o, "v3", map[string]string{restartScript: script +
		"\n# v3\n"})
	if newer.State != StateAwaitingApproval || storedState(t, o, older.ID) != StateSuperseded {
		t.Fatalf("the newer update is %+v and the older one %s", view(newer),
			storedState(t, o, older.ID))
	}
	// An update of the platform code is another kind: the runbooks do not supersede it.
	platform := storeItem(t, o, "WI-0900", KindPlatformUpdate, StateAwaitingApproval,
		localEnv.Name, `["50-app"]`)
	platform.PRID = 1
	must(t, o.save(platform))
	if _, err := o.supersedeOlderUpdates(newer); err != nil {
		t.Fatal(err)
	}
	if state := storedState(t, o, platform.ID); state != StateAwaitingApproval {
		t.Fatalf("the update of the platform code is %s", state)
	}
}

func TestAStartFinishesTheUpdateOfTheRunbooksThatAnEarlierStartLeft(t *testing.T) {
	o := runbooksOrchestrator(t)
	script := runbooksFile(t, o, restartScript) + "\n# v2\n"
	p, found, err := o.Forge.PrepareRelease(RunbooksRepo,
		runbooksTree(t, map[string]string{restartScript: script}), "v2")
	if err != nil || !found {
		t.Fatalf("prepare: %v, %v", found, err)
	}
	// The earlier start stopped after it opened the pull request.
	pr, err := o.Forge.OpenPull(forge.PullRequest{Repo: RunbooksRepo, Branch: p.Branch,
		Title: runbooksReleaseTitle(p), Author: forge.ReleaseAuthor}, o.now())
	must(t, err)
	updates, err := o.FinishReleases(localEnv.Name)
	must(t, err)
	if len(updates) != 1 || updates[0].Pull.ID != pr.ID ||
		updates[0].WorkItem.Kind != KindRunbooksUpdate {
		t.Fatalf("the start finished %+v", updates)
	}
}

func TestARepositoryWithUpstreamKeepsIt(t *testing.T) {
	o := runbooksOrchestrator(t)
	upstream, err := o.Forge.Head(RunbooksRepo, forge.UpstreamBranch)
	must(t, err)
	_, err = o.Forge.Commit(forge.CommitRequest{Repo: RunbooksRepo, Branch: "main",
		Base: "main", Author: "clanker-runbooks", Message: "Later",
		Files: map[string]string{"README.md": "Later\n"}})
	must(t, err)
	must(t, o.StartRunbooksUpstream())
	if again, _ := o.Forge.Head(RunbooksRepo, forge.UpstreamBranch); again != upstream {
		t.Fatalf("upstream moved from %s to %s", upstream, again)
	}
	started := proposalEvents(t, o, "", "runbooks.upstream_started")
	if len(started) != 1 {
		t.Fatalf("the events runbooks.upstream_started: %+v", started)
	}
}
