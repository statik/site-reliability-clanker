package setup

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

// labeled is the state of a resource of Google Cloud with the label of the environment
// prod-1.
func labeled(id string) string {
	return `{"id":"` + id + `","effective_labels":{"clanker_env":"prod-1","clanker_layer":"home"}}`
}

// planner is the email of an agent identity of the environment prod-1.
const planner = "clanker-prod-1-planner@p.iam.gserviceaccount.com"

// sqlInstance is the state of a Cloud SQL instance with the labels in user_labels.
func sqlInstance(env string) string {
	return `{"id":"clanker-prod-1-core","settings":[{"tier":"db-g1-small",` +
		`"user_labels":{"clanker_env":"` + env + `"}}]}`
}

func TestTheGCPGuardPassesTheRemovalOfTheHome(t *testing.T) {
	plan := planOf(
		changeOf("google_sql_database_instance.core", `["delete"]`, sqlInstance("prod-1")),
		changeOf("google_sql_database.core", `["delete"]`, `{"id":"clanker"}`),
		changeOf("google_secret_manager_secret.core", `["delete"]`,
			labeled("projects/p/secrets/clanker-prod-1-CLANKER_PUBLIC_URL")),
		changeOf("google_secret_manager_secret_version.core", `["delete"]`, `{"id":"v1"}`),
		changeOf("google_compute_firewall.relay", `["delete"]`, `{"id":"fw"}`),
		changeOf("google_compute_instance.keycloak", `["delete"]`, labeled("vm")),
		changeOf("google_compute_disk.keycloak_data", `["delete"]`, labeled("disk")),
		changeOf("google_compute_instance_group.keycloak", `["delete"]`, `{"id":"group"}`),
		changeOf("google_service_account.core", `["delete"]`, `{"id":"sa"}`),
		changeOf("google_project_iam_custom_role.core_model", `["delete"]`,
			`{"id":"projects/p/roles/clanker_prod_1_core_model"}`))
	summary, err := guardGCPPlan(plan, "prod-1", removalTitle)
	if err != nil {
		t.Fatal(err)
	}
	if want := (PlanSummary{Title: removalTitle, Destroy: 10}); summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}
}

// Phase 2 of an upgrade replaces the template of the core, changes its group and adds the
// group to the backend service; a removal deletes the group, the template and the bucket of
// the images.
func TestTheGCPGuardPassesTheCoreOfPhaseTwo(t *testing.T) {
	upgrade := planOf(
		changeOf("google_compute_region_instance_template.core[0]", `["create","delete"]`,
			labeled("projects/p/regions/r/instanceTemplates/clanker-prod-1-core-1")),
		changeOf("google_compute_instance_group_manager.core[0]", `["update"]`,
			`{"id":"projects/p/zones/z/instanceGroupManagers/clanker-prod-1-core"}`),
		changeOf("google_compute_region_backend_service.core", `["update"]`, `{"id":"bs"}`))
	summary, err := guardGCPPlan(upgrade, "prod-1", "phase 2")
	if err != nil {
		t.Fatal(err)
	}
	if want := (PlanSummary{Title: "phase 2", Add: 1, Change: 2, Destroy: 1}); summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}
	removal := planOf(
		changeOf("google_compute_instance_group_manager.core[0]", `["delete"]`, `{"id":"g"}`),
		changeOf("google_compute_region_instance_template.core[0]", `["delete"]`, labeled("t")),
		changeOf("google_storage_bucket.images", `["delete"]`, labeled("clanker-prod-1-core-p")))
	if _, err := guardGCPPlan(removal, "prod-1", removalTitle); err != nil {
		t.Errorf("the removal: %v", err)
	}
	other := planOf(changeOf("google_compute_region_instance_template.core[0]", `["delete"]`,
		`{"id":"t","effective_labels":{"clanker_env":"prod-2"}}`))
	if _, err := guardGCPPlan(other, "prod-1", "phase 2"); err == nil ||
		!strings.Contains(err.Error(), "which carries clanker_env=prod-2") {
		t.Errorf("a template of another environment: %v", err)
	}
	bucket := planOf(changeOf("google_storage_bucket.images", `["delete"]`,
		`{"id":"b","effective_labels":{}}`))
	if _, err := guardGCPPlan(bucket, "prod-1", removalTitle); err == nil ||
		!strings.Contains(err.Error(), "which does not carry the label clanker_env") {
		t.Errorf("a bucket without the label: %v", err)
	}
}

