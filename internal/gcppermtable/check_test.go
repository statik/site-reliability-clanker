package gcppermtable_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

var testVars = gcppermtable.Vars{Project: "test-project", Env: "test-env",
	StateBucket: "test-state",
	NodeAccount: "clanker-node@test-project.iam.gserviceaccount.com"}

var testRoles = gcppermtable.RoleSnapshot{Source: "test", Roles: map[string][]string{
	"roles/compute.viewer":         {"compute.networks.get", "compute.zones.list"},
	"roles/storage.objectViewer":   {"storage.objects.get", "storage.objects.list"},
	"roles/iam.serviceAccountUser": {"iam.serviceAccounts.actAs", "iam.serviceAccounts.get"},
	"roles/logging.logWriter":      {"logging.logEntries.create"},
	"roles/secretmanager.secretAccessor": {"secretmanager.versions.access",
		"resourcemanager.projects.get"},
}}

// baseTable needs what basePlan grants: the planner reads the network and its state, and
// the cluster applier acts as the node account.
const baseTable = `entries:
  - layer: 10-network
    roles: [planner]
    resource: google_compute_network
    phases: [read]
    permissions: [compute.networks.get, compute.zones.list]
    source: [test]
  - layer: 10-network
    roles: [planner]
    resource: gcs backend
    phases: [state]
    permissions: [storage.objects.get, storage.objects.list]
    on: "//storage.googleapis.com/projects/_/buckets/{state_bucket}"
    source: [test]
  - layer: 20-cluster
    roles: [applier]
    resource: google_container_node_pool
    phases: [create]
    permissions: [iam.serviceAccounts.actAs, iam.serviceAccounts.get]
    on: "//iam.googleapis.com/projects/{project}/serviceAccounts/{node_account}"
    source: [test]
`

func runCheck(t *testing.T, tableText string, plan *planBuilder) gcppermtable.Report {
	t.Helper()
	table, err := gcppermtable.Parse([]byte(tableText), "test")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := plan.read(t)
	if err != nil {
		t.Fatal(err)
	}
	report, err := gcppermtable.Check(table, rendered, testRoles, testVars)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	gcppermtable.WriteReport(&out, table, report)
	t.Log(out.String())
	return report
}

// problemsWith returns the problems that contain text.
func problemsWith(report gcppermtable.Report, text string) []string {
	var found []string
	for _, problem := range report.Problems {
		if strings.Contains(problem, text) {
			found = append(found, problem)
		}
	}
	return found
}

// otherIdentities are the agent identities that the base plan has no account for.
const otherIdentities = "the module makes no service account for"

func TestCheckPassesWhenTheBindingsGrantTheTable(t *testing.T) {
	report := runCheck(t, baseTable, basePlan())
	for _, problem := range report.Problems {
		if !strings.Contains(problem, otherIdentities) {
			t.Errorf("unexpected problem: %s", problem)
		}
	}
	if len(report.Unjudged["node"]) != 1 {
		t.Errorf("the node account is not in the table, so it is not judged: %v",
			report.Unjudged)
	}
}

