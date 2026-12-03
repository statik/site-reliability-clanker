package pack_test

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

const hostSHA = "712e07c1ff3ab7049fd8f32b931112145aca25d45bbdad225dcfc9933061c61c"

// hostManifest returns the manifest of a host pack, as a map that a case can change.
func hostManifest() map[string]any {
	return map[string]any{
		"schema": 2, "name": "ledger", "title": "Ledger", "version": "0.1.0",
		"description": "A test application on a host.",
		"layer":       "50-app", "version_variable": "ledger_version", "url_output": "ledger_url",
		"releases": map[string]any{"repository": "ledger", "directory": "releases",
			"first": "4.2.1"},
		"deploy": map[string]any{
			"kind": "host",
			"host": map[string]any{
				"os": "ubuntu-24.04", "port": 3939, "instance_type": "r7g.large",
				"data": map[string]any{"path": "/var/lib/ledger", "size_gb": 100},
				"files": []any{map[string]any{"source": "host/ledger.conf",
					"path": "/etc/ledger/ledger.conf", "mode": "0600"}},
				"hooks":                      map[string]any{"after_start": "host/after-start.sh"},
				"database_password_variable": "LEDGER_DATABASE_PASSWORD",
			},
			"inputs": []any{
				map[string]any{"key": "license-key", "title": "Licence key", "kind": "text",
					"group": "license"},
				map[string]any{"key": "license-file", "title": "Licence file", "kind": "file",
					"group": "license"},
			},
			"optional_groups": []any{map[string]any{"group": "license", "title": "Evaluate"}},
			"route":           map[string]any{"hostname": true, "timeout_seconds": 0},
			"timeout_seconds": 1800,
		},
		"components": []any{map[string]any{"name": "server", "runtime": "systemd",
			"unit": "ledger.service", "required": true}},
		"checks": []any{map[string]any{"name": "ping", "kind": "http", "path": "/ping",
			"primary": true}},
		"app_version": map[string]any{"source": "layer"},
		"diagnostics": []any{map[string]any{"read": "logs", "component": "server",
			"lines": 60}},
		"topology": map[string]any{"edges": []any{[]any{"lb", "server"}}},
	}
}

// hostRecord returns the record of a host release, as a map that a case can change.
func hostRecord() map[string]any {
	return map[string]any{
		"packages": []any{map[string]any{"name": "ledger", "arch": "arm64",
			"url": "https://packages.example.com/pool/ledger_4.2.1_arm64.deb", "sha256": hostSHA}},
		"runtimes": []any{map[string]any{"name": "r", "kind": "deb", "version": "4.6.2",
			"arch": "arm64", "url": "https://packages.example.com/pool/r-4.6.2_1_arm64.deb",
			"sha256": hostSHA, "executable": "/opt/R/4.6.2/bin/R"}},
		"schema_change": true,
	}
}

// hostPack returns the files of a host pack with the manifest and the record.
func hostPack(t *testing.T, manifest, record map[string]any, config string) fstest.MapFS {
	t.Helper()
	text, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"ledger/pack.json":             {Data: text},
		"ledger/host/ledger.conf":      {Data: []byte(config)},
		"ledger/host/after-start.sh":   {Data: []byte("#!/usr/bin/env bash\n")},
		"ledger/releases/4.2.1.md":     {Data: []byte("# Ledger 4.2.1\n")},
		"ledger/releases/4.2.1.json":   {Data: mustJSON(t, record)},
		"ledger/releases/.placeholder": nil,
	}
	delete(files, "ledger/releases/.placeholder")
	return files
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

const hostConfig = "[Server]\nAddress = @@SERVER_ADDRESS@@\nDataDir = @@DATA_PATH@@\n" +
	"[R]\nExecutable = @@RUNTIME_R@@\n"

func TestAHostPackLoads(t *testing.T) {
	app, err := pack.Load(hostPack(t, hostManifest(), hostRecord(), hostConfig), "ledger")
	if err != nil {
		t.Fatal(err)
	}
	if !app.IsHost() || app.HostArch() != pack.ArchARM64 {
		t.Fatalf("IsHost %v, arch %q", app.IsHost(), app.HostArch())
	}
	record, found := app.Record("4.2.1")
	if !found || len(record.Packages) != 1 || record.Runtimes[0].Executable != "/opt/R/4.6.2/bin/R" {
		t.Fatalf("record %+v", record)
	}
	// The evaluation is a choice without a value, so the licence is no need.
	if needs := app.Deploy.InputNeeds(); len(needs) != 0 {
		t.Fatalf("needs %v, want none: the group license is optional", needs)
	}
}

