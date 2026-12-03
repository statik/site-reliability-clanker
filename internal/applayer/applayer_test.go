package applayer_test

import (
	"bytes"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

var update = flag.Bool("update", false, "write the generated files of the example pack into "+
	"platform/ of the checkout")

// platformTree returns the platform directory of the checkout.
func platformTree(t *testing.T) string {
	t.Helper()
	return filepath.Join(packtest.Root(t), "platform")
}

// placed returns the packs as a new environment installs them.
func placed(packs ...pack.Pack) []applayer.Installed { return applayer.Place(packs) }

// The files of the example pack are committed, so that CI can validate the stacks. They
// must be what the seed of an environment with the example pack writes. Run the test with
// -update to write them.
func TestTheCommittedFilesOfTheExamplePackAreTheGeneratedFiles(t *testing.T) {
	dir := platformTree(t)
	files, err := applayer.Files(placed(packtest.Example(t)), os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 4*len(pack.Clouds) {
		t.Errorf("%d files for %d targets, want 4 for each", len(files), len(pack.Clouds))
	}
	for name, want := range files {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if *update {
			if err := os.WriteFile(file, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("platform/%s is not the generated file (%v); run go test "+
				"./internal/applayer -run Committed -update\n got:\n%s\nwant:\n%s", name, err,
				got, want)
		}
	}
	checkFormat(t, files)
}

// checkFormat runs `tofu fmt -check` on each generated .tf and .tfvars file when tofu is
// installed. The CI job of the Go tests has no tofu; the job of the platform checks the
// committed files of the example pack with `tofu fmt -check -recursive platform`.
func checkFormat(t *testing.T, files map[string][]byte) {
	t.Helper()
	tofu, err := exec.LookPath("tofu")
	if err != nil {
		t.Log("tofu is not installed: the format of the generated files is not checked")
		return
	}
	dir := t.TempDir()
	for name, data := range files {
		file := filepath.Join(dir, strings.ReplaceAll(name, "/", "_"))
		if err := os.WriteFile(file, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command(tofu, "fmt", "-check", "-diff", dir).CombinedOutput()
	if err != nil {
		t.Errorf("tofu fmt -check: %v\n%s", err, out)
	}
}

// platformWith returns a platform tree with the tfvars files of the stacks of the given
// targets.
func platformWith(clouds ...string) fstest.MapFS {
	tree := fstest.MapFS{}
	for _, cloud := range clouds {
		tree["stacks/"+cloud+"/50-app/terraform.tfvars"] = &fstest.MapFile{
			Data: []byte("env_name = \"" + cloud + "\"\nold_version = \"1.0.0\"\n")}
		tree["stacks/"+cloud+"/40-platform/terraform.tfvars"] = &fstest.MapFile{
			Data: []byte("env_name    = \"" + cloud + "\"\npacks       = [\"paperboat\"]\n" +
				"public_port = 8088\n")}
	}
	return tree
}

func TestTheLayerOfASecondPackHasItsNames(t *testing.T) {
	harbor := packtest.Second(t)
	files, err := applayer.Files(placed(harbor), os.DirFS(platformTree(t)))
	if err != nil {
		t.Fatal(err)
	}
	app := string(files["stacks/aws/50-app/app-harbor.tf"])
	for _, want := range []string{
		`variable "harbor_release" {`,
		`condition     = can(regex("^[0-9]+\\.[0-9]+\\.[0-9]+(-[a-z][a-z0-9]*)?$", ` +
			`var.harbor_release))`,
		`variable "gateway_replicas" {`,
		`condition     = var.gateway_replicas >= 1 && var.gateway_replicas <= 4 && ` +
			`floor(var.gateway_replicas) == var.gateway_replicas`,
		`error_message = "gateway_replicas must be a whole number from 1 to 4."`,
		"variable \"jobs_enabled\" {\n  type        = bool\n",
		`module "app_harbor" {`,
		`name            = "harbor"`,
		`version         = var.harbor_release`,
		`values          = true`, `extras          = true`, `records         = false`,
		`timeout_seconds = 600`,
		`secrets         = ["admin-password"]`,
		`"gateway.replicaCount" = tostring(var.gateway_replicas)`,
		`"jobservice.enabled"   = tostring(var.jobs_enabled)`,
		`service         = "harbor-ui"`, `paths           = ["/api", "/v2"]`,
		`timeout_seconds = 0`, `hostname        = true`, `wildcard        = false`,
		`namespace           = "harbor"`, `workloads_namespace = "harbor-workloads"`,
		`secret_name         = "harbor-db"`, `shared_volume_claim = "harbor-shared"`,
		`pack_dir    = "${path.root}/../../../../apps/harbor"`,
		`output "harbor_url" {`, "value       = module.app_harbor.url",
		`output "harbor_release" {`,
		"moved {\n  from = module.app\n  to   = module.app_harbor\n}",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("app-harbor.tf has no %q:\n%s", want, app)
		}
	}
	if strings.Contains(app, "paperboat") {
		t.Errorf("app-harbor.tf names the example pack:\n%s", app)
	}
	vars := string(files["stacks/local/50-app/terraform.tfvars"])
	want := "env_name         = \"local\"\nharbor_release   = \"3.4.0\"\n" +
		"gateway_replicas = 2\njobs_enabled     = false\n"
	if vars != want {
		t.Errorf("terraform.tfvars of local 50-app\n got %q\nwant %q", vars, want)
	}
	platform := string(files["stacks/local/40-platform/terraform.tfvars"])
	if !strings.Contains(platform, "packs                = [\"harbor\"]\n"+
		"workloads_namespaces = [\"harbor\"]\npublic_port          = 8088\n") {
		t.Errorf("terraform.tfvars of local 40-platform:\n%s", platform)
	}
	checkFormat(t, files)
}

// Two packs of an environment each get their file. Only the file of the first one moves
// the module of the layout of one pack, and the tfvars files have the lines of both.
func TestTwoPacksEachHaveTheirFileAndTheirLines(t *testing.T) {
	nginx := packtest.Source(t, "packs/nginx")
	files, err := applayer.Files(placed(packtest.Example(t), nginx), os.DirFS(platformTree(t)))
	if err != nil {
		t.Fatal(err)
	}
	first := string(files["stacks/local/50-app/app-paperboat.tf"])
	second := string(files["stacks/local/50-app/app-nginx.tf"])
	if !strings.Contains(first, "to   = module.app_paperboat") ||
		strings.Contains(second, "moved {") {
		t.Errorf("only the first pack moves module.app:\n%s\n%s", first, second)
	}
	// nginx asks for no host name, and the example pack has the address of the gateway.
	if !strings.Contains(first, "hostname        = false") ||
		!strings.Contains(second, "hostname        = true") {
		t.Errorf("the second pack with no host name of its own gets one:\n%s\n%s", first,
			second)
	}
	vars := string(files["stacks/local/50-app/terraform.tfvars"])
	for _, want := range []string{"paperboat_version = \"1.0.0\"", "loadgen_enabled   = true",
		"nginx_version     = \"1.30.5\"", "nginx_server_tokens = false"} {
		if !strings.Contains(strings.Join(strings.Fields(vars), " "),
			strings.Join(strings.Fields(want), " ")) {
			t.Errorf("terraform.tfvars of local 50-app has no %q:\n%s", want, vars)
		}
	}
	platform := string(files["stacks/local/40-platform/terraform.tfvars"])
	if !strings.Contains(platform, `packs       = ["paperboat", "nginx"]`) ||
		strings.Contains(platform, "workloads_namespaces") {
		t.Errorf("terraform.tfvars of local 40-platform:\n%s", platform)
	}
	moved := string(files["stacks/local/40-platform/moved.tf"])
	if strings.Count(moved, "moved {") != 9 || !strings.Contains(moved,
		`to   = module.platform.module.pack["paperboat"].random_password.database`) {
		t.Errorf("moved.tf of local 40-platform:\n%s", moved)
	}
	checkFormat(t, files)
}

func TestTheRouteOfEachPackIsChosenWhenItIsAdded(t *testing.T) {
	example, nginx, harbor := packtest.Example(t), packtest.Source(t, "packs/nginx"),
		packtest.Second(t)
	routes := func(packs []applayer.Installed) []bool {
		hostnames := []bool{}
		for _, p := range packs {
			hostnames = append(hostnames, p.Hostname)
		}
		return hostnames
	}
	for name, tc := range map[string]struct {
		packs []pack.Pack
		want  []bool
	}{
		"one pack":                    {[]pack.Pack{example}, []bool{false}},
		"two packs with no host name": {[]pack.Pack{example, nginx}, []bool{false, true}},
		"a pack with a host name first": {[]pack.Pack{harbor, nginx, example},
			[]bool{false, false, true}},
		"the pack with a host name last": {[]pack.Pack{nginx, harbor}, []bool{false, false}},
	} {
		if got := routes(applayer.Place(tc.packs)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: the core gives the host names %v, want %v", name, got, tc.want)
		}
	}
	// The removal of the pack with the address of the gateway changes no other route.
	installed := applayer.Place([]pack.Pack{example, nginx})[1:]
	if next := applayer.Next(installed, harbor); next.Hostname {
		t.Errorf("a pack that asks for a host name has it from its manifest: %+v", next)
	}
	if next := applayer.Next(installed, example); next.Hostname {
		t.Errorf("a pack with no host name gets the address of the gateway when no other "+
			"pack has it: %+v", next)
	}
}

func TestTheMovesOfAWSAlsoMoveTheRolesOfTheIdentities(t *testing.T) {
	aws, err := applayer.MovedTF("aws", "paperboat")
	if err != nil {
		t.Fatal(err)
	}
	local, err := applayer.MovedTF("local", "paperboat")
	if err != nil {
		t.Fatal(err)
	}
	want := "moved {\n  from = kubernetes_role_v1.runbook\n" +
		"  to   = kubernetes_role_v1.runbook[\"paperboat\"]\n}"
	if !strings.Contains(string(aws), want) || strings.Contains(string(local), want) {
		t.Errorf("moved.tf of aws:\n%s\nof local:\n%s", aws, local)
	}
	checkFormat(t, map[string][]byte{"aws.tf": aws, "local.tf": local})
}

// The line workloads_namespaces is in the file of 40-platform once when a pack asks for the
// namespace, and not at all when none does, whatever the file had before.
func TestTheWorkloadsLineOfThePlatformFollowsThePacks(t *testing.T) {
	before := "env_name = \"local\"\npacks = [\"x\"]\nworkloads_namespaces   = [\"x\"]\n" +
		"public_port = 8088\nworkloads_namespaces = []"
	for name, tc := range map[string]struct {
		packs []pack.Pack
		want  string
	}{
		"a pack with the namespace": {[]pack.Pack{packtest.Example(t), packtest.Second(t)},
			"env_name             = \"local\"\npacks                = [\"paperboat\", \"harbor\"]\n" +
				"workloads_namespaces = [\"harbor\"]\npublic_port          = 8088\n"},
		"no pack with it": {[]pack.Pack{packtest.Example(t)}, "env_name    = \"local\"\n" +
			"packs       = [\"paperboat\"]\npublic_port = 8088\n"},
	} {
		got, err := applayer.PlatformVars(placed(tc.packs...), []byte(before))
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: %v\n got %q\nwant %q", name, err, got, tc.want)
		}
		checkFormat(t, map[string][]byte{"40-platform.tfvars": got})
	}
}

func TestAPackWithRecordsSaysSo(t *testing.T) {
	files, err := applayer.Files(placed(packtest.SecondWithRecords(t)), platformWith("local"))
	if err != nil {
		t.Fatal(err)
	}
	if app := string(files["stacks/local/50-app/app-harbor.tf"]); !strings.Contains(app,
		"records         = true") {
		t.Errorf("app-harbor.tf of a pack with records:\n%s", app)
	}
}

func TestTheFilesAreOnlyThoseOfTheTargetsInThePlatform(t *testing.T) {
	files, err := applayer.Files(placed(packtest.Second(t)), platformWith("local", "gcp"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{
		"stacks/gcp/40-platform/moved.tf", "stacks/gcp/40-platform/terraform.tfvars",
		"stacks/gcp/50-app/app-harbor.tf", "stacks/gcp/50-app/terraform.tfvars",
		"stacks/local/40-platform/moved.tf", "stacks/local/40-platform/terraform.tfvars",
		"stacks/local/50-app/app-harbor.tf", "stacks/local/50-app/terraform.tfvars",
	}
	if !slices.Equal(names, want) {
		t.Errorf("files\n got %v\nwant %v", names, want)
	}
	// The tfvars keep the core line env_name and lose the line of another pack.
	if vars := string(files["stacks/gcp/50-app/terraform.tfvars"]); strings.Contains(vars,
		"old_version") || !strings.Contains(vars, `env_name         = "gcp"`) {
		t.Errorf("terraform.tfvars of gcp 50-app:\n%s", vars)
	}
}

func TestThePlatformWithoutTheLayerOrThePacksLineIsAnError(t *testing.T) {
	harbor := placed(packtest.Second(t))
	if _, err := applayer.Files(harbor, fstest.MapFS{"CONTRACT.md": {}}); err == nil ||
		!strings.Contains(err.Error(), "no stack of the layer of the packs 50-app") {
		t.Errorf("no stack: %v", err)
	}
	for name, text := range map[string]string{
		"no line":   "public_port = 80\n",
		"two lines": "packs = [\"a\"]\npacks = [\"b\"]\n",
	} {
		tree := platformWith("aws")
		tree["stacks/aws/40-platform/terraform.tfvars"] = &fstest.MapFile{Data: []byte(text)}
		if _, err := applayer.Files(harbor, tree); err == nil ||
			!strings.Contains(err.Error(), "packs = [...]") {
			t.Errorf("%s: %v", name, err)
		}
	}
	tree := platformWith("azure")
	delete(tree, "stacks/azure/50-app/terraform.tfvars")
	tree["stacks/azure/50-app/main.tf"] = &fstest.MapFile{Data: []byte("# main\n")}
	if _, err := applayer.Files(harbor, tree); err == nil ||
		!strings.Contains(err.Error(), "stacks/azure/50-app/terraform.tfvars") {
		t.Errorf("no tfvars: %v", err)
	}
	if _, err := applayer.Files(nil, platformWith("local")); err == nil {
		t.Error("an environment with no pack has files")
	}
}

func TestThePacksOfAnEnvironmentDeployInOneLayer(t *testing.T) {
	other := packtest.Second(t)
	other.Layer = "60-more"
	_, err := applayer.Files([]applayer.Installed{{Pack: packtest.Example(t)}, {Pack: other}},
		platformWith("local"))
	if err == nil || !strings.Contains(err.Error(), "harbor has 60-more") {
		t.Errorf("packs in two layers: %v", err)
	}
}

// The layers of a host pack are not built yet, so no generated file may install one with
// the code of a Helm pack.
func TestAHostPackGetsNoFileYet(t *testing.T) {
	host := packtest.Example(t)
	host.Deploy.Kind = pack.DeployHost
	_, err := applayer.AppTF(applayer.Installed{Pack: host}, true)
	if err == nil || !strings.Contains(err.Error(), "deploy.kind host are not built yet") {
		t.Fatalf("error %v, want the host pack refused", err)
	}
}

func TestThePlatformTreeHasTheGeneratedFilesInPlace(t *testing.T) {
	source := platformWith("local")
	source["modules/shared/app/run.sh"] = &fstest.MapFile{Data: []byte("#!/bin/sh\n"),
		Mode: 0o755}
	source["stacks/local/50-app/app-harbor.tf"] = &fstest.MapFile{Data: []byte("# old\n")}
	harbor := placed(packtest.Second(t))
	tree, err := applayer.Platform(harbor, source)
	if err != nil {
		t.Fatal(err)
	}
	files, err := applayer.Files(harbor, source)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		if got, err := fs.ReadFile(tree, name); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is not the generated file: %v", name, err)
		}
	}
	if info, err := fs.Stat(tree, "modules/shared/app/run.sh"); err != nil ||
		info.Mode() != 0o755 {
		t.Errorf("the other files of the tree keep their mode: %v, %v", info, err)
	}
	want := []string{"modules/shared/app/run.sh", "stacks/local/40-platform/moved.tf",
		"stacks/local/40-platform/terraform.tfvars", "stacks/local/50-app/app-harbor.tf",
		"stacks/local/50-app/terraform.tfvars"}
	if listed := walk(t, tree); !slices.Equal(listed, want) {
		t.Errorf("the tree lists\n%v\nwant\n%v", listed, want)
	}
	if err := fstest.TestFS(tree, want...); err != nil {
		t.Error(err)
	}
}

// The source files have the generated file of the example pack, and the layout of one pack
// had app.tf. The tree of an environment without the example pack has neither.
func TestThePlatformTreeHasNoFileOfAPackThatIsNotInstalled(t *testing.T) {
	source := platformWith("aws")
	source["stacks/aws/50-app/app-paperboat.tf"] = &fstest.MapFile{Data: []byte("# pb\n")}
	source["stacks/aws/50-app/app.tf"] = &fstest.MapFile{Data: []byte("# one pack\n")}
	source["stacks/aws/50-app/main.tf"] = &fstest.MapFile{Data: []byte("# main\n")}
	tree, err := applayer.Platform(placed(packtest.Second(t)), source)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(tree, "stacks/aws/50-app")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{"app-harbor.tf", "main.tf", applayer.VarsFile}; !slices.Equal(names,
		want) {
		t.Errorf("stacks/aws/50-app lists %v, want %v", names, want)
	}
	for _, name := range []string{"app-paperboat.tf", "app.tf"} {
		if _, err := fs.Stat(tree, "stacks/aws/50-app/"+name); err == nil {
			t.Errorf("the tree has %s", name)
		}
	}
}

// walk returns the files of a tree, sorted.
func walk(t *testing.T, tree fs.FS) []string {
	t.Helper()
	listed := []string{}
	if err := fs.WalkDir(tree, ".", func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			listed = append(listed, name)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return listed
}