func TestCheckRefusesWhatNoBindingOfTheIdentityGrants(t *testing.T) {
	text := baseTable + `  - layer: 30-data
    roles: [applier]
    resource: google_sql_user
    phases: [read]
    permissions: [compute.networks.get]
    source: [test]
`
	report := runCheck(t, text, basePlan())
	if len(problemsWith(report, "30-data google_sql_user read): 1 refused")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
}

func TestCheckCountsABucketBindingOnlyForTheBucket(t *testing.T) {
	text := strings.Replace(baseTable, "{state_bucket}", "other-bucket", 1)
	report := runCheck(t, text, basePlan())
	if len(problemsWith(report, "gcs backend state): 2 refused")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
}

func TestCheckCountsAnAccountBindingOnlyForTheAccount(t *testing.T) {
	text := strings.Replace(baseTable, "{node_account}",
		"other@test-project.iam.gserviceaccount.com", 1)
	report := runCheck(t, text, basePlan())
	if len(problemsWith(report, "google_container_node_pool create): 2 refused")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
}

func TestCheckFailsAGapThatTheBindingsGrant(t *testing.T) {
	text := strings.Replace(baseTable, "    permissions: [compute.networks.get, "+
		"compute.zones.list]\n", "    permissions: [compute.networks.get, compute.zones.list]\n"+
		"    gap: \"#1: not yet\"\n", 1)
	report := runCheck(t, text, basePlan())
	if len(problemsWith(report, "remove its gap")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
}

func TestCheckRefusesWhatTheDenyPolicyDenies(t *testing.T) {
	b := basePlan()
	b.resource("google_iam_deny_policy", "guard", nil, map[string]any{"rules": []any{
		map[string]any{"deny_rule": []any{map[string]any{
			"denied_permissions": []any{"iam.googleapis.com/serviceAccounts.actAs"},
			"denied_principals":  []any{"principal://x"}}}}}})
	b.refs("google_iam_deny_policy.guard", "rules", "google_service_account.agent")
	report := runCheck(t, baseTable, b)
	refused := problemsWith(report, "google_container_node_pool create): 1 refused")
	if len(refused) != 1 {
		t.Fatalf("problems: %v", report.Problems)
	}
	for _, result := range report.Entries {
		for _, verdict := range result.Refused {
			if !strings.Contains(verdict.Reason, "deny policy") {
				t.Errorf("reason: %s", verdict.Reason)
			}
		}
	}
}

func TestCheckFailsAnUnlistedSensitiveOvergrant(t *testing.T) {
	b := basePlan()
	b.projectRole("planner", "roles/secretmanager.secretAccessor", "")
	report := runCheck(t, baseTable, b)
	if len(problemsWith(report, "planner has roles/secretmanager.secretAccessor")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
	listed := baseTable + "overgrants:\n  - identity: planner\n" +
		"    role: roles/secretmanager.secretAccessor\n    issue: \"#385\"\n"
	report = runCheck(t, listed, b)
	if len(problemsWith(report, "secretAccessor")) != 0 {
		t.Errorf("a listed overgrant passes: %v", report.Problems)
	}
}

// A sensitive permission that an entry needs on one resource, granted on the whole project,
// is an overgrant too.
func TestCheckFailsASensitivePermissionGrantedOnTheWholeProject(t *testing.T) {
	b := basePlan()
	b.projectRole("applier-30-data", "roles/secretmanager.secretAccessor", "")
	text := baseTable + `  - layer: 30-data
    roles: [applier]
    resource: google_secret_manager_secret_version
    phases: [read]
    permissions: [secretmanager.versions.access, resourcemanager.projects.get]
    on: "//secretmanager.googleapis.com/projects/{project}/secrets/{env}-password"
    source: [test]
`
	report := runCheck(t, text, b)
	if len(problemsWith(report, "applier-30-data has roles/secretmanager.secretAccessor")) != 1 {
		t.Fatalf("problems: %v", report.Problems)
	}
	for _, finding := range report.Findings {
		if finding.Role == "roles/secretmanager.secretAccessor" &&
			!strings.Contains(strings.Join(finding.Gated, " "), "whole project") {
			t.Errorf("gated: %v", finding.Gated)
		}
	}
	scoped := basePlan()
	scoped.projectRole("applier-30-data", "roles/secretmanager.secretAccessor",
		`resource.name.startsWith("projects/test-project/secrets/test-env-")`)
	report = runCheck(t, text, scoped)
	if len(problemsWith(report, "secretAccessor")) != 0 || len(problemsWith(report,
		"refused")) != 0 {
		t.Errorf("a binding on the project with a condition is taken as scoped: %v",
			report.Problems)
	}
}

// stateTable needs the state of the layer 20-cluster in the environment test-env.
const stateTable = `entries:
  - layer: 20-cluster
    roles: [applier]
    resource: gcs backend
    phases: [state]
    permissions: [storage.objects.get]
    on: "` + stateObject + `"
    source: [test]
`

const stateObject = "//storage.googleapis.com/projects/_/buckets/{state_bucket}/objects/" +
	"{env}/20-cluster/default.tfstate"

// statePlan binds applier-20-cluster on the state bucket with a condition.
func statePlan(condition string) *planBuilder {
	b := basePlan()
	b.resource("google_storage_bucket_iam_member", "state", "applier-20-cluster/write",
		map[string]any{"bucket": "test-state", "role": "roles/storage.objectViewer",
			"member": mockMember, "condition": []any{map[string]any{"title": "t",
				"expression": condition}}})
	b.refs("google_storage_bucket_iam_member.state", "member", "google_service_account.agent",
		"each.value.identity")
	return b
}

func TestCheckEvaluatesTheConditionOfABinding(t *testing.T) {
	other := statePlan(`resource.name.startsWith("projects/_/buckets/test-state/objects/prod/")`)
	report := runCheck(t, stateTable, other)
	if len(problemsWith(report, "gcs backend state): 1 refused")) != 1 {
		t.Errorf("a condition on another environment grants nothing: %v", report.Problems)
	}
	layer := statePlan(`resource.name == ` +
		`"projects/_/buckets/test-state/objects/test-env/20-cluster/default.tfstate"`)
	report = runCheck(t, stateTable, layer)
	if len(problemsWith(report, "refused")) != 0 {
		t.Errorf("a condition on the state of the layer grants it: %v", report.Problems)
	}
	if gated := gatedOf(report, "applier-20-cluster", "roles/storage.objectViewer"); strings.
		Contains(gated, "another") {
		t.Errorf("a condition on the state of the layer grants no other state: %s", gated)
	}
}

// gatedOf returns the gated permissions of a role of an identity, joined.
func gatedOf(report gcppermtable.Report, identity, role string) string {
	for _, finding := range report.Findings {
		if finding.Identity == identity && finding.Role == role {
			return strings.Join(finding.Gated, "; ")
		}
	}
	return ""
}

func TestCheckFailsAConditionThatAdmitsTheStateOfAnotherLayer(t *testing.T) {
	report := runCheck(t, stateTable, statePlan(
		`resource.name.startsWith("projects/_/buckets/test-state/objects/test-env/")`))
	if len(problemsWith(report, "applier-20-cluster has roles/storage.objectViewer")) != 1 {
		t.Fatalf("problems: %v", report.Problems)
	}
	if gated := gatedOf(report, "applier-20-cluster", "roles/storage.objectViewer"); !strings.
		Contains(gated, "another layer") {
		t.Errorf("gated: %s", gated)
	}
}

func TestCheckCountsASecretBindingOnlyForTheSecret(t *testing.T) {
	b := basePlan()
	b.resource("google_secret_manager_secret_iam_member", "secret",
		"applier-30-data/roles/secretmanager.secretAccessor", map[string]any{
			"secret_id": "clanker-test-env-db", "role": "roles/secretmanager.secretAccessor",
			"member": mockMember})
	b.refs("google_secret_manager_secret_iam_member.secret", "member",
		"google_service_account.agent", "each.value.identity")
	text := baseTable + `  - layer: 30-data
    roles: [applier]
    resource: google_secret_manager_secret_version
    phases: [read]
    permissions: [secretmanager.versions.access]
    on: "//secretmanager.googleapis.com/projects/{project}/secrets/clanker-{env}-db"
    source: [test]
  - layer: 30-data
    roles: [applier]
    resource: google_secret_manager_secret_version
    phases: [create]
    permissions: [secretmanager.versions.access]
    on: "//secretmanager.googleapis.com/projects/{project}/secrets/other"
    source: [test]
`
	report := runCheck(t, text, b)
	if len(problemsWith(report, "refused")) != 1 || len(problemsWith(report,
		"google_secret_manager_secret_version create): 1 refused")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
}

func TestCheckFailsAListedOvergrantThatGrantsNothingMore(t *testing.T) {
	text := baseTable + "overgrants:\n  - identity: planner\n    role: roles/compute.viewer\n" +
		"    issue: \"#386\"\n"
	report := runCheck(t, text, basePlan())
	if len(problemsWith(report, "overgrant planner roles/compute.viewer (#386) grants "+
		"nothing")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
}

func TestCheckGatesEverySurplusOfACustomRole(t *testing.T) {
	b := basePlan()
	b.resource("google_project_iam_custom_role", "planner", nil, map[string]any{
		"name": "projects/test-project/roles/plannerRole", "id": "x",
		"permissions": []any{"compute.networks.get", "compute.firewalls.get"}})
	b.projectRole("planner", "projects/test-project/roles/plannerRole", "")
	report := runCheck(t, baseTable, b)
	if len(problemsWith(report, "planner has projects/test-project/roles/plannerRole")) != 1 {
		t.Errorf("problems: %v", report.Problems)
	}
}

func TestCheckNeedsThePermissionsOfEachRole(t *testing.T) {
	b := basePlan()
	b.projectRole("planner", "roles/unknown.role", "")
	table, err := gcppermtable.Parse([]byte(baseTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := b.read(t)
	if err != nil {
		t.Fatal(err)
	}
	_, err = gcppermtable.Check(table, rendered, testRoles, testVars)
	if err == nil || !strings.Contains(err.Error(), "roles/unknown.role") {
		t.Fatalf("got %v", err)
	}
}

func TestSensitive(t *testing.T) {
	cases := map[string]bool{
		"secretmanager.versions.access":         true,
		"secretmanager.secrets.get":             false,
		"secretmanager.secrets.listTagBindings": false,
		"storage.objects.get":                   true,
		"storage.objects.getIamPolicy":          false,
		"storage.buckets.get":                   false,
		"storage.buckets.update":                true,
		"container.secrets.list":                true,
		"container.pods.list":                   false,
		"iam.serviceAccounts.actAs":             true,
		"iam.serviceAccounts.get":               false,
		"compute.subnetworks.setIamPolicy":      true,
		"compute.networks.create":               false,
		"cloudkms.keyHandles.create":            true,
		"cloudkms.operations.get":               false,
	}
	for permission, want := range cases {
		if got := gcppermtable.Sensitive(permission); got != want {
			t.Errorf("Sensitive(%s) = %v, want %v", permission, got, want)
		}
	}
}