func TestTheGCPGuardRefusesWhatTheHomeDidNotCreate(t *testing.T) {
	cases := []struct {
		name, change, want string
	}{
		{"a resource of another environment", changeOf("google_dns_managed_zone.this",
			`["delete"]`, `{"id":"z","effective_labels":{"clanker_env":"prod-2"}}`),
			"it would delete google_dns_managed_zone.this (z), which carries clanker_env=prod-2"},
		{"a resource without the label", changeOf("google_compute_address.load_balancer",
			`["update"]`, `{"id":"a","effective_labels":{"team":"x"}}`),
			"it would update google_compute_address.load_balancer (a), which does not carry " +
				"the label clanker_env"},
		{"labels in the configuration only", changeOf("google_compute_address.database",
			`["delete"]`, `{"id":"a","labels":{"clanker_env":"prod-1"}}`),
			"which does not carry the label clanker_env"},
		{"a database of another environment", changeOf("google_sql_database_instance.core",
			`["update"]`, sqlInstance("prod-2")),
			"it would update google_sql_database_instance.core (clanker-prod-1-core), which " +
				"carries clanker_env=prod-2"},
		{"a database without user labels", changeOf("google_sql_database_instance.core",
			`["update"]`, `{"id":"db","settings":[{"tier":"db-g1-small"}]}`),
			"(db), which does not carry the label clanker_env"},
		{"an import", `{"address":"google_service_account.core","mode":"managed",` +
			`"type":"google_service_account","change":{"actions":["no-op"],"before":null,` +
			`"importing":{"id":"projects/p/serviceAccounts/other"}}}`,
			"it imports google_service_account.core (projects/p/serviceAccounts/other)"},
		{"a VM of another environment", changeOf("google_compute_instance.keycloak",
			`["delete"]`, `{"id":"vm","effective_labels":{"clanker_env":"prod-2"}}`),
			"it would delete google_compute_instance.keycloak (vm), which carries " +
				"clanker_env=prod-2"},
		{"a disk without the label", changeOf("google_compute_disk.keycloak_data",
			`["update"]`, `{"id":"disk","effective_labels":{}}`),
			"it would update google_compute_disk.keycloak_data (disk), which does not carry " +
				"the label clanker_env"},
		{"an unknown type", changeOf("google_cloud_run_v2_service.other", `["delete"]`,
			labeled("i")), "for which the guard does not know where the label is"},
	}
	for _, c := range cases {
		_, err := guardGCPPlan(planOf(c.change), "prod-1", "phase 1")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
		named := "which carry the label clanker_env=prod-1"
		if err != nil && !strings.Contains(err.Error(), named) {
			t.Errorf("%s: the refusal does not name the label: %v", c.name, err)
		}
	}
}

// Only the removal may replace or delete the database of the core: a new one would be
// empty.
func TestTheGCPGuardKeepsTheDatabase(t *testing.T) {
	for _, change := range []string{
		changeOf("google_sql_database_instance.core", `["delete","create"]`,
			sqlInstance("prod-1")),
		changeOf("google_sql_database.core", `["delete"]`, `{"id":"clanker"}`),
	} {
		_, err := guardGCPPlan(planOf(change), "prod-1", "phase 1")
		if err == nil || !strings.Contains(err.Error(), "which holds all state of the control "+
			"plane. Only the removal deletes it") {
			t.Errorf("err = %v", err)
		}
		if _, err := guardGCPPlan(planOf(change), "prod-1", removalTitle); err != nil {
			t.Errorf("the removal: %v", err)
		}
	}
	update := changeOf("google_sql_database_instance.core", `["update"]`, sqlInstance("prod-1"))
	if _, err := guardGCPPlan(planOf(update), "prod-1", "phase 1"); err != nil {
		t.Errorf("an update in place, such as the tier: %v", err)
	}
}

// Each resource type of the home stack on Google Cloud must be in one list of the guard,
// or the run stops at its first plan that changes one.
func TestEveryTypeOfTheGCPHomeStackIsKnownToTheGuard(t *testing.T) {
	files, err := stack.GCP()
	if err != nil {
		t.Fatal(err)
	}
	found := declaredTypes(t, files, []string{"."})
	if len(found) < 25 || !found["google_sql_database_instance"] {
		t.Fatalf("found %d types: %v", len(found), found)
	}
	lists := [][]string{gcpHomeLabeledTypes, gcpHomeUserLabeledTypes, gcpHomeUnlabeledTypes}
	for kind := range found {
		in := 0
		for _, list := range lists {
			if slices.Contains(list, kind) {
				in++
			}
		}
		if in != 1 {
			t.Errorf("the type %s is in %d lists of the guard, want 1", kind, in)
		}
	}
	for _, list := range lists {
		for _, kind := range list {
			if !found[kind] {
				t.Errorf("the guard lists %s, which the home stack does not use", kind)
			}
		}
	}
}

