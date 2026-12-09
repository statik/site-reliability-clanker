package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

type startClock struct{}

func (startClock) Now() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }

var localEnv = orchestrator.EnvConfig{Name: "local", Cloud: "local"}

// startCore seeds the forge from the checkout and brings the platform code of its release
// into the forge, as each start of `clanker up` does. It returns what the start did.
func startCore(db *sql.DB, dir string) ([]orchestrator.PlatformUpdate, error) {
	source := os.DirFS(dir)
	packs, err := startPacks(source)
	if err != nil {
		return nil, err
	}
	f := forge.New(db)
	if err := seedForge(f, source, packs, approvalSeed{}); err != nil {
		return nil, err
	}
	clock := startClock{}
	orch := &orchestrator.Orchestrator{DB: db, Audit: audit.New(db, clock), Forge: f,
		Clock: clock, App: packs[0].Pack,
		Envs: map[string]orchestrator.EnvConfig{localEnv.Name: localEnv}}
	if err := prepareRunbooks(orch, packs[0].Pack.Name); err != nil {
		return nil, err
	}
	return platformUpdates(orch, source, packs, localEnv.Name, approvalSeed{})
}

// startPacks returns the packs of a new environment that starts from the source files with
// no --pack.
func startPacks(source fs.FS) ([]applayer.Installed, error) {
	o := options{source: source}
	if err := locatePacks(&o); err != nil {
		return nil, err
	}
	return applayer.Place([]pack.Pack{o.app}), nil
}

