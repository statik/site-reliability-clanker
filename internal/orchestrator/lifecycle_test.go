package orchestrator

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// packsOrchestrator has the local environment with the example pack installed and its
// layers on main as a seed writes them, the catalog of the repository, the layer of the
// platform applied with the domain, and the demo users.
func packsOrchestrator(t *testing.T, domain string) *Orchestrator {
	t.Helper()
	o, _ := cloudOrchestrator(t, localEnv, nil)
	root := packtest.Root(t)
	o.PlatformSource = os.DirFS(filepath.Join(root, "platform"))
	o.Catalog = map[string]CatalogPack{}
	packs, problems := pack.Catalog(os.DirFS(root))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	for _, p := range packs {
		o.Catalog[p.Name] = CatalogPack{Pack: p, Origin: "built in"}
	}
	example := o.Catalog["paperboat"].Pack
	tree, err := applayer.Platform(applayer.Place([]pack.Pack{example}), o.PlatformSource)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, name := range []string{"stacks/local/50-app/terraform.tfvars",
		"stacks/local/40-platform/terraform.tfvars", "stacks/aws/50-app/terraform.tfvars",
		"stacks/aws/40-platform/terraform.tfvars"} {
		data, err := fs.ReadFile(tree, name)
		if err != nil {
			t.Fatal(err)
		}
		files["platform/"+name] = string(data)
	}
	// An upgrade on main set the version of the example pack.
	files["platform/stacks/local/50-app/terraform.tfvars"] = strings.Replace(
		files["platform/stacks/local/50-app/terraform.tfvars"], `"1.0.0"`, `"1.1.0"`, 1)
	if _, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "main",
		Author: "test", Message: "Seed the layers", Files: files}); err != nil {
		t.Fatal(err)
	}
	if err := o.AddInstalledPack(InstalledPack{Env: "local", Name: "paperboat"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(o.DB, "local", pack.TargetsLayer,
		map[string]any{"app_domain": domain}, "then"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DB.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice', 'approver', 'alice@example.com'),
		('dave', 'Dave', 'viewer', 'dave@example.com')`); err != nil {
		t.Fatal(err)
	}
	return o
}

// pullFiles returns the files of the head of the pull request of a work item, and the
// paths that it changes.
func pullFiles(t *testing.T, o *Orchestrator, wi WorkItem) (map[string]string, []string) {
	t.Helper()
	pr, err := o.Forge.Pull(wi.PRID)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := o.Forge.ChangedPaths(PlatformRepo, pr.BaseCommit, pr.HeadCommit)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, path := range paths {
		if text, err := o.Forge.ReadFile(PlatformRepo, pr.HeadCommit, path); err == nil {
			files[path] = text
		}
	}
	return files, paths
}

func TestTheAdditionOfAPackIsAPullRequestWithItsFiles(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	wi, err := o.AddPack(context.Background(), "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if wi.Kind != KindPackAdd || !slices.Equal(wi.Packs, []string{"nginx"}) ||
		!slices.Equal(wi.Layers, []string{"40-platform", "50-app"}) {
		t.Fatalf("work item %+v", wi)
	}
	files, paths := pullFiles(t, o, wi)
	for _, want := range []string{"apps/nginx/chart/Chart.yaml", "apps/nginx/releases/1.30.5.json",
		"platform/stacks/local/50-app/app-nginx.tf", "platform/stacks/aws/50-app/app-nginx.tf"} {
		if !slices.Contains(paths, want) {
			t.Errorf("the pull request does not add %s: %v", want, paths)
		}
	}
	vars := files["platform/stacks/local/50-app/terraform.tfvars"]
	if !strings.Contains(vars, `paperboat_version   = "1.1.0"`) ||
		!strings.Contains(vars, `nginx_version       = "1.30.5"`) {
		t.Errorf("the lines of the layer keep the upgrade of main and add the new pack:\n%s",
			vars)
	}
	platform := files["platform/stacks/local/40-platform/terraform.tfvars"]
	if !strings.Contains(platform, `["paperboat", "nginx"]`) {
		t.Errorf("40-platform names both packs:\n%s", platform)
	}
	if file := files["platform/stacks/local/50-app/app-nginx.tf"]; !strings.Contains(file,
		"hostname        = true") || strings.Contains(file, "moved {") {
		t.Errorf("the second pack has a host name and no move:\n%s", file)
	}
	if slices.ContainsFunc(paths, func(p string) bool {
		return strings.HasPrefix(p, "apps/paperboat/")
	}) {
		t.Errorf("the addition changes the deploy files of the installed pack: %v", paths)
	}
	// While the addition is open, a second one changes the same layers and waits.
	if _, err := o.AddPack(context.Background(), "local", "keycloak", "alice"); !errors.Is(err,
		ErrConflict) || !strings.Contains(err.Error(), wi.ID) {
		t.Errorf("a second addition while the first is open: %v", err)
	}
}

// A host pack is added on AWS only. Its pull request brings host/ of the pack, the module
// of its steps and its machine in the stacks of AWS, and nothing for the other targets.
func TestAHostPackIsAddedOnAWSOnly(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	o.Catalog["ledger"] = CatalogPack{Pack: packtest.Host(t), Origin: "built in"}
	if reason, err := o.AddCheck("local", "ledger"); err != nil ||
		!strings.Contains(reason, "only the layers of the target aws make; local is on the "+
			"target local") {
		t.Errorf("a host pack on the local target: %q, %v", reason, err)
	}
	o.Envs["local"] = EnvConfig{Name: "local", Cloud: "aws"}
	wi, err := o.AddPack(context.Background(), "local", "ledger", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	files, paths := pullFiles(t, o, wi)
	for _, want := range []string{"apps/ledger/host/ledger.conf",
		"apps/ledger/host/after-start.sh", "apps/ledger/releases/4.2.1.json",
		"platform/stacks/aws/50-app/app-ledger.tf"} {
		if !slices.Contains(paths, want) {
			t.Errorf("the pull request does not add %s: %v", want, paths)
		}
	}
	if slices.Contains(paths, "platform/stacks/local/50-app/app-ledger.tf") ||
		strings.Contains(files["platform/stacks/local/40-platform/terraform.tfvars"], "ledger") {
		t.Errorf("the local target gets the host pack: %v", paths)
	}
	if platform := files["platform/stacks/aws/40-platform/terraform.tfvars"]; !strings.Contains(
		platform, `hosts       = { "ledger" = { instance_type = "r7g.large", data_gb = 100 } }`) {
		t.Errorf("40-platform on AWS has no machine for the host pack:\n%s", platform)
	}
}

func TestAnAdditionThatCannotWorkIsRefused(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	ctx := context.Background()
	if _, err := o.AddPack(ctx, "local", "nginx", "dave"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a viewer adds a pack: %v", err)
	}
	for name, want := range map[string]string{"paperboat": "namespace paperboat",
		"quay": "the catalog has no pack quay"} {
		if _, err := o.AddPack(ctx, "local", name, "alice"); !errors.Is(err, ErrInvalid) ||
			!strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	o.PackInputs = func(p pack.Pack) error {
		if p.Name == "nginx" {
			return errors.New("no setting has the licence")
		}
		return nil
	}
	if reason, err := o.AddCheck("local", "nginx"); err != nil ||
		!strings.Contains(reason, "no setting has the licence") {
		t.Errorf("a pack without its inputs: %q, %v", reason, err)
	}
	noDomain := packsOrchestrator(t, "")
	if reason, err := noDomain.AddCheck("local", "nginx"); err != nil ||
		!strings.Contains(reason, "no domain for the host names") {
		t.Errorf("a second pack with no domain: %q, %v", reason, err)
	}
	if items, err := o.List(); err != nil || len(items) != 0 {
		t.Errorf("a refusal made work items: %v, %v", items, err)
	}
}

func TestTheRemovalOfAPackDeletesItsFilesAndAppliesTheApplicationLayerFirst(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	ctx := context.Background()
	if _, err := o.RemovePack(ctx, "local", "paperboat", "alice"); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "last pack") {
		t.Fatalf("the removal of the last pack: %v", err)
	}
	add, err := o.AddPack(ctx, "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if err := o.mergePull(add, "merged"); err != nil {
		t.Fatal(err)
	}
	if err := o.packsMerged(ctx, add); err != nil {
		t.Fatal(err)
	}
	if err := o.setState(&add, StateDone, "test", "test"); err != nil {
		t.Fatal(err)
	}
	remove, err := o.RemovePack(ctx, "local", "nginx", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.WaitForApplies()
	if !slices.Equal(remove.Layers, []string{"50-app", "40-platform"}) {
		t.Errorf("the removal applies %v", remove.Layers)
	}
	files, paths := pullFiles(t, o, remove)
	for _, gone := range []string{"apps/nginx/chart/Chart.yaml",
		"platform/stacks/local/50-app/app-nginx.tf"} {
		if _, kept := files[gone]; kept || !slices.Contains(paths, gone) {
			t.Errorf("the removal keeps %s", gone)
		}
	}
	if vars := files["platform/stacks/local/50-app/terraform.tfvars"]; strings.Contains(vars,
		"nginx") || !strings.Contains(vars, `"1.1.0"`) {
		t.Errorf("the lines of the layer after the removal:\n%s", vars)
	}
	if err := o.packsMerged(ctx, remove); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, o, "local"); got != "paperboat:1:false" {
		t.Errorf("the packs after the removal: %s", got)
	}
}

func TestThePacksOfAChangeAreThePacksOfItsFiles(t *testing.T) {
	o := packsOrchestrator(t, "127-0-0-1.sslip.io")
	base, err := o.Forge.Head(PlatformRepo, "main")
	if err != nil {
		t.Fatal(err)
	}
	vars := "platform/stacks/local/50-app/terraform.tfvars"
	text, err := o.Forge.ReadFile(PlatformRepo, base, vars)
	if err != nil {
		t.Fatal(err)
	}
	head, err := o.Forge.Commit(forge.CommitRequest{Repo: PlatformRepo, Branch: "upgrade",
		Base: "main", Author: "test", Message: "Upgrade", Files: map[string]string{
			vars: strings.Replace(text, `"1.1.0"`, `"1.2.0"`, 1)}})
	if err != nil {
		t.Fatal(err)
	}
	wi := WorkItem{Env: "local", Commit: head, BaseCommit: base}
	for name, tc := range map[string]struct {
		paths  []string
		packs  []string
		shared bool
	}{
		"a version line": {[]string{vars}, []string{"paperboat"}, false},
		"a deploy file":  {[]string{"apps/nginx/values/values.yaml"}, []string{"nginx"}, false},
		"the generated file of a pack": {[]string{"platform/stacks/local/50-app/app-coder.tf"},
			[]string{"coder"}, false},
		"the module of the layer": {[]string{"platform/modules/shared/app/main.tf"},
			[]string{}, true},
		"a stack file": {[]string{"platform/stacks/local/50-app/main.tf"}, []string{}, true},
		"another target": {[]string{"platform/stacks/aws/50-app/app-coder.tf"},
			[]string{}, false},
	} {
		packs, shared, err := o.changeScope(wi, tc.paths)
		if err != nil || !slices.Equal(packs, tc.packs) || shared != tc.shared {
			t.Errorf("%s: packs %v, shared %t, %v", name, packs, shared, err)
		}
	}
}

func TestAPlanOfAPackThatChangesAnotherAddressFails(t *testing.T) {
	wi := WorkItem{Packs: []string{"nginx"}}
	facts := func(addresses ...string) planfacts.Facts {
		f := planfacts.Facts{}
		for _, address := range addresses {
			f.Resources = append(f.Resources, planfacts.ResourceChange{Address: address,
				Action: "update"})
		}
		return f
	}
	if err := noPacks.checkScope(wi, AppLayer,
		facts("module.app_nginx.helm_release.app")); err != nil {
		t.Errorf("a change of the module of the pack: %v", err)
	}
	err := noPacks.checkScope(wi, AppLayer, facts("module.app_nginx.helm_release.app",
		"module.app_paperboat.helm_release.app"))
	if !errors.Is(err, errOutsideScope) || !strings.Contains(err.Error(), "module.app_paperboat") {
		t.Errorf("a change of another pack: %v", err)
	}
	if err := noPacks.checkScope(WorkItem{}, AppLayer,
		facts("module.app_paperboat.x")); err != nil {
		t.Errorf("a change of shared code checks nothing: %v", err)
	}
	add := WorkItem{Kind: KindPackAdd, Packs: []string{"nginx"}}
	if err := noPacks.checkScope(add, pack.TargetsLayer, facts(
		`module.platform.module.pack["nginx"].kubernetes_namespace_v1.app`,
		"module.platform.kubernetes_config_map_v1.collector[0]",
		`kubernetes_role_v1.runbook["nginx"]`)); err != nil {
		t.Errorf("an addition in 40-platform: %v", err)
	}
	if err := noPacks.checkScope(add, pack.TargetsLayer, facts(
		"module.platform.helm_release.gateway")); !errors.Is(err, errOutsideScope) {
		t.Errorf("an addition that changes the gateway: %v", err)
	}
	if err := noPacks.checkScope(add, pack.TargetsLayer, facts(
		`module.host["nginx"].aws_instance.host`)); err != nil {
		t.Errorf("the machine of the pack in 40-platform: %v", err)
	}
	if err := noPacks.checkScope(add, pack.TargetsLayer, facts(
		`module.host["other"].aws_instance.host`)); !errors.Is(err, errOutsideScope) {
		t.Errorf("an addition that changes the machine of another pack: %v", err)
	}
}