// gcpLayerSources are the directories of the Terraform code that the layers on Google Cloud
// run: the stacks and the modules that they use.
var gcpLayerSources = []string{"stacks/gcp", "modules/gcp", "modules/shared"}

// gcpLayerLists returns in how many lists of the guard of the layers on Google Cloud a type
// is.
func gcpLayerLists(kind string) int {
	lists := 0
	for _, list := range [][]string{gcpLayerLabeledTypes, gcpLayerUserLabeledTypes} {
		if slices.Contains(list, kind) {
			lists++
		}
	}
	if _, isPart := gcpLayerParts[kind]; isPart {
		lists++
	}
	if _, isNamed := gcpLayerNamedTypes[kind]; isNamed {
		lists++
	}
	if _, isKept := gcpLayerKeptTypes[kind]; isKept {
		lists++
	}
	if gcpLayerRules.outside(kind) {
		lists++
	}
	return lists
}

// Each resource type of the layers on Google Cloud must be in one list of the guard.
func TestEveryTypeOfTheGCPLayersIsKnownToTheGuard(t *testing.T) {
	found := declaredTypes(t, os.DirFS("../../platform"), gcpLayerSources)
	if len(found) < 30 || !found["google_container_cluster"] || !found["helm_release"] {
		t.Fatalf("found %d types: %v", len(found), found)
	}
	for kind := range found {
		if strings.HasPrefix(kind, "aws_") {
			continue
		}
		if lists := gcpLayerLists(kind); lists != 1 {
			t.Errorf("the type %s is in %d lists of the guard of the layers, want 1", kind, lists)
		}
	}
	for _, part := range gcpLayerParts {
		if !slices.Contains(gcpLayerLabeledTypes, part.owner) {
			t.Errorf("a part belongs to %s, which the guard does not know as labeled", part.owner)
		}
	}
}

// A destroy of the layers of an environment deletes resources with the label, the parts
// of them, the names of the environment and the objects in the cluster.
func TestTheGCPLayerGuardPassesTheRemovalOfTheEnvironment(t *testing.T) {
	plan := planOf(
		changeOf("google_container_cluster.this", `["delete"]`,
			labeled("projects/p/locations/us-central1-a/clusters/clanker-prod-1")),
		changeOf("google_container_node_pool.arm", `["delete"]`,
			`{"id":"np","cluster":"clanker-prod-1"}`),
		changeOf("google_storage_bucket.this", `["delete"]`, labeled("p-prod-1-backup")),
		changeOf("google_storage_bucket_iam_member.state", `["delete"]`,
			`{"id":"b","bucket":"b/p-prod-1-backup"}`),
		changeOf("google_storage_bucket.state", `["delete"]`, labeled("p-prod-1-state")),
		changeOf("google_storage_bucket_object.layer_state", `["delete"]`,
			`{"id":"p-prod-1-state-prod-1/10-network/default.tfstate",`+
				`"bucket":"p-prod-1-state"}`),
		changeOf("random_uuid.layer_state_lineage", `["delete"]`, `{"id":"u"}`),
		changeOf("google_secret_manager_secret.postgres_admin", `["delete"]`,
			labeled("projects/p/secrets/clanker-prod-1-postgres-admin")),
		changeOf("google_secret_manager_secret_iam_member.postgres_admin", `["delete"]`,
			`{"id":"m","secret_id":"projects/p/secrets/clanker-prod-1-postgres-admin"}`),
		changeOf("google_secret_manager_secret_version.postgres_admin", `["delete"]`,
			`{"id":"v","secret":"projects/p/secrets/clanker-prod-1-postgres-admin"}`),
		changeOf("google_service_account.agent", `["delete"]`,
			`{"id":"a","account_id":"clanker-prod-1-planner"}`),
		changeOf("google_service_account_iam_binding.broker_token_creator", `["delete"]`,
			`{"id":"b","service_account_id":"projects/p/serviceAccounts/`+
				`clanker-prod-1-apply-10@p.iam.gserviceaccount.com"}`),
		changeOf("google_project_iam_member.project", `["delete"]`,
			`{"id":"m","member":"serviceAccount:`+planner+`"}`),
		changeOf("google_project_iam_custom_role.address_labels", `["delete"]`,
			`{"id":"r","role_id":"clanker_prod_1_address_labels"}`),
		changeOf("google_iam_deny_policy.guard", `["delete"]`,
			`{"id":"d","name":"clanker-prod-1-agent-guard"}`),
		changeOf("google_project_service.required", `["delete"]`,
			`{"id":"p/compute.googleapis.com","service":"compute.googleapis.com",`+
				`"disable_on_destroy":false}`),
		changeOf("google_sql_database_instance.this", `["delete"]`, sqlInstance("prod-1")),
		changeOf("kubernetes_namespace_v1.app", `["delete"]`, `{"id":"app"}`),
		changeOf("random_id.suffix", `["delete"]`, `{"id":"x"}`))
	summary, err := GuardGCPLayerPlan(plan, "prod-1", "00-bootstrap", removalTitle)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Destroy != 19 {
		t.Errorf("summary = %+v", summary)
	}
}

