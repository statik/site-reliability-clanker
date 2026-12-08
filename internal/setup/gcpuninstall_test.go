package setup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/cloudasset/v1"
	crm "google.golang.org/api/cloudresourcemanager/v3"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/iam/v1"
	sqladmin "google.golang.org/api/sqladmin/v1"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// finalBackup is the backup that Cloud SQL takes when it deletes the database of the stage.
var finalBackup = &sqladmin.Backup{Name: "projects/fixture-project/backups/final-1",
	Instance: "clanker-test-core", Type: "FINAL", State: "SUCCESSFUL"}

// installed is a stage whose phase 1 ran, with what another owner keeps in the project.
func installed(t *testing.T) *gcpStage {
	t.Helper()
	s := newGCPStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	s.installer.proofTime = 20 * time.Millisecond
	s.project.Resources["global/firewalls"] = []any{&compute.Firewall{Name: "default-ssh"}}
	s.project.Resources["regions/us-central1/routers"] = []any{&compute.Router{Name: "edge"}}
	s.project.Backups = []*sqladmin.Backup{
		{Name: "projects/fixture-project/backups/other", Instance: "other-db", Type: "FINAL"},
		{Name: "projects/fixture-project/backups/daily", Instance: "clanker-test-core",
			Type: "AUTOMATED"}, finalBackup}
	s.project.Audit = &gcptest.Audit{Accounts: map[string]*iam.ServiceAccount{
		"other@fixture-project.iam.gserviceaccount.com": {
			Email: "other@fixture-project.iam.gserviceaccount.com"}},
		Policy: &crm.Policy{Version: 3}}
	return s
}

func (s *gcpStage) uninstall(in GCPInstallInput) error {
	s.lines, s.steps = nil, nil
	return s.installer.Uninstall(s.t.Context(), in, s.report())
}

func TestTheGCPRemovalRemovesTheHomeAndKeepsTheFinalBackup(t *testing.T) {
	s := installed(t)
	s.project.BackupRuns = append(s.project.BackupRuns,
		&sqladmin.BackupRun{Id: 41, Instance: "clanker-test-core", Type: "ON_DEMAND",
			Status: "SUCCESSFUL", Description: upgradeBackupPrefix + "a to b"},
		&sqladmin.BackupRun{Id: 42, Instance: "clanker-test-core", Type: "AUTOMATED",
			Status: "SUCCESSFUL"},
		&sqladmin.BackupRun{Id: 43, Instance: "clanker-test-core", Type: "ON_DEMAND",
			Status: "SUCCESSFUL", Description: "taken by a person"})
	s.project.Images["other-image"] = &compute.Image{Name: "other-image",
		Labels: map[string]string{"clanker_env": "test"}}
	// Asset Inventory shows the VM of Keycloak in its first answer, after its deletion.
	s.project.Assets = [][]*cloudasset.ResourceSearchResult{{{
		Name: "//compute.googleapis.com/projects/fixture-project/zones/us-central1-a/" +
			"instances/k",
		AssetType: "compute.googleapis.com/Instance",
		Labels:    map[string]string{"clanker_env": "test"}}},
		{{Name: "//sqladmin.googleapis.com/projects/fixture-project/backups/final-1",
			AssetType: "sqladmin.googleapis.com/Backup",
			Labels:    map[string]string{"clanker_env": "test"}},
			{Name: "//dns.googleapis.com/projects/fixture-project/managedZones/other",
				AssetType: "dns.googleapis.com/ManagedZone",
				Labels:    map[string]string{"clanker_env": "test-2"}}}}
	if err := s.uninstall(GCPInstallInput{Env: "test"}); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !slices.Equal(s.steps, GCPRemoveSteps) {
		t.Errorf("steps = %v", s.steps)
	}
	calls := s.calls()
	unprotect := "-target=google_sql_database_instance.core " +
		"-var=database_deletion_protection=false -var=database_final_backup=true"
	destroy := "-destroy -var=database_deletion_protection=false -var=database_final_backup=true"
	if !strings.Contains(calls, unprotect) || !strings.Contains(calls, destroy) ||
		strings.Index(calls, unprotect) > strings.Index(calls, destroy) {
		t.Errorf("the removal did not unprotect the database before the destroy:\n%s", calls)
	}
	record := s.record()
	if record.FinalBackup != finalBackup.Name || record.Installed || record.Env != "test" {
		t.Errorf("record = %+v", record)
	}
	for _, line := range []string{"Delete the NS records of gcp.example.com in its parent zone",
		"The runner images went with the repository projects/fixture-project/locations/" +
			"us-central1/repositories/clanker-test-core.",
		"1 resources of the environment are left. The step asks again",
		"Nothing of the environment test is left",
		"Cloud SQL keeps the final backup projects/fixture-project/backups/final-1"} {
		if !strings.Contains(s.log(), line) {
			t.Errorf("the log lacks %q:\n%s", line, s.log())
		}
	}
	if _, err := os.Stat(filepath.Join(s.state, "applied")); err == nil {
		t.Error("the state of the home stack still holds resources")
	}
	kept := []int64{}
	for _, run := range s.project.BackupRuns {
		kept = append(kept, run.Id)
	}
	if !slices.Equal(kept, []int64{42, 43}) {
		t.Errorf("backup runs = %v, want the automatic one and the one of a person", kept)
	}
	if _, found := s.project.Images[imageOf(s.core.want)]; found ||
		s.project.Images["other-image"] == nil || len(s.project.Images) != 1 {
		t.Errorf("images = %v, want only the image of another owner", s.project.Images)
	}
	if record.CoreImage != "" || len(record.Images) != 0 ||
		record.Runner != (gcpRunnerImage{}) || record.RunnerDigest != "" {
		t.Errorf("the record keeps the core or the runner: %+v", record)
	}
}