// The variable of Posit's package installer keeps the package from starting a trial at
// the install, so the install sets it as the pack asks.
func TestAHostPackSetsAnAllowedInstallVariable(t *testing.T) {
	manifest := change(func(_, d, h map[string]any) {
		h["install_environment"] = map[string]any{"RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION": "1"}
		d["inputs"] = append(d["inputs"].([]any), map[string]any{"key": "admin-password",
			"title": "Admin password", "kind": "generated"})
	})
	app, err := pack.Load(hostPack(t, manifest, hostRecord(), hostConfig), "ledger")
	if err != nil {
		t.Fatal(err)
	}
	got := app.Deploy.Host.InstallEnvironment
	if len(got) != 1 || got["RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION"] != "1" {
		t.Fatalf("install environment %v", got)
	}
}

func TestAHostPackNamesTheVariableOfItsDatabasePassword(t *testing.T) {
	app, err := pack.Load(hostPack(t, hostManifest(), hostRecord(), hostConfig), "ledger")
	if err != nil {
		t.Fatal(err)
	}
	if app.Deploy.Host.DatabasePasswordVariable != "LEDGER_DATABASE_PASSWORD" {
		t.Errorf("host %+v", app.Deploy.Host)
	}
}

// change returns a copy of the manifest with one change.
func change(edit func(manifest, deploy, host map[string]any)) map[string]any {
	manifest := hostManifest()
	deploy := manifest["deploy"].(map[string]any)
	edit(manifest, deploy, deploy["host"].(map[string]any))
	return manifest
}

func TestLoadRefusesAHostOutsideItsBounds(t *testing.T) {
	cases := map[string]struct {
		manifest map[string]any
		want     string
	}{
		"another system": {change(func(_, _, h map[string]any) { h["os"] = "debian-13" }),
			`deploy.host.os is "debian-13"`},
		"the port of SSH": {change(func(_, _, h map[string]any) { h["port"] = 22 }),
			"deploy.host.port is 22"},
		"a password variable in lower case": {change(func(_, _, h map[string]any) {
			h["database_password_variable"] = "password"
		}), `deploy.host.database_password_variable is "password"`},
		"a password variable with a value": {change(func(_, _, h map[string]any) {
			h["database_password_variable"] = "PASSWORD=x"
		}), "deploy.host.database_password_variable"},
		"a type under 16 GiB": {change(func(_, _, h map[string]any) {
			h["instance_type"] = "t4g.medium"
		}), `deploy.host.instance_type is "t4g.medium"`},
		"data in /etc": {change(func(_, _, h map[string]any) {
			h["data"] = map[string]any{"path": "/etc/ledger", "size_gb": 100}
		}),
			`deploy.host.data.path is "/etc/ledger"`},
		"data with a step up": {change(func(_, _, h map[string]any) {
			h["data"] = map[string]any{"path": "/var/lib/../../etc", "size_gb": 100}
		}),
			"deploy.host.data.path"},
		"a data volume of 10 GiB": {change(func(_, _, h map[string]any) {
			h["data"] = map[string]any{"path": "/var/lib/ledger", "size_gb": 10}
		}),
			"deploy.host.data.size_gb is 10"},
		"a file outside /etc": {change(func(_, _, h map[string]any) {
			h["files"] = []any{map[string]any{"source": "host/ledger.conf",
				"path": "/usr/bin/ledger", "mode": "0600"}}
		}), `the path "/usr/bin/ledger"`},
		"a setuid file": {change(func(_, _, h map[string]any) {
			h["files"] = []any{map[string]any{"source": "host/ledger.conf",
				"path": "/etc/ledger/ledger.conf", "mode": "4755"}}
		}), `the mode "4755"`},
		"a source outside host/": {change(func(_, _, h map[string]any) {
			h["files"] = []any{map[string]any{"source": "pack.json",
				"path": "/etc/ledger/ledger.conf", "mode": "0600"}}
		}), `the source "pack.json"`},
		"a hook outside host/": {change(func(_, _, h map[string]any) {
			h["hooks"] = map[string]any{"after_start": "../x.sh"}
		}), "hooks.after_start"},
		"a chart": {change(func(_, d, _ map[string]any) { d["chart"] = "chart" }),
			"has no chart"},
		"a service in the route": {change(func(_, d, _ map[string]any) {
			d["route"] = map[string]any{"service": "ledger", "port": 80}
		}),
			"deploy.route of a host has no service and no port"},
		"a step of two hours": {change(func(_, d, _ map[string]any) {
			d["timeout_seconds"] = 7200
		}), "deploy.timeout_seconds is 7200"},
		"no host": {change(func(_, d, _ map[string]any) { delete(d, "host") }),
			"deploy.kind host needs deploy.host"},
		"an optional group that does not exist": {change(func(_, d, _ map[string]any) {
			d["optional_groups"] = []any{map[string]any{"group": "other", "title": "Skip"}}
		}),
			`deploy.optional_groups names "other"`},
		"a component on Kubernetes": {change(func(m, _, _ map[string]any) {
			m["components"] = []any{map[string]any{"name": "server", "runtime": "kubernetes",
				"workload": "ledger"}}
		}), `has the runtime "kubernetes"`},
		"a unit that starts with a dash": {change(func(m, _, _ map[string]any) {
			m["components"] = []any{map[string]any{"name": "server", "runtime": "systemd",
				"unit": "-ledger.service"}}
		}), `the unit "-ledger.service"`},
		"a unit with a workload": {change(func(m, _, _ map[string]any) {
			m["components"] = []any{map[string]any{"name": "server", "runtime": "systemd",
				"unit": "ledger.service", "workload": "ledger"}}
		}), "has no workload"},
		"a layer version with a path": {change(func(m, _, _ map[string]any) {
			m["app_version"] = map[string]any{"source": "layer", "path": "/v"}
		}),
			"has no path and no component"},
		"an install variable that is not in the list": {change(func(_, _, h map[string]any) {
			h["install_environment"] = map[string]any{"LD_PRELOAD": "/tmp/x.so"}
		}), `deploy.host.install_environment sets LD_PRELOAD="/tmp/x.so"`},
		"an install variable with another value": {change(func(_, _, h map[string]any) {
			h["install_environment"] = map[string]any{
				"RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION": "0"}
		}), `sets RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION="0"; the core allows only ` +
			`RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1`},
		"an install variable with an empty value": {change(func(_, _, h map[string]any) {
			h["install_environment"] = map[string]any{
				"RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION": ""}
		}), `sets RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=""`},
		"two licence files": {change(func(_, d, _ map[string]any) {
			d["inputs"] = append(d["inputs"].([]any), map[string]any{"key": "other-file",
				"title": "Other file", "kind": "file", "group": "license"})
		}), "the inputs license-file and other-file of a host have the kind file"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := pack.Load(hostPack(t, c.manifest, hostRecord(), hostConfig), "ledger")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
		})
	}
}

