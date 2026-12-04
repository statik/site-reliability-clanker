package gcppermtable_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

// planBuilder makes the output of `tofu test -json -verbose` with one plan, as the module
// agent-identities plans it with a mock provider: every account has the same email.
type planBuilder struct {
	planned []map[string]any
	config  map[string]map[string]any
}

const mockMember = "serviceAccount:mock-agent@test-project.iam.gserviceaccount.com"

func newPlan() *planBuilder {
	return &planBuilder{config: map[string]map[string]any{}}
}

func (b *planBuilder) resource(kind, name string, index any, values map[string]any) {
	address := kind + "." + name
	switch key := index.(type) {
	case string:
		address += fmt.Sprintf("[%q]", key)
	case int:
		address += fmt.Sprintf("[%d]", key)
	}
	b.planned = append(b.planned, map[string]any{"address": address, "type": kind,
		"name": name, "index": index, "values": values})
}

func (b *planBuilder) refs(address, attribute string, references ...string) {
	if b.config[address] == nil {
		b.config[address] = map[string]any{}
	}
	b.config[address][attribute] = map[string]any{"references": references}
}

// account adds a service account of the resource name with a for_each key, or none for "".
func (b *planBuilder) account(name, key, accountID string) {
	var index any
	if key != "" {
		index = key
	}
	b.resource("google_service_account", name, index, map[string]any{
		"account_id": accountID, "member": mockMember})
}

// projectRole adds a binding on the project for the agent account of key, tied to it by
// the for_each key "<key>/<role>".
func (b *planBuilder) projectRole(key, role, condition string) {
	values := map[string]any{"project": "test-project", "role": role, "member": mockMember,
		"condition": []any{}}
	if condition != "" {
		values["condition"] = []any{map[string]any{"title": "t", "expression": condition}}
	}
	b.resource("google_project_iam_member", "grant", key+"/"+role, values)
	b.refs("google_project_iam_member.grant", "member", "google_service_account.agent",
		"each.value.identity", "each.value")
}

func (b *planBuilder) output(t *testing.T) []byte {
	t.Helper()
	var resources []map[string]any
	for address, expressions := range b.config {
		resources = append(resources, map[string]any{"address": address,
			"expressions": expressions})
	}
	plan := map[string]any{
		"planned_values": map[string]any{"root_module": map[string]any{"resources": b.planned}},
		"configuration":  map[string]any{"root_module": map[string]any{"resources": resources}},
	}
	line, err := json.Marshal(map[string]any{"type": "test_plan", "@testrun": "bindings",
		"test_plan": plan})
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte(`{"type":"version"}`+"\n"), append(line, '\n')...)
}

func (b *planBuilder) read(t *testing.T) (gcppermtable.Rendered, error) {
	t.Helper()
	return gcppermtable.ReadRendered(bytes.NewReader(b.output(t)), "bindings")
}

// basePlan has the planner and two appliers, the node account, and bindings of every kind.
func basePlan() *planBuilder {
	b := newPlan()
	b.account("agent", "planner", "clanker-planner")
	b.account("agent", "applier-20-cluster", "clanker-applier-20-cluster")
	b.account("agent", "applier-30-data", "clanker-applier-30-data")
	b.account("node", "", "clanker-node")
	b.projectRole("planner", "roles/compute.viewer", "")
	b.resource("google_storage_bucket_iam_member", "planner_state", nil, map[string]any{
		"bucket": "test-state", "role": "roles/storage.objectViewer", "member": mockMember})
	b.refs("google_storage_bucket_iam_member.planner_state", "member",
		`google_service_account.agent["planner"].member`, `google_service_account.agent["planner"]`)
	b.resource("google_service_account_iam_member", "uses_node", nil, map[string]any{
		"service_account_id": "projects/test-project/serviceAccounts/mock",
		"role":               "roles/iam.serviceAccountUser", "member": mockMember})
	b.refs("google_service_account_iam_member.uses_node", "member",
		`google_service_account.agent["applier-20-cluster"].member`)
	b.refs("google_service_account_iam_member.uses_node", "service_account_id",
		"google_service_account.node.name", "google_service_account.node")
	b.resource("google_project_iam_member", "node", "roles/logging.logWriter", map[string]any{
		"project": "test-project", "role": "roles/logging.logWriter", "member": mockMember})
	b.refs("google_project_iam_member.node", "member", "google_service_account.node.member")
	return b
}

