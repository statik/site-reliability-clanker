package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/packstore"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC) }

func packCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runPack(context.Background(), args, &out)
	return out.String(), err
}

func TestPackValidatePrintsOneLineForEachCheck(t *testing.T) {
	out, err := packCommand(t, "validate", filepath.Join(packtest.Root(t), "apps", "paperboat"))
	if err != nil {
		t.Fatalf("the example pack is not correct: %v\n%s", err, out)
	}
	for _, want := range []string{"ok    manifest: paperboat ", "ok    runbooks: db-backup, ",
		"ok    eval cases: investigator_diagnosis", "ok    hash: sha256 "} {
		if !strings.Contains(out, want) {
			t.Errorf("the output has no line %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "ok    ") {
			t.Errorf("a line of a correct pack does not start with ok: %q", line)
		}
	}
	second, err := packCommand(t, "validate", filepath.Join(packtest.SecondSource(t), "harbor"))
	if err != nil || !strings.Contains(second, "ok    eval cases: none") {
		t.Errorf("the second pack: %v\n%s", err, second)
	}
}

// validate says for each generated input whether the dashboard checks it with a sign-in.
func TestPackValidateSaysHowTheDashboardChecksAGeneratedInput(t *testing.T) {
	for dir, want := range map[string]string{
		"coder": "admin-password (Admin password, made by the core, clanker password --pack " +
			"coder, shown after POST /api/v2/users/login signs in as admin@example.com " +
			"(status 201))",
		"connect": "admin-password (Admin password, made by the core, clanker password " +
			"--pack connect, shown without a check)",
	} {
		out, err := packCommand(t, "validate", filepath.Join(packtest.Root(t), "packs", dir))
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%s: %v, the output has no %q:\n%s", dir, err, want, out)
		}
	}
}

func TestPackValidatePrintsTheVersionSource(t *testing.T) {
	out, err := packCommand(t, "validate", filepath.Join(packtest.Root(t), "apps", "paperboat"))
	if err != nil || !strings.Contains(out, "ok    version: http-json /api/version\n") {
		t.Errorf("the example pack: %v\n%s", err, out)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(packtest.SecondSource(t), "harbor"))); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "pack.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	httpSource := `"app_version": {"source": "http-json", "path": "/api/version"}`
	if !bytes.Contains(raw, []byte(httpSource)) {
		t.Fatalf("the second pack has no line %s", httpSource)
	}
	raw = bytes.Replace(raw, []byte(httpSource),
		[]byte(`"app_version": {"source": "image", "component": "api"}`), 1)
	if err := os.WriteFile(manifest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = packCommand(t, "validate", dir)
	want := "ok    version: image, the tag of each instance of api, from the collector\n"
	if err != nil || !strings.Contains(out, want) {
		t.Errorf("a pack with the source image: %v\n%s", err, out)
	}
}

// hostPackFiles are the files of a pack of deploy.kind host (docs/PACKS.md part E).
var hostPackFiles = map[string]string{
	"pack.json": `{"schema": 2, "name": "ledger", "title": "Ledger", "version": "0.1.0",
  "description": "A test application on a host.", "layer": "50-app",
  "version_variable": "ledger_version", "url_output": "ledger_url",
  "releases": {"repository": "ledger", "directory": "releases", "first": "4.2.1"},
  "deploy": {"kind": "host",
    "host": {"os": "ubuntu-24.04", "port": 3939, "instance_type": "r7g.large",
      "data": {"path": "/var/lib/ledger", "size_gb": 100},
      "files": [{"source": "host/ledger.conf", "path": "/etc/ledger/ledger.conf",
        "mode": "0600"}],
      "hooks": {"after_start": "host/after-start.sh"},
      "database_password_variable": "LEDGER_DATABASE_PASSWORD",
      "install_environment": {"RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION": "1"}},
    "inputs": [{"key": "license-file", "title": "Licence file", "kind": "file",
      "group": "license"}],
    "optional_groups": [{"group": "license", "title": "Give it later"}],
    "route": {"hostname": true}, "timeout_seconds": 1800},
  "components": [{"name": "server", "runtime": "systemd", "unit": "ledger.service"}],
  "checks": [{"name": "ping", "kind": "http", "path": "/ping", "primary": true}],
  "app_version": {"source": "layer"},
  "diagnostics": [{"read": "logs", "component": "server", "lines": 60}],
  "topology": {"edges": [["lb", "server"]]}}`,
	"releases/4.2.1.md": "# Ledger 4.2.1\n",
	"releases/4.2.1.json": `{"packages": [{"name": "ledger", "arch": "arm64",
  "url": "https://packages.example.com/pool/ledger_4.2.1_arm64.deb",
  "sha256": "712e07c1ff3ab7049fd8f32b931112145aca25d45bbdad225dcfc9933061c61c"}],
  "schema_change": true}`,
	"host/ledger.conf":    "Address = @@SERVER_ADDRESS@@\n",
	"host/after-start.sh": "#!/usr/bin/env bash\n",
}

