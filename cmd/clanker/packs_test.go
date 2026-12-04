package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/setup"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// repositoryStart returns the options of a start from this checkout with the given --pack
// directories.
func repositoryStart(t *testing.T, dirs ...string) options {
	t.Helper()
	root := packtest.Root(t)
	o := options{sourceDir: root, source: os.DirFS(root), env: "local", packDirs: dirs}
	if err := locatePacks(&o); err != nil {
		t.Fatal(err)
	}
	return o
}

// A new environment, or one from before several packs, gets the packs of its start. A
// later start keeps the packs that the environment has, whatever its --pack says.
func TestAnEnvironmentKeepsThePacksOfItsFirstStart(t *testing.T) {
	db := storetest.Open(t)
	orch := &orchestrator.Orchestrator{DB: db, Clock: fixedClock{}}
	first := repositoryStart(t, "apps/paperboat", "packs/nginx")
	packs, err := environmentPacks(orch, first)
	if err != nil || len(packs) != 2 || packs[0].Pack.Name != "paperboat" ||
		packs[0].Hostname || packs[1].Pack.Name != "nginx" || !packs[1].Hostname {
		t.Fatalf("the packs of the first start: %+v, %v", packs, err)
	}
	rows, err := orch.InstalledPacks("local")
	if err != nil || len(rows) != 2 || rows[1].Origin != "built in" || len(rows[1].SHA256) != 64 ||
		rows[1].Version != first.catalogPack("nginx").pack.Version {
		t.Errorf("the rows: %+v, %v", rows, err)
	}
	later, err := environmentPacks(orch, repositoryStart(t, "packs/keycloak"))
	if err != nil || len(later) != 2 || later[1].Pack.Name != "nginx" {
		t.Errorf("a later start with another --pack: %+v, %v", later, err)
	}
}

// The wizard offers the packs of the start first, then the others of the catalog. The packs
// that a person chooses replace the packs of the start; a name that the catalog does not
// have is refused.
func TestTheWizardChoosesThePacksOfTheFirstStart(t *testing.T) {
	o := repositoryStart(t, "packs/nginx")
	choices := packChoices(o)
	offered := func(c setup.PackChoice) bool { return c.Name == "paperboat" }
	if len(choices) < 2 || choices[0].Name != "nginx" || choices[0].Title != "Nginx" ||
		!slices.ContainsFunc(choices, offered) {
		t.Fatalf("the choices: %+v", choices)
	}
	if err := startWith(&o, []string{"paperboat", "nginx"}); err != nil ||
		!slices.Equal(o.starting, []string{"paperboat", "nginx"}) || o.app.Name != "paperboat" {
		t.Errorf("start with two packs: %v, %v, %s", err, o.starting, o.app.Name)
	}
	if err := startWith(&o, nil); err != nil || len(o.starting) != 2 {
		t.Errorf("no choice keeps the packs: %v, %v", err, o.starting)
	}
	if err := startWith(&o, []string{"harbor"}); err == nil ||
		!strings.Contains(err.Error(), "no application pack harbor") ||
		!slices.Equal(o.starting, []string{"paperboat", "nginx"}) {
		t.Errorf("an unknown pack: %v, %v", err, o.starting)
	}
	t.Setenv("CLANKER_PACK_CONNECT_LICENSE_KEY", "")
	t.Setenv("CLANKER_PACK_CONNECT_LICENSE_FILE", "")
	if err := startWith(&o, []string{"paperboat", "connect"}); err == nil ||
		!strings.Contains(err.Error(), "does not install without its inputs") ||
		!slices.Equal(o.starting, []string{"paperboat", "nginx"}) {
		t.Errorf("a pack whose inputs have no setting: %v, %v", err, o.starting)
	}
	t.Setenv("CLANKER_PACK_CONNECT_LICENSE_KEY", "a-licence-key-for-the-test")
	if err := startWith(&o, []string{"paperboat", "connect"}); err != nil {
		t.Errorf("a pack with its inputs: %v", err)
	}
}