func TestReadRenderedTiesEachBindingToItsAccount(t *testing.T) {
	rendered, err := basePlan().read(t)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"node": "clanker-node", "planner": "clanker-planner",
		"applier-20-cluster": "clanker-applier-20-cluster",
		"applier-30-data":    "clanker-applier-30-data"}; !maps.Equal(rendered.Accounts, want) {
		t.Errorf("accounts: %v", rendered.Accounts)
	}
	got := bindingsByKey(rendered)
	project, bucket := gcppermtable.LevelProject, gcppermtable.LevelBucket
	want := map[string]struct{ level, target string }{
		"planner roles/compute.viewer":       {project, "test-project"},
		"planner roles/storage.objectViewer": {bucket, "test-state"},
		"applier-20-cluster roles/iam.serviceAccountUser": {gcppermtable.LevelServiceAccount,
			"node"},
		"node roles/logging.logWriter": {project, "test-project"},
	}
	for key, expected := range want {
		binding, found := got[key]
		if !found || binding.Level != expected.level || binding.Target != expected.target {
			t.Errorf("%s: got %+v, want %+v", key, binding, expected)
		}
	}
	if len(rendered.Bindings) != len(want) {
		t.Errorf("got %d bindings, want %d", len(rendered.Bindings), len(want))
	}
}

// bindingsByKey returns the bindings by "<identity> <role>".
func bindingsByKey(rendered gcppermtable.Rendered) map[string]gcppermtable.Binding {
	got := map[string]gcppermtable.Binding{}
	for _, binding := range rendered.Bindings {
		got[binding.Identity+" "+binding.Role] = binding
	}
	return got
}

func TestReadRenderedKeepsTheConditionAndSkipsAnOutsidePrincipal(t *testing.T) {
	b := basePlan()
	b.projectRole("applier-30-data", "roles/cloudsql.admin", `request.time < timestamp("x")`)
	b.resource("google_service_account_iam_binding", "broker", "planner", map[string]any{
		"service_account_id": "projects/test-project/serviceAccounts/mock",
		"role":               "roles/iam.serviceAccountTokenCreator",
		"members":            []any{"serviceAccount:broker@example.test"}})
	b.refs("google_service_account_iam_binding.broker", "members", "var.broker_principal")
	rendered, err := b.read(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range rendered.Bindings {
		if binding.Role == "roles/iam.serviceAccountTokenCreator" {
			t.Errorf("a binding for a principal from a variable is no agent binding: %+v",
				binding)
		}
		if binding.Role == "roles/cloudsql.admin" && !strings.Contains(binding.Condition,
			"request.time") {
			t.Errorf("the condition is lost: %+v", binding)
		}
	}
}

func TestReadRenderedReadsCustomRolesAndTheDenyPolicy(t *testing.T) {
	b := basePlan()
	b.resource("google_project_iam_custom_role", "applier", "applier-30-data", map[string]any{
		"name": "projects/test-project/roles/mockRole", "id": "mockId",
		"permissions": []any{"cloudsql.instances.get"}})
	b.resource("google_iam_deny_policy", "guard", nil, map[string]any{"rules": []any{
		map[string]any{"deny_rule": []any{map[string]any{
			"denied_permissions": []any{"iam.googleapis.com/serviceAccounts.getAccessToken",
				"cloudresourcemanager.googleapis.com/projects.setIamPolicy"},
			"denied_principals": []any{"principal://x"}}}}}})
	b.config["google_iam_deny_policy.guard"] = map[string]any{"rules": []any{map[string]any{
		"deny_rule": []any{map[string]any{"denied_principals": map[string]any{
			"references": []any{"google_service_account.agent"}}}}}}}
	rendered, err := b.read(t)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rendered.CustomRoles["projects/test-project/roles/mockRole"],
		[]string{"cloudsql.instances.get"}) {
		t.Errorf("custom roles: %v", rendered.CustomRoles)
	}
	want := []string{"iam.serviceAccounts.getAccessToken", "resourcemanager.projects.setIamPolicy"}
	if !slices.Equal(rendered.Denied["planner"], want) || len(rendered.Denied["node"]) > 0 {
		t.Errorf("denied: %v", rendered.Denied)
	}
}