func TestTheGCPLayerGuardRefusesWhatTheEnvironmentDidNotCreate(t *testing.T) {
	cases := []struct {
		name    string
		changes []string
		want    string
	}{
		{"the account of the core", []string{changeOf("google_service_account.agent",
			`["delete"]`, `{"id":"a","account_id":"clanker-prod-1-core"}`)},
			"(clanker-prod-1-core), which is a part of the home of the control plane"},
		{"an account of another environment", []string{changeOf(
			"google_service_account.agent", `["delete"]`,
			`{"id":"a","account_id":"clanker-prod-2-planner"}`)},
			"whose account_id does not start with clanker-prod-1-"},
		{"a grant to the core", []string{changeOf("google_project_iam_member.project",
			`["delete"]`, `{"id":"m","member":"serviceAccount:clanker-prod-1-core@p.iam"}`)},
			"which is a part of the home of the control plane"},
		{"a grant to a person", []string{changeOf("google_project_iam_member.project",
			`["delete"]`, `{"id":"m","member":"user:someone@example.com"}`)},
			"whose member does not start with serviceaccount:clanker-prod-1-"},
		{"a grant on the account of the core", []string{changeOf(
			"google_service_account_iam_member.x", `["delete"]`,
			`{"id":"m","service_account_id":"projects/p/serviceAccounts/clanker-prod-1-core@p"}`)},
			"which is a part of the home of the control plane"},
		{"a role of another environment", []string{changeOf(
			"google_project_iam_custom_role.address_labels", `["delete"]`,
			`{"id":"r","role_id":"clanker_prod_2_address_labels"}`)},
			"whose role_id does not start with clanker_prod_1_"},
		{"the role of the model of the core", []string{changeOf(
			"google_project_iam_custom_role.x", `["update"]`,
			`{"id":"r","role_id":"clanker_prod_1_core_model"}`)},
			"(clanker_prod_1_core_model), which is a part of the home of the control plane"},
		{"an API that the destroy disables", []string{changeOf(
			"google_project_service.required", `["delete"]`,
			`{"id":"p/sqladmin.googleapis.com","service":"sqladmin.googleapis.com",`+
				`"disable_on_destroy":true}`)},
			"and so disable the API sqladmin.googleapis.com of the whole project"},
		{"a version of a secret that is not in the plan", []string{changeOf(
			"google_secret_manager_secret_version.x", `["delete"]`,
			`{"id":"v","secret":"projects/p/secrets/clanker-prod-1-CLANKER_DATABASE_URL"}`)},
			"and the plan holds no google_secret_manager_secret with that ID"},
		{"a node pool of a cluster of another environment", []string{
			changeOf("google_container_cluster.this", `["no-op"]`,
				`{"id":"projects/p/locations/l/clusters/c","effective_labels":`+
					`{"clanker_env":"prod-2"}}`),
			changeOf("google_container_node_pool.arm", `["delete"]`, `{"id":"np","cluster":"c"}`)},
			"which belongs to the google_container_cluster c, which carries clanker_env=prod-2"},
		{"a bucket without the label", []string{changeOf("google_storage_bucket.other",
			`["delete"]`, `{"id":"b","effective_labels":{}}`)},
			"which does not carry the label clanker_env"},
		{"a state object in a bucket that is not in the plan", []string{changeOf(
			"google_storage_bucket_object.layer_state", `["delete"]`,
			`{"id":"o","bucket":"p-prod-1-state"}`)},
			"and the plan holds no google_storage_bucket with that ID"},
		{"a state object in a bucket of another environment", []string{
			changeOf("google_storage_bucket.state", `["no-op"]`,
				`{"id":"p-prod-2-state","effective_labels":{"clanker_env":"prod-2"}}`),
			changeOf("google_storage_bucket_object.layer_state", `["delete"]`,
				`{"id":"o","bucket":"p-prod-2-state"}`)},
			"which belongs to the google_storage_bucket p-prod-2-state, which carries " +
				"clanker_env=prod-2"},
	}
	for _, c := range cases {
		_, err := GuardGCPLayerPlan(planOf(c.changes...), "prod-1", "00-bootstrap",
			removalTitle)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}