// The runner images are in the repository of the home, which the destroy deletes. When the
// repository is still there, the removal deletes its runner images, and the proof names the
// repository.
func TestTheGCPRemovalDeletesTheRunnerImagesOfARepositoryThatIsLeft(t *testing.T) {
	s := installed(t)
	s.project.Repositories = map[string][]string{"clanker-test-core": {"runner", "paperboat"},
		"other": {"runner"}}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "step 10 of 10 (Check that nothing is left)") ||
		!strings.Contains(err.Error(), "Artifact Registry repositories clanker-test-core") {
		t.Fatalf("err = %v\n%s", err, s.log())
	}
	deletes := s.project.Calls("artifactregistry.packages.delete")
	if len(deletes) != 1 || !strings.Contains(deletes[0].Path,
		"/locations/us-central1/repositories/clanker-test-core/packages/runner?") {
		t.Errorf("package deletions = %+v", deletes)
	}
	want := map[string][]string{"clanker-test-core": {"paperboat"}, "other": {"runner"}}
	for id, packages := range want {
		if !slices.Equal(s.project.Repositories[id], packages) {
			t.Errorf("repository %s holds %v, want %v", id, s.project.Repositories[id], packages)
		}
	}
	checkText(t, "the log", s.log(), "Deleted the runner images in projects/fixture-project/"+
		"locations/us-central1/repositories/clanker-test-core.")
}

func TestTheGCPRemovalWithoutAFinalBackup(t *testing.T) {
	s := installed(t)
	if err := s.uninstall(GCPInstallInput{Env: "test", NoFinalBackup: true}); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !strings.Contains(s.calls(), "-var=database_final_backup=false") {
		t.Errorf("tofu calls:\n%s", s.calls())
	}
	// The one list of the backups is the proof, which looks for the backups of upgrades.
	if len(s.project.Calls("sqladmin.backups.list")) != 1 || s.record().FinalBackup != "" ||
		!strings.Contains(s.log(), "You chose no final backup of the database.") {
		t.Error("the removal looked for a final backup that the person did not want")
	}
}