func TestLoadRefusesAHostRecordThatIsNotPinned(t *testing.T) {
	pkg := func(field string, value any) map[string]any {
		record := hostRecord()
		item := record["packages"].([]any)[0].(map[string]any)
		item[field] = value
		return record
	}
	cases := map[string]struct {
		record map[string]any
		want   string
	}{
		"plain HTTP": {pkg("url", "http://packages.example.com/ledger.deb"),
			"must be an https:// URL"},
		"a query": {pkg("url", "https://packages.example.com/ledger.deb?x=1"),
			"must be an https:// URL"},
		"a step up": {pkg("url", "https://packages.example.com/a/../ledger.deb"),
			"must be an https:// URL"},
		"a short hash":         {pkg("sha256", "abc"), "64 hexadecimal digits"},
		"upper case":           {pkg("sha256", strings.ToUpper(hostSHA)), "64 hexadecimal digits"},
		"another architecture": {pkg("arch", "x86_64"), `the architecture "x86_64"`},
		"no package for the type": {pkg("arch", "amd64"),
			"no package for arm64, the architecture of the instance type"},
		"a chart": {func() map[string]any {
			record := hostRecord()
			record["chart_repository"] = "https://charts.example.com"
			return record
		}(), "has no chart and no values"},
		"a runtime outside /opt and /usr": {func() map[string]any {
			record := hostRecord()
			record["runtimes"].([]any)[0].(map[string]any)["executable"] = "/tmp/R"
			return record
		}(), `the executable "/tmp/R"`},
		"a runtime of an unknown kind": {func() map[string]any {
			record := hostRecord()
			record["runtimes"].([]any)[0].(map[string]any)["kind"] = "script"
			return record
		}(), `the kind "script"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := pack.Load(hostPack(t, hostManifest(), c.record, hostConfig), "ledger")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
		})
	}
}

func TestLoadRefusesAPlaceholderThatIsNotInTheList(t *testing.T) {
	config := hostConfig + "Secret = @@DATABASE_PASSWORD@@\n"
	_, err := pack.Load(hostPack(t, hostManifest(), hostRecord(), config), "ledger")
	if err == nil || !strings.Contains(err.Error(), "@@DATABASE_PASSWORD@@") {
		t.Fatalf("error %v, want the placeholder named", err)
	}
}

func TestAHelmPackHasNoHostFields(t *testing.T) {
	record := hostRecord()
	manifest := change(func(_, d, _ map[string]any) {
		d["kind"] = "helm"
	})
	_, err := pack.Load(hostPack(t, manifest, record, hostConfig), "ledger")
	if err == nil || !strings.Contains(err.Error(), "deploy.host is only for deploy.kind") {
		t.Fatalf("error %v, want the host fields refused", err)
	}
}

// The layer reads the configuration files and the hook of a host pack from host/ of its
// deploy files, beside its records.
func TestAHostPackBringsItsHostFilesToThePlatform(t *testing.T) {
	trees, err := packtest.Host(t).PlatformFiles()
	if err != nil {
		t.Fatal(err)
	}
	for dir, files := range map[string][]string{
		"apps/ledger/host":     {"after-start.sh", "ledger.conf"},
		"apps/ledger/releases": {"4.2.1.json"},
	} {
		for _, name := range files {
			if _, err := fs.Stat(trees[dir], name); err != nil {
				t.Errorf("%s/%s: %v", dir, name, err)
			}
		}
	}
}