func TestPacksThatDoNotFitBesideEachOtherDoNotStart(t *testing.T) {
	o := repositoryStart(t, "apps/paperboat")
	clash := o.catalogPack("nginx")
	clash.pack.URLOutput = "app_url"
	o.addToCatalog(clash)
	o.starting = append(o.starting, "nginx")
	orch := &orchestrator.Orchestrator{DB: storetest.Open(t), Clock: fixedClock{}}
	if _, err := environmentPacks(orch, o); err == nil ||
		!strings.Contains(err.Error(), "output app_url") {
		t.Errorf("two packs with one URL output: %v", err)
	}
	if rows, err := orch.InstalledPacks("local"); err != nil || len(rows) != 0 {
		t.Errorf("the rows after a refusal: %+v, %v", rows, err)
	}
}

// A host pack starts only in an environment on AWS, the only target that makes its machine.
func TestAHostPackStartsOnAWSOnly(t *testing.T) {
	o := repositoryStart(t, "apps/paperboat")
	o.addToCatalog(catalogPack{pack: packtest.Host(t)})
	o.starting = append(o.starting, "ledger")
	for cloud, want := range map[string]string{"local": "the environment local is on the " +
		"target local", "aws": ""} {
		orch := &orchestrator.Orchestrator{DB: storetest.Open(t), Clock: fixedClock{},
			Envs: map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: cloud}}}
		packs, err := environmentPacks(orch, o)
		if want == "" && (err != nil || len(packs) != 2) {
			t.Errorf("%s: %+v, %v", cloud, packs, err)
		}
		if want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: error %v, want %q", cloud, err, want)
		}
	}
}

// The platform repository of an environment with two packs has the deploy files and the
// layer files of both, and each pack gets its releases repository.
func TestTheForgeOfTwoPacksHasTheFilesOfBoth(t *testing.T) {
	db := storetest.Open(t)
	o := repositoryStart(t, "apps/paperboat", "packs/nginx")
	packs, err := environmentPacks(&orchestrator.Orchestrator{DB: db, Clock: fixedClock{}}, o)
	if err != nil {
		t.Fatal(err)
	}
	f := forge.New(db)
	if err := seedForge(f, o.source, packs, approvalSeed{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"apps/paperboat/chart/Chart.yaml", "apps/nginx/chart/Chart.yaml",
		"apps/nginx/releases/1.30.5.json", "platform/stacks/aws/50-app/app-paperboat.tf",
		"platform/stacks/aws/50-app/app-nginx.tf", "platform/stacks/local/40-platform/moved.tf"} {
		if _, err := f.ReadFile(orchestrator.PlatformRepo, "main", path); err != nil {
			t.Errorf("the platform repository has no %s: %v", path, err)
		}
	}
	vars, err := f.ReadFile(orchestrator.PlatformRepo, "main",
		"platform/stacks/local/40-platform/terraform.tfvars")
	if err != nil || !strings.Contains(vars, `["paperboat", "nginx"]`) {
		t.Errorf("40-platform names %q, %v", vars, err)
	}
	repos, err := f.Repos()
	if err != nil || !slices.Contains(repos, "paperboat") || !slices.Contains(repos, "nginx") {
		t.Errorf("repositories %v, %v", repos, err)
	}
	// The next start with the same packs brings no update of the platform code.
	orch := &orchestrator.Orchestrator{DB: db, Audit: audit.New(db, fixedClock{}), Forge: f,
		Clock: fixedClock{}, App: packs[0].Pack,
		Envs: map[string]orchestrator.EnvConfig{"local": localEnv}}
	if updates, err := platformUpdates(orch, o.source, packs, "local",
		approvalSeed{}); err != nil ||
		len(updates) != 0 {
		t.Errorf("a start with the same packs: %+v, %v", updates, err)
	}
}

func TestEachPackOfTheEnvironmentIsInTheAuditLogOnce(t *testing.T) {
	db := storetest.Open(t)
	log := audit.New(db, fixedClock{})
	o := repositoryStart(t, "apps/paperboat", "packs/nginx")
	packs, err := environmentPacks(&orchestrator.Orchestrator{DB: db, Clock: fixedClock{}}, o)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := recordPacks(db, log, o, packs); err != nil {
			t.Fatal(err)
		}
	}
	events, err := log.Query(audit.Filter{Types: []string{packLoadedKey}})
	if err != nil || len(events) != 2 || events[0].Data["name"] != "paperboat" ||
		events[1].Data["name"] != "nginx" {
		t.Errorf("events %+v, %v", events, err)
	}
}
