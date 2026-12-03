package applayer_test

import (
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

// A host pack gets the module of the steps on its host in the stack of AWS, its version in
// terraform.tfvars and its machine in the line hosts of 40-platform; the other targets get
// none of these.
func TestAHostPackGoesIntoTheStacksOfAWSOnly(t *testing.T) {
	files, err := applayer.Files(placed(packtest.Example(t), packtest.Host(t)),
		os.DirFS(platformTree(t)))
	if err != nil {
		t.Fatal(err)
	}
	app := string(files["stacks/aws/50-app/app-ledger.tf"])
	for _, want := range []string{
		`source = "../../../modules/aws/host-app"`,
		`release         = var.ledger_version`,
		`pack_dir        = "${path.root}/../../../../apps/ledger"`,
		`database        = local.host_database`,
		`clanker_command = var.eks_token_command`,
		`inputs_revision = lookup(var.host_inputs_revision, "ledger", 0)`,
		`port                       = 3939`,
		`data_path                  = "/var/lib/ledger"`,
		`units                      = ["ledger.service"]`,
		`ping_path                  = "/ping"`,
		`primary_path               = "/settings"`,
		`install_environment        = { "RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION" = "1" }`,
		`{ key = "license-key", kind = "text" },`,
		`{ key = "license-file", kind = "file" },`,
		`{ key = "admin-password", kind = "generated" },`,
		`{ source = "host/ledger.conf", path = "/etc/ledger/ledger.conf", mode = "0600" },`,
		`after_start                = "host/after-start.sh"`,
		`database_password_variable = "LEDGER_DATABASE_PASSWORD"`,
		`timeout_seconds            = 1800`,
		`output "ledger_url" {`,
		`output "ledger_version" {`,
	} {
		if !strings.Contains(app, want) {
			t.Errorf("app-ledger.tf has no %q:\n%s", want, app)
		}
	}
	if strings.Contains(app, "moved") {
		t.Error("the file of a host pack moves a module of the layout of one pack")
	}
	checkHostLines(t, files)
	checkFormat(t, files)
}

// checkHostLines checks the tfvars lines of the host pack ledger on each target.
func checkHostLines(t *testing.T, files map[string][]byte) {
	t.Helper()
	platformVars := string(files["stacks/aws/40-platform/terraform.tfvars"])
	for _, want := range []string{`packs       = ["paperboat", "ledger"]`,
		`hosts       = { "ledger" = { instance_type = "r7g.large", data_gb = 100 } }`} {
		if !strings.Contains(platformVars, want) {
			t.Errorf("the tfvars of 40-platform on AWS have no %q:\n%s", want, platformVars)
		}
	}
	if !strings.Contains(string(files["stacks/aws/50-app/terraform.tfvars"]),
		`ledger_version    = "4.2.1"`) {
		t.Errorf("the tfvars of 50-app on AWS have no version of ledger")
	}
	for _, cloud := range []string{"local", "gcp", "azure"} {
		if _, found := files["stacks/"+cloud+"/50-app/app-ledger.tf"]; found {
			t.Errorf("%s gets the file of a host pack", cloud)
		}
		for _, name := range []string{"50-app", "40-platform"} {
			if text := string(files["stacks/"+cloud+"/"+name+"/terraform.tfvars"]); strings.
				Contains(text, "ledger") {
				t.Errorf("%s %s has the host pack:\n%s", cloud, name, text)
			}
		}
	}
}

func TestAHostPackIsRefusedOnTheOtherTargets(t *testing.T) {
	for _, cloud := range []string{"local", "gcp", "azure"} {
		_, err := applayer.AppTF(cloud, applayer.Installed{Pack: packtest.Host(t)}, false)
		if err == nil || !strings.Contains(err.Error(), "only the layers of the target aws") {
			t.Errorf("%s: error %v, want the host pack refused", cloud, err)
		}
	}
	if only := applayer.ForCloud("local", placed(packtest.Host(t))); len(only) != 0 {
		t.Errorf("the local target deploys %v", only)
	}
}

// A person changes the machine of a host pack in the line hosts. The core keeps that entry
// while the pack stays, drops it when the pack goes, and refuses a line that it cannot
// rewrite.
func TestTheLineHostsKeepsTheMachineOfAPerson(t *testing.T) {
	before := "packs = [\"paperboat\", \"ledger\"]\n" +
		"hosts = { \"ledger\" = { instance_type = \"m7g.xlarge\", data_gb = 300 } }\n" +
		"public_port = 80\n"
	both := placed(packtest.Example(t), packtest.Host(t))
	got, err := applayer.PlatformVars(both, []byte(before))
	if err != nil {
		t.Fatal(err)
	}
	want := `hosts       = { "ledger" = { instance_type = "m7g.xlarge", data_gb = 300 } }`
	if !strings.Contains(string(got), want) || strings.Count(string(got), "hosts") != 1 {
		t.Errorf("the line hosts is not kept:\n%s", got)
	}
	got, err = applayer.PlatformVars(placed(packtest.Example(t)), []byte(before))
	if err != nil || strings.Contains(string(got), "hosts") {
		t.Errorf("the line hosts stays after the removal of the host pack (%v):\n%s", err, got)
	}
	split := "packs = [\"ledger\"]\nhosts = {\n  \"ledger\" = {}\n}\n"
	if _, err := applayer.PlatformVars(both, []byte(split)); err == nil ||
		!strings.Contains(err.Error(), "hosts = { ... } on one line") {
		t.Errorf("a line hosts on more lines: %v", err)
	}
}
