package main

import (
	"context"
	"database/sql"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// newRules are the rule files that the cores from before the updates of the runbooks did
// not have.
var newRules = []string{"policy/repository.rego", "policy/repository_test.rego"}

// oldRunbooks returns the runbooks repository that a core from before several packs seeded:
// the policies of the source files without the new rule files, and the runbooks of the first
// pack directly in jobs/.
func oldRunbooks(t *testing.T, first applayer.Installed) map[string]fs.FS {
	t.Helper()
	root := os.DirFS(filepath.Join(packtest.Root(t), "runbooks"))
	tree := fstest.MapFS{}
	err := fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || slices.Contains(newRules, name) {
			return err
		}
		data, err := fs.ReadFile(root, name)
		tree[name] = &fstest.MapFile{Data: data, Mode: 0o644}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := first.Pack.RunbookFiles()
	if err != nil {
		t.Fatal(err)
	}
	return map[string]fs.FS{".": tree, orchestrator.RunbookJobsDir: jobs}
}

// approvers adds the approvers alice and bob.
func approvers(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com'),
		('bob', 'Bob Okafor', 'approver', 'bob@example.com')`); err != nil {
		t.Fatal(err)
	}
}

// approveRunbooks approves the work item as alice and bob and waits for the merge.
func approveRunbooks(t *testing.T, orch *orchestrator.Orchestrator, id string) {
	t.Helper()
	for _, person := range []string{"alice", "bob"} {
		wi, err := orch.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if wi.State != orchestrator.StateAwaitingApproval {
			break
		}
		if _, err := orch.Decide(context.Background(), id,
			orchestrator.Decision{User: person, Decision: "approve"}); err != nil {
			t.Fatal(err)
		}
	}
	orch.WaitForApplies()
}

// stop fails the test on an error.
func stop(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// runbooksStart is a core of the local target on the forge of db with the installed packs
// of the start o, and the packs.
func runbooksStart(t *testing.T, db *sql.DB, o options) (*orchestrator.Orchestrator,
	[]applayer.Installed) {
	t.Helper()
	clock := startClock{}
	orch := &orchestrator.Orchestrator{DB: db, Audit: audit.New(db, clock),
		Forge: forge.New(db), Clock: clock,
		Envs: map[string]orchestrator.EnvConfig{localEnv.Name: localEnv}}
	orch.Catalog = o.catalogPacks()
	packs, err := environmentPacks(orch, o)
	stop(t, err)
	orch.App = packs[0].Pack
	return orch, packs
}

// startAgain seeds the forge and prepares the runbooks repository as each start does, then
// brings the release of the source files into the forge.
func startAgain(t *testing.T, orch *orchestrator.Orchestrator, o options,
	packs []applayer.Installed) []orchestrator.PlatformUpdate {
	t.Helper()
	stop(t, seedForge(orch.Forge, o.source, packs, approvalSeed{}))
	stop(t, prepareRunbooks(orch, packs[0].Pack.Name))
	updates, err := platformUpdates(orch, o.source, packs, localEnv.Name, approvalSeed{})
	stop(t, err)
	return updates
}

// runbookRefs returns the runbooks at the head of main, as <pack>/<name>.
func runbookRefs(t *testing.T, orch *orchestrator.Orchestrator) []string {
	t.Helper()
	definitions, err := orch.Runbooks()
	stop(t, err)
	refs := []string{}
	for _, d := range definitions {
		refs = append(refs, d.Pack+"/"+d.Name)
	}
	return refs
}

// planAndApprove plans the work item of an update and approves it as alice and bob.
func planAndApprove(t *testing.T, orch *orchestrator.Orchestrator,
	update orchestrator.PlatformUpdate) orchestrator.WorkItem {
	t.Helper()
	planned, err := orch.PlanWorkItem(context.Background(), update.WorkItem.ID)
	stop(t, err)
	approveRunbooks(t, orch, planned.ID)
	done, err := orch.Get(planned.ID)
	stop(t, err)
	return done
}

// onlyRunbooksUpdate returns the one update of a start, which must be the update of the
// runbooks with no conflict.
func onlyRunbooksUpdate(t *testing.T,
	updates []orchestrator.PlatformUpdate) orchestrator.PlatformUpdate {
	t.Helper()
	if len(updates) != 1 || updates[0].WorkItem.Kind != orchestrator.KindRunbooksUpdate ||
		len(updates[0].Conflicts) > 0 {
		t.Fatalf("the start opened %+v; want the update of the runbooks", updates)
	}
	return updates[0]
}

// expectPaths fails the test unless the pull request of the update changes each path.
func expectPaths(t *testing.T, orch *orchestrator.Orchestrator,
	update orchestrator.PlatformUpdate, want ...string) {
	t.Helper()
	paths, err := orch.Forge.ChangedPaths(orchestrator.RunbooksRepo, update.Pull.BaseCommit,
		update.Pull.HeadCommit)
	stop(t, err)
	for _, path := range want {
		if !slices.Contains(paths, path) {
			t.Errorf("the pull request does not change %s: %v", path, paths)
		}
	}
}

// The live state of an environment whose packs were installed before the runbooks of each
// pack (#371): its runbooks repository has the runbooks of the first pack in jobs/ and none
// of the second. The first start of this core opens one pull request that gives each pack
// its runbooks, and a person approves it.
func TestTheFirstUpdateGivesEachPackOfAnOldForgeItsRunbooks(t *testing.T) {
	db := storetest.Open(t)
	approvers(t, db)
	o := repositoryStart(t, "apps/paperboat", "packs/nginx")
	orch, packs := runbooksStart(t, db, o)
	stop(t, orch.Forge.Seed(orchestrator.RunbooksRepo, oldRunbooks(t, packs[0]), "Old seed"))
	updates := startAgain(t, orch, o, packs)
	update := onlyRunbooksUpdate(t, updates)
	expectPaths(t, orch, update, "jobs/nginx/restart-component.json",
		"jobs/nginx/restart-component.sh", "policy/repository.rego")
	if refs := runbookRefs(t, orch); slices.Contains(refs, "nginx/restart-component") {
		t.Fatalf("the runbooks of nginx came before the approval: %v", refs)
	}
	// The rules of the old forge have no section for a change of the runbooks repository,
	// so the update is T3 and needs two approvers.
	wi := planAndApprove(t, orch, update)
	if wi.State != orchestrator.StateDone || wi.Tier != "T3" {
		t.Fatalf("the work item is %s at tier %s by %s", wi.State, wi.Tier, wi.TierRule)
	}
	if refs := runbookRefs(t, orch); !slices.Contains(refs, "nginx/restart-component") ||
		!slices.Contains(refs, "paperboat/restart-component") {
		t.Fatalf("the runbooks are %v", refs)
	}
	if again := startAgain(t, orch, o, packs); len(again) != 0 {
		t.Fatalf("a restart opened %+v", again)
	}
}

// addNginx commits the runbooks of nginx to main of the runbooks repository and records the
// pack, as the merge of its addition does, and returns the files.
func addNginx(t *testing.T, orch *orchestrator.Orchestrator, o options) map[string]string {
	t.Helper()
	nginx := o.catalogPack("nginx").pack
	jobs, err := nginx.RunbookFiles()
	stop(t, err)
	files := map[string]string{}
	for _, name := range []string{"restart-component.json", "restart-component.sh"} {
		data, err := fs.ReadFile(jobs, name)
		stop(t, err)
		files["jobs/nginx/"+name] = string(data)
	}
	_, err = orch.Forge.Commit(forge.CommitRequest{Repo: orchestrator.RunbooksRepo,
		Branch: "main", Base: "main", Author: "clanker-runbooks", Message: "Add nginx",
		Files: files})
	stop(t, err)
	stop(t, orch.AddInstalledPack(orchestrator.InstalledPack{Env: localEnv.Name,
		Name: "nginx", Version: nginx.Version}))
	return files
}

// After an addition merges, the branch upstream of the runbooks repository has the runbooks
// of the added pack. A later release that changes them merges with no conflict.
func TestAnAddedPackIsOnUpstreamOfTheRunbooks(t *testing.T) {
	db := storetest.Open(t)
	approvers(t, db)
	o := repositoryStart(t, "apps/paperboat")
	orch, packs := runbooksStart(t, db, o)
	startAgain(t, orch, o, packs)
	files := addNginx(t, orch, o)
	stop(t, packsChanged(&components{forge: orch.Forge, orch: orch}, o, localEnv.Name))
	both, err := orch.Packs(localEnv.Name)
	stop(t, err)
	// This test made no pull request of the addition in the platform repository, so only
	// the runbooks repository counts here.
	if slices.ContainsFunc(startAgain(t, orch, o, both), func(u orchestrator.PlatformUpdate) bool {
		return u.Pull.Repo == orchestrator.RunbooksRepo
	}) {
		t.Fatal("a start after the addition proposed the runbooks")
	}
	// A new version of nginx changes its script.
	tree, err := runbooksRelease(o.source, manifests(both), approvalSeed{})
	stop(t, err)
	script := files["jobs/nginx/restart-component.sh"] + "\n# nginx 2\n"
	release := maps.Clone(tree)
	release["jobs/nginx"] = fstest.MapFS{"restart-component.json": {Data: []byte(
		files["jobs/nginx/restart-component.json"]), Mode: 0o644},
		"restart-component.sh": {Data: []byte(script), Mode: 0o755}}
	update, found, err := orch.ProposeRunbooksRelease(localEnv.Name, "v2", release)
	if err != nil || !found || len(update.Conflicts) > 0 {
		t.Fatalf("the release of nginx 2: %v, %v, conflicts %v", found, err, update.Conflicts)
	}
	planAndApprove(t, orch, update)
	got, err := orch.Forge.ReadFile(orchestrator.RunbooksRepo, "main",
		"jobs/nginx/restart-component.sh")
	if err != nil || got != script {
		t.Fatalf("main has the script %q, %v", got, err)
	}
}
