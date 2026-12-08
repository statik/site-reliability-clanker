package setup

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// The resource types of the layers of an environment on Google Cloud (platform/stacks/gcp,
// with the modules that they use), by how the guard knows that a resource is of the
// environment. TestEveryTypeOfTheGCPLayersIsKnownToTheGuard keeps the lists complete.
//
// As on AWS, the guard takes no resource without a label on trust: the agents of the core
// write the states of the layers 10 to 50.
var (
	// gcpLayerLabeledTypes carry the label in effective_labels: each layer has clanker_env
	// in the default labels of its provider.
	gcpLayerLabeledTypes = []string{"google_compute_address", "google_container_cluster",
		"google_filestore_instance", "google_secret_manager_secret", "google_storage_bucket"}
	// gcpLayerUserLabeledTypes carry the label in settings.user_labels: the provider gives
	// Cloud SQL no default labels, so the module sets them.
	gcpLayerUserLabeledTypes = []string{"google_sql_database_instance"}
	// gcpLayerParts carry no label. Each names the resource that it belongs to, by its ID or
	// by the last part of its ID, which carries the label and is in the same plan.
	gcpLayerParts = map[string]partOf{
		"google_container_node_pool": {field: "cluster", owner: "google_container_cluster"},
		"google_secret_manager_secret_iam_member": {field: "secret_id",
			owner: "google_secret_manager_secret"},
		"google_secret_manager_secret_version": {field: "secret",
			owner: "google_secret_manager_secret"},
		"google_storage_bucket_iam_member": {field: "bucket", owner: "google_storage_bucket"},
		// The empty states of the layers that 00-bootstrap writes in the state bucket.
		"google_storage_bucket_object": {field: "bucket", owner: "google_storage_bucket"},
	}
	// gcpLayerNamedTypes carry no label and are of the environment by their name: the
	// service accounts clanker-<env>-<role> and what grants a role to them or on them, the
	// custom roles clanker_<env>_<name> and the deny policy clanker-<env>-agent-guard. The
	// names clanker-<env>-core* and clanker_<env>_core* are of the home, which no layer
	// changes.
	gcpLayerNamedTypes = map[string]namedBy{
		"google_iam_deny_policy": {field: "name", prefix: "clanker-%s-", base: true},
		"google_project_iam_custom_role": {field: "role_id", prefix: "clanker_%s_",
			underscores: true, home: "clanker_%s_core"},
		"google_project_iam_member": {field: "member", prefix: "serviceaccount:clanker-%s-",
			home: "serviceaccount:clanker-%s-core"},
		"google_service_account": {field: "account_id", prefix: "clanker-%s-",
			home: "clanker-%s-core"},
		"google_service_account_iam_binding": {field: "service_account_id",
			prefix: "clanker-%s-", home: "clanker-%s-core", base: true},
		"google_service_account_iam_member": {field: "service_account_id",
			prefix: "clanker-%s-", home: "clanker-%s-core", base: true},
	}
	// gcpLayerKeptTypes carry no label, and their state says whether a change is safe.
	gcpLayerKeptTypes = map[string]func(plannedChange, string) (string, error){
		"google_project_service": keepsTheAPI,
	}
	// gcpLayerOutsideTypes have no object in the project. The resources of Kubernetes and
	// Helm are in the cluster of the environment.
	gcpLayerOutsideTypes = []string{"helm_release", "random_id", "random_password",
		"random_uuid", "terraform_data"}
)

// gcpLayerRules guard the plans of the layers on Google Cloud.
var gcpLayerRules = planRules{mark: "label", labeled: gcpLayerLabeledTypes,
	userLabeled: gcpLayerUserLabeledTypes, parts: gcpLayerParts, named: gcpLayerNamedTypes,
	kept: gcpLayerKeptTypes,
	outside: func(kind string) bool {
		return strings.HasPrefix(kind, "kubernetes_") || slices.Contains(gcpLayerOutsideTypes, kind)
	}}

// keepsTheAPI returns why the guard refuses to delete or replace an API of the project that
// the destroy would disable, or "". 00-bootstrap leaves each API enabled at its removal:
// other environments and other people of the project use them.
func keepsTheAPI(change plannedChange, verb string) (string, error) {
	var prior struct {
		Service          string `json:"service"`
		DisableOnDestroy bool   `json:"disable_on_destroy"`
	}
	if err := json.Unmarshal(change.Change.Before, &prior); err != nil {
		return "", fmt.Errorf("read the state of %s in the plan: %w", change.Address, err)
	}
	if verb == "update" || !prior.DisableOnDestroy {
		return "", nil
	}
	return fmt.Sprintf("it would %s %s and so disable the API %s of the whole project", verb,
		change.Address, prior.Service), nil
}

// GuardGCPLayerPlan reads a plan of a layer of an environment on Google Cloud in the JSON of
// `tofu show -json`, as GuardLayerPlan reads one on AWS, and refuses an import or a change
// of a resource that the rules do not find to be of the environment.
func GuardGCPLayerPlan(data []byte, env, layer, title string) (PlanSummary, error) {
	return checkPlan(data, env, "layer "+layer, title, gcpLayerRules)
}
