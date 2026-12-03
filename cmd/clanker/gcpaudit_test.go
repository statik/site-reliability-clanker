package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	iam "google.golang.org/api/iam/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpimage"
	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

const repositoryTable = "../../" + gcppermtable.Path

// auditCommand is `clanker gcp` against a gcptest project with an access token of its own.
func auditCommand(t *testing.T, audit *gcptest.Audit) (gcpCommand, *gcpOutput,
	*gcptest.Project) {
	t.Helper()
	command, out, _ := gcpCommandFor(t)
	project := gcptest.Start(t, &gcptest.Project{ID: "beta-project", Audit: audit})
	command.google.Endpoints.APIs = project.URL()
	t.Setenv(gcpimage.AccessTokenEnv, "audit-token")
	return command, out, project
}

func TestGCPAuditRefusesBrokenCommands(t *testing.T) {
	command, _, project := auditCommand(t, &gcptest.Audit{})
	for _, args := range [][]string{{"audit"}, {"audit", "everything"},
		{"audit", "names"}, {"audit", "names", "--project", "Bad Project"},
		{"audit", "troubleshoot", "--project", "beta-project"},
		{"audit", "troubleshoot", "--project", "beta-project", "--principal", "a@b.test",
			"--identity", "planner", "--at", "tomorrow"},
		{"audit", "setup", "--project", "beta-project"}} {
		if err := runGCP(context.Background(), args, command); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
	if calls := project.Calls(""); len(calls) != 0 {
		t.Errorf("a refused command may call nothing, got %d calls", len(calls))
	}
}

func TestGCPAuditNamesReportsAnUnknownName(t *testing.T) {
	table, err := gcppermtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	var testable []*iam.Permission
	for _, name := range table.Permissions()[1:] {
		testable = append(testable, &iam.Permission{Name: name})
	}
	command, out, _ := auditCommand(t, &gcptest.Audit{Testable: testable})
	err = runGCP(context.Background(), []string{"audit", "names", "--project", "beta-project",
		"--table", repositoryTable}, command)
	if err == nil || !strings.Contains(err.Error(), "1 permission names") {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(out.String(), table.Permissions()[0]) {
		t.Errorf("the report must name the unknown permission:\n%s", out.String())
	}
}

func TestGCPAuditTroubleshootChecksTheEntriesOfTheIdentity(t *testing.T) {
	planner := "clanker-planner@beta-project.iam.gserviceaccount.com"
	command, out, project := auditCommand(t, &gcptest.Audit{
		Accounts: map[string]*iam.ServiceAccount{planner: {Email: planner}}})
	err := runGCP(context.Background(), []string{"audit", "troubleshoot", "--project",
		"beta-project", "--principal", planner, "--identity", "planner", "--env", "dev",
		"--state-bucket", "state", "--table", repositoryTable}, command)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Policy Troubleshooter for "+planner) ||
		len(project.Calls("policytroubleshooter.iam.troubleshoot")) == 0 {
		t.Errorf("output:\n%s", out.String())
	}
}

// renderPlan is the plan of `tofu test -json -verbose` with one account and one binding.
const renderPlan = `{"type":"test_plan","@testrun":"bindings","test_plan":{
"planned_values":{"root_module":{
"resources":[{"address":"google_service_account.agent[\"planner\"]","type":"google_service_account",
"name":"agent","index":"planner","values":{"account_id":"clanker-planner"}},
{"address":"google_project_iam_member.standing[\"planner/roles/compute.viewer\"]",
"type":"google_project_iam_member","name":"standing","index":"planner/roles/compute.viewer",
"values":{"project":"beta-project","role":"roles/compute.viewer","member":"serviceAccount:x"}}]}},
"configuration":{"root_module":{"resources":[{"address":"google_project_iam_member.standing",
"expressions":{"member":{"references":["google_service_account.agent",
"each.value.identity"]}}}]}}}}`

// writeRender writes the planned bindings of renderPlan to a file and returns its path.
func writeRender(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "render.json")
	if err := os.WriteFile(path, []byte("{\"type\":\"version\"}\n"+
		strings.ReplaceAll(renderPlan, "\n", "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGCPAuditSetupNeedsItsConfirmation(t *testing.T) {
	command, out, project := auditCommand(t, &gcptest.Audit{})
	args := []string{"audit", "setup", "--project", "beta-project", "--render", writeRender(t)}
	err := runGCP(context.Background(), args, command)
	if err == nil || !strings.Contains(err.Error(), "--yes-create") {
		t.Fatalf("got %v", err)
	}
	if len(project.Calls("iam.projects.serviceAccounts.create")) != 0 ||
		len(project.Calls("cloudresourcemanager.projects.setIamPolicy")) != 0 {
		t.Fatal("the setup changed the project without --yes-create")
	}
	if !strings.Contains(out.String(), "clanker-planner@beta-project.iam.gserviceaccount.com") {
		t.Errorf("the plan must name the account:\n%s", out.String())
	}
}

func TestGCPAuditSetupAndTeardownChangeTheProjectWhenConfirmed(t *testing.T) {
	command, _, project := auditCommand(t, &gcptest.Audit{})
	path := writeRender(t)
	setup := []string{"audit", "setup", "--project", "beta-project", "--render", path,
		"--yes-create"}
	if err := runGCP(context.Background(), setup, command); err != nil {
		t.Fatal(err)
	}
	if len(project.Calls("iam.projects.serviceAccounts.create")) != 1 {
		t.Error("the setup made no account")
	}
	teardown := []string{"audit", "teardown", "--project", "beta-project", "--render", path,
		"--yes-delete"}
	if err := runGCP(context.Background(), teardown, command); err != nil {
		t.Fatal(err)
	}
	if len(project.Calls("iam.projects.serviceAccounts.delete")) != 1 {
		t.Error("the teardown removed no account")
	}
}