func mustStart(t *testing.T, db *sql.DB, dir string) []orchestrator.PlatformUpdate {
	t.Helper()
	updates, err := startCore(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	return updates
}

// changePlatform writes a new release of the platform code into the checkout.
func changePlatform(t *testing.T, dir, file, content string) {
	t.Helper()
	path := filepath.Join(dir, "platform", filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pullsOf(t *testing.T, db *sql.DB) []forge.PullRequest {
	t.Helper()
	pulls, err := forge.New(db).Pulls(orchestrator.PlatformRepo)
	if err != nil {
		t.Fatal(err)
	}
	return pulls
}

func TestTheFirstStartSeedsUpstreamAndARestartWithTheSameReleaseOpensNothing(t *testing.T) {
	db := storetest.Open(t)
	dir := checkoutWith(t, "harbor")
	for start := range 2 {
		if updates := mustStart(t, db, dir); len(updates) != 0 {
			t.Fatalf("start %d opened %+v", start+1, updates)
		}
	}
	f := forge.New(db)
	branches, err := f.Branches(orchestrator.PlatformRepo)
	if err != nil || !slices.Equal(branches, []string{"main", forge.UpstreamBranch}) {
		t.Fatalf("branches %v, %v", branches, err)
	}
	main, _ := f.Head(orchestrator.PlatformRepo, "main")
	if upstream, _ := f.Head(orchestrator.PlatformRepo, forge.UpstreamBranch); upstream != main {
		t.Fatalf("upstream %s, main %s: both must be the seed", upstream, main)
	}
	if pulls := pullsOf(t, db); len(pulls) != 0 {
		t.Fatalf("pull requests %+v", pulls)
	}
}

func TestARestartWithANewReleaseOpensOnePullRequestWithItsChanges(t *testing.T) {
	db := storetest.Open(t)
	dir := checkoutWith(t, "harbor")
	mustStart(t, db, dir)
	if err := store.SetLayerOutputs(db, localEnv.Name, "40-platform",
		map[string]any{"gateway": "ready"}, "then"); err != nil {
		t.Fatal(err)
	}
	changePlatform(t, dir, "stacks/local/40-platform/main.tf", "module \"gateway\" {}\n")
	updates := mustStart(t, db, dir)
	if len(updates) != 1 {
		t.Fatalf("the new release opened %d pull requests, want 1", len(updates))
	}
	update := updates[0]
	if update.Pull.Title != "Update the platform code to release "+version ||
		update.WorkItem.State != orchestrator.StateDrafting ||
		!slices.Equal(update.WorkItem.Layers, []string{"40-platform"}) {
		t.Fatalf("pull request %q, work item %s %v", update.Pull.Title,
			update.WorkItem.State, update.WorkItem.Layers)
	}
	paths, err := forge.New(db).ChangedPaths(orchestrator.PlatformRepo, update.Pull.BaseCommit,
		update.Pull.HeadCommit)
	if err != nil || !slices.Equal(paths, []string{"platform/stacks/local/40-platform/main.tf"}) {
		t.Fatalf("the pull request changes %v, %v", paths, err)
	}
	// A second restart with the same new release opens nothing.
	if again := mustStart(t, db, dir); len(again) != 0 {
		t.Fatalf("a restart opened %+v", again)
	}
	if pulls := pullsOf(t, db); len(pulls) != 1 {
		t.Fatalf("%d pull requests, want 1", len(pulls))
	}
}

func TestTwoStartsAtOnceOpenOnePullRequest(t *testing.T) {
	db := storetest.Open(t)
	dir := checkoutWith(t, "harbor")
	mustStart(t, db, dir)
	changePlatform(t, dir, "stacks/local/40-platform/main.tf", "module \"gateway\" {}\n")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	lockDatabase := storetest.Database(t)
	var wait sync.WaitGroup
	results := make([]error, 2)
	opened := make([]int, 2)
	for i := range 2 {
		wait.Go(func() {
			// Each start holds the writer lock of the database before it seeds the forge.
			writer, err := store.HoldWriter(ctx, lockDatabase, func(store.Holder) {})
			if err != nil {
				results[i] = err
				return
			}
			updates, err := startCore(db, dir)
			opened[i] = len(updates)
			results[i] = errors.Join(err, writer.Close())
		})
	}
	wait.Wait()
	if err := errors.Join(results...); err != nil {
		t.Fatal(err)
	}
	if pulls := pullsOf(t, db); len(pulls) != 1 || opened[0]+opened[1] != 1 {
		t.Fatalf("%d pull requests, the starts opened %v; want one", len(pulls), opened)
	}
}

func TestTheConflictsOfAnUpdateAreAFindingOfItsWorkItem(t *testing.T) {
	db := storetest.Open(t)
	clock := startClock{}
	log := audit.New(db, clock)
	c := &components{db: db, log: log, detector: &detect.Detector{DB: db, Audit: log,
		Clock: clock}}
	update := orchestrator.PlatformUpdate{
		Pull:      forge.PullRequest{ID: 4, Branch: "platform-update/v2-000000000000"},
		WorkItem:  orchestrator.WorkItem{ID: "WI-0007"},
		Conflicts: []string{"platform/stacks/local/20-cluster/main.tf"}}
	recordConflicts(c, localEnv.Name, update)
	findings, err := c.detector.Findings()
	if err != nil || len(findings) != 1 || findings[0].WorkItem != "WI-0007" ||
		!strings.Contains(findings[0].Title, "platform/stacks/local/20-cluster/main.tf") {
		t.Fatalf("findings %+v, %v; want one finding of WI-0007 that names the file",
			findings, err)
	}
}

func TestAFailedUpdateOfThePlatformCodeIsReportedAndTheStartGoesOn(t *testing.T) {
	db := storetest.Open(t)
	dir := checkoutWith(t, "harbor")
	mustStart(t, db, dir)
	source := os.DirFS(dir)
	packs, err := startPacks(source)
	if err != nil {
		t.Fatal(err)
	}
	app := packs[0].Pack
	clock := startClock{}
	log := audit.New(db, clock)
	f := forge.New(db)
	c := &components{db: db, log: log, forge: f,
		detector: &detect.Detector{DB: db, Audit: log, Clock: clock, App: app},
		orch: &orchestrator.Orchestrator{DB: db, Audit: log, Forge: f, Clock: clock, App: app,
			Envs: map[string]orchestrator.EnvConfig{localEnv.Name: localEnv}}}
	// The source of this start has no platform code.
	if err := os.RemoveAll(filepath.Join(dir, "platform")); err != nil {
		t.Fatal(err)
	}
	c.packs = packs
	updatePlatformCode(context.Background(), c, options{source: source, env: localEnv.Name})
	events, err := log.Query(audit.Filter{Types: []string{"platform.update_failed"}})
	if err != nil || len(events) != 1 || !strings.Contains(events[0].Summary, version) {
		t.Fatalf("events %+v, %v", events, err)
	}
	findings, err := c.detector.Findings()
	want := fmt.Sprintf("platform-update-failed:%s:%s", localEnv.Name, version)
	if err != nil || len(findings) != 1 || findings[0].Key != want {
		t.Fatalf("findings %+v, %v", findings, err)
	}
}