// The proof lists what is left of each kind: by the label in Asset Inventory, and by the
// names of the home for the types without labels.
func TestTheGCPRemovalProvesThatNothingIsLeft(t *testing.T) {
	s := installed(t)
	s.project.Assets = [][]*cloudasset.ResourceSearchResult{{{
		Name:      "//sqladmin.googleapis.com/projects/fixture-project/instances/clanker-test-core",
		AssetType: "sqladmin.googleapis.com/Instance",
		Labels:    map[string]string{"clanker_env": "test"}}}}
	s.project.Resources["global/firewalls"] = append(s.project.Resources["global/firewalls"],
		&compute.Firewall{Name: "clanker-test-core-iap-relay"},
		&compute.Firewall{Name: "clanker-test-core-runner-deny"})
	s.project.Resources["regions/us-central1/healthChecks"] = []any{
		&compute.HealthCheck{Name: "clanker-test-core"},
		&compute.HealthCheck{Name: "clanker-test-core-idp"}}
	s.project.Resources["aggregated/instances"] = []any{
		&compute.Instance{Name: "clanker-test-core-idp"}, &compute.Instance{Name: "other"}}
	s.project.Resources["aggregated/disks"] = []any{
		&compute.Disk{Name: "clanker-test-core-idp"},
		&compute.Disk{Name: "clanker-test-core-idp-data"}}
	s.project.Resources["aggregated/instanceGroups"] = []any{
		&compute.InstanceGroup{Name: "clanker-test-core-idp"},
		&compute.InstanceGroup{Name: "clanker-test2-core-idp"}}
	for _, email := range []string{"clanker-test-core@fixture-project.iam.gserviceaccount.com",
		"clanker-test-core-rp@fixture-project.iam.gserviceaccount.com"} {
		s.project.Audit.Accounts[email] = &iam.ServiceAccount{Email: email}
	}
	s.project.Jobs = []string{"clanker-test-core-planner", "clanker-test2-core-planner",
		"other-job"}
	s.project.Repositories = map[string][]string{"clanker-test-core-quay": nil,
		"other-repo": nil}
	s.project.Audit.Policy.Bindings = []*crm.Binding{{Role: "roles/secretmanager.viewer",
		Members: []string{"deleted:serviceAccount:clanker-test-core@fixture-project." +
			"iam.gserviceaccount.com?uid=1"}}}
	s.project.Secrets = map[string][]byte{"clanker-test-CLANKER_PUBLIC_URL": nil,
		"clanker-test2-CLANKER_PUBLIC_URL": nil}
	s.project.SQLInstances = []*sqladmin.DatabaseInstance{{Name: "clanker-test-core"},
		{Name: "clanker-test-core2"}}
	s.coreLeft()
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "step 10 of 10 (Check that nothing is left)") {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{
		"resources with the label sqladmin.googleapis.com/Instance",
		"service accounts clanker-test-core@fixture-project.iam.gserviceaccount.com",
		"firewall rules clanker-test-core-iap-relay",
		"firewall rules clanker-test-core-runner-deny", "health checks clanker-test-core",
		"health checks clanker-test-core-idp", "VMs clanker-test-core-idp",
		"disks clanker-test-core-idp-data", "instance groups clanker-test-core-idp",
		"secrets clanker-test-CLANKER_PUBLIC_URL", "Cloud SQL instances clanker-test-core",
		"members of the IAM policy of the project roles/secretmanager.viewer deleted:",
		"managed instance groups clanker-test-core", "instance templates clanker-test-core-1",
		"images clanker-test-core-unlabeled",
		"service accounts clanker-test-core-rp@fixture-project.iam.gserviceaccount.com",
		"Cloud Run jobs clanker-test-core-planner",
		"Artifact Registry repositories clanker-test-core-quay",
		"backups of upgrades projects/fixture-project/backups/upgrade-1 (" +
			upgradeBackupPrefix + "a to b)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the proof does not name %q: %v", want, err)
		}
	}
	for _, other := range []string{"default-ssh", "edge", "clanker-test2-", "clanker-test-core2",
		"other@", "VMs other", "by a person", "backups/daily", "images other", "other-job",
		"other-repo"} {
		if strings.Contains(err.Error(), other) {
			t.Errorf("the proof names %q, which is not of the environment: %v", other, err)
		}
	}
}

// coreLeft leaves parts of the core in the project, as a destroy that stopped would, with
// parts of other owners beside them.
func (s *gcpStage) coreLeft() {
	s.project.Resources["aggregated/instanceGroupManagers"] = []any{
		&compute.InstanceGroupManager{Name: "clanker-test-core"},
		&compute.InstanceGroupManager{Name: "other-group"}}
	s.project.Resources["regions/us-central1/instanceTemplates"] = []any{
		&compute.InstanceTemplate{Name: "clanker-test-core-1"}}
	s.project.Images["clanker-test-core-unlabeled"] = &compute.Image{
		Name: "clanker-test-core-unlabeled"}
	s.project.Images["other"] = &compute.Image{Name: "other"}
	s.project.Backups = append(s.project.Backups,
		&sqladmin.Backup{Name: "projects/fixture-project/backups/upgrade-1",
			Instance: "clanker-test-core", Type: "ON_DEMAND",
			Description: upgradeBackupPrefix + "a to b"},
		&sqladmin.Backup{Name: "projects/fixture-project/backups/person",
			Instance: "clanker-test-core", Type: "ON_DEMAND", Description: "by a person"})
}

func TestTheGCPRemovalNeedsTheInputsOfThisMachine(t *testing.T) {
	s := newGCPStage(t)
	if err := s.uninstall(GCPInstallInput{Env: "test"}); err == nil ||
		!strings.Contains(err.Error(), "has no "+filepath.Join(s.installer.Root, "test",
			"home.tfvars.json")) {
		t.Fatalf("err = %v", err)
	}
}

// The plan of the removal goes through the guard: it deletes only what has the label of the
// environment.
func TestTheGCPRemovalRefusesToDeleteWhatTheHomeDidNotCreate(t *testing.T) {
	s := installed(t)
	plan := planOf(changeOf("google_artifact_registry_repository.core", `["delete"]`,
		`{"id":"r","effective_labels":{"team":"x"}}`))
	if err := os.WriteFile(filepath.Join(s.state, "plan.json"), plan, 0o600); err != nil {
		t.Fatal(err)
	}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "which does not carry the label clanker_env") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.state, "applied")); err != nil {
		t.Error("a refused plan removed the home")
	}
}