func TestReadRenderedFailsWhenItCannotTieABinding(t *testing.T) {
	cases := map[string]func(b *planBuilder){
		"key without the account": func(b *planBuilder) {
			b.resource("google_project_iam_member", "odd", "roles/x", map[string]any{
				"project": "test-project", "role": "roles/x", "member": mockMember})
			b.refs("google_project_iam_member.odd", "member", "google_service_account.agent",
				"each.value")
		},
		"policy resource": func(b *planBuilder) {
			b.resource("google_project_iam_policy", "all", nil, map[string]any{})
		},
		"unknown iam resource": func(b *planBuilder) {
			b.resource("google_folder_iam_member", "f", nil, map[string]any{})
		},
		"deny rule with an exception": func(b *planBuilder) {
			b.resource("google_iam_deny_policy", "guard", nil, map[string]any{"rules": []any{
				map[string]any{"deny_rule": []any{map[string]any{
					"denied_permissions":   []any{"iam.googleapis.com/roles.create"},
					"exception_principals": []any{"principal://x"}}}}}})
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			b := basePlan()
			change(b)
			if _, err := b.read(t); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestReadRenderedNeedsThePlanOfTheRun(t *testing.T) {
	if _, err := gcppermtable.ReadRendered(strings.NewReader(`{"type":"version"}`+"\n"),
		"bindings"); err == nil || !strings.Contains(err.Error(), "no plan") {
		t.Fatalf("got %v", err)
	}
	_, err := gcppermtable.ReadRendered(strings.NewReader("not json\n"), "bindings")
	if err == nil {
		t.Fatal("a line that is not JSON must fail")
	}
	if _, err := newPlan().read(t); err == nil {
		t.Fatal("a plan without accounts must fail")
	}
}

func TestV1Permission(t *testing.T) {
	cases := map[string]string{
		"iam.googleapis.com/serviceAccounts.signJwt":          "iam.serviceAccounts.signJwt",
		"cloudresourcemanager.googleapis.com/projects.delete": "resourcemanager.projects.delete",
		"compute.instances.get":                               "compute.instances.get",
	}
	for v2, want := range cases {
		if got := gcppermtable.V1Permission(v2); got != want {
			t.Errorf("V1Permission(%s) = %s, want %s", v2, got, want)
		}
	}
}

func TestReadRenderedNamesACustomRoleFromItsProjectAndRoleID(t *testing.T) {
	b := basePlan()
	b.resource("google_project_iam_custom_role", "labels", nil, map[string]any{
		"project": "my-project", "role_id": "clanker_env_address_labels",
		"name": "made-up-by-the-mock", "id": "also-made-up",
		"permissions": []any{"compute.addresses.setLabels"}})
	rendered, err := b.read(t)
	if err != nil {
		t.Fatal(err)
	}
	name := "projects/my-project/roles/clanker_env_address_labels"
	if len(rendered.CustomRoles) != 1 || !slices.Equal(rendered.CustomRoles[name],
		[]string{"compute.addresses.setLabels"}) {
		t.Errorf("custom roles: %v", rendered.CustomRoles)
	}
}