// A host pack is correct, and validate shows what goes onto the host, the optional licence,
// and that it cannot be installed yet.
func TestPackValidateDescribesAHostPack(t *testing.T) {
	dir := t.TempDir()
	for name, text := range hostPackFiles {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := packCommand(t, "validate", dir)
	if err != nil {
		t.Fatalf("the host pack is not correct: %v\n%s", err, out)
	}
	for _, want := range []string{
		"ok    host: ubuntu-24.04 on r7g.large (arm64), port 3939, data volume of 100 GiB",
		"the hook host/after-start.sh as root after each start, the database password in " +
			"LEDGER_DATABASE_PASSWORD, install variables " +
			"RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1",
		"ok    optional inputs: license-file (Licence file, file, with Add or Give a " +
			"licence), or Give it later with no value",
		"ok    install: on the target aws only; the step licence brings a licence file or " +
			"key that the core wrote into the parameters of the host; the route is not built",
		"ok    version: layer, the version output of the layer",
		"712e07c1ff3ab7049fd8f32b931112145aca25d45bbdad225dcfc9933061c61c, schema change",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output has no %q:\n%s", want, out)
		}
	}
}

func TestPackValidateFailsForAPackThatIsNotCorrect(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(packtest.SecondSource(t), "harbor"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "jobs", "restart-component.sh")); err != nil {
		t.Fatal(err)
	}
	out, err := packCommand(t, "validate", dir)
	if err == nil || !strings.HasPrefix(out, "FAIL  ") || !strings.Contains(out, "no script") {
		t.Errorf("error %v, output %q", err, out)
	}
	if out, err := packCommand(t, "validate", filepath.Join(dir, "nothing")); err == nil ||
		!strings.Contains(out, "FAIL") {
		t.Errorf("a directory that does not exist: %v, %q", err, out)
	}
	_, err = packCommand(t, "sign")
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("a command that does not exist: %v", err)
	}
}

// packRepository returns a git repository with the second pack at its root and the tag.
func packRepository(t *testing.T, tag string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(packtest.SecondSource(t), "harbor"))); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "."},
		{"-c", "user.name=test", "-c", "user.email=test@example.com", "-c",
			"commit.gpgsign=false", "commit", "--quiet", "-m", "The pack"},
		{"-c", "tag.gpgsign=false", "tag", tag}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

func TestAnImportedPackStartsTheControlPlane(t *testing.T) {
	repo, data := packRepository(t, "v0.1.0"), t.TempDir()
	out, err := packCommand(t, "import", repo, "--tag", "v0.1.0", "--data", data)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	dir := filepath.Join(data, "packs", "harbor", "0.1.0")
	for _, want := range []string{"pack     harbor 0.1.0 imported", "source   " + repo + " tag v0.1.0",
		"sha256   ", "start    clanker up --pack " + dir} {
		if !strings.Contains(out, want) {
			t.Errorf("the output has no %q:\n%s", want, out)
		}
	}
	if _, err := packCommand(t, "import", repo, "--data", data); err == nil {
		t.Error("an import with no tag did not fail")
	}
	// The pack of a start can be a directory outside the source files.
	o := options{sourceDir: packtest.Root(t), source: os.DirFS(packtest.Root(t)),
		packDirs: packFlags{dir}}
	if err := locatePacks(&o); err != nil {
		t.Fatal(err)
	}
	entry := o.catalogPack(o.app.Name)
	if o.app.Name != "harbor" || entry.disk != dir || entry.origin.Source != repo ||
		entry.origin.Tag != "v0.1.0" {
		t.Fatalf("pack %q on %q from %+v", o.app.Name, entry.disk, entry.origin)
	}
	db := storetest.Open(t)
	f := forge.New(db)
	if err := seedForge(f, o.source, placedPacks(t, o), approvalSeed{}); err != nil {
		t.Fatal(err)
	}
	for repository, path := range map[string]string{
		orchestrator.PlatformRepo: "apps/harbor/chart/Chart.yaml",
		orchestrator.RunbooksRepo: "jobs/harbor/restart-component.sh",
		"harbor":                  "notes/3.4.0.md",
	} {
		if _, err := f.ReadFile(repository, "main", path); err != nil {
			t.Errorf("%s has no %s: %v", repository, path, err)
		}
	}
	if _, err := f.ReadFile(orchestrator.RunbooksRepo, "main", "policy/tier.rego"); err != nil {
		t.Errorf("the runbooks repository lost the policy of the core: %v", err)
	}
	log := audit.New(db, fixedClock{})
	for range 2 {
		if err := recordPack(db, log, o.env, entry); err != nil {
			t.Fatal(err)
		}
	}
	events, err := log.Query(audit.Filter{Types: []string{packLoadedKey}})
	if err != nil || len(events) != 1 {
		t.Fatalf("%d events for two starts with the same pack, %v", len(events), err)
	}
	data0 := events[0].Data
	if data0["name"] != "harbor" || data0["tag"] != "v0.1.0" || data0["source"] != repo ||
		data0["sha256"] != entry.origin.SHA256 {
		t.Errorf("the event has %v", data0)
	}
}

func TestThePackOfTheSourceFilesIsBuiltIn(t *testing.T) {
	root := packtest.Root(t)
	o := options{sourceDir: root, source: os.DirFS(root)}
	if err := locatePacks(&o); err != nil {
		t.Fatal(err)
	}
	entry := o.catalogPack(o.app.Name)
	if entry.origin.Source != packstore.BuiltIn || len(entry.origin.SHA256) != 64 ||
		entry.disk != filepath.Join(root, "apps", o.app.Name) {
		t.Errorf("pack on %q from %+v", entry.disk, entry.origin)
	}
	named := options{sourceDir: root, source: os.DirFS(root),
		packDirs: packFlags{"apps/" + o.app.Name}}
	if err := locatePacks(&named); err != nil ||
		named.catalogPack(o.app.Name).origin != entry.origin {
		t.Errorf("--pack with a directory of the source files: %+v, %v",
			named.catalogPack(o.app.Name).origin, err)
	}
}
