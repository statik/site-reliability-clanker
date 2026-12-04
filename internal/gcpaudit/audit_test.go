package gcpaudit_test

import (
	"context"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	iam "google.golang.org/api/iam/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpaudit"
	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// TestMain removes every Google sign-in of the environment, so that no client of a test
// finds credentials of this user, and no test reaches Google.
func TestMain(m *testing.M) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GOOGLE_") || strings.HasPrefix(name, "CLOUDSDK_") ||
			strings.HasPrefix(name, "AWS_") {
			os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
}

const project = gcptest.DefaultID

func services(t *testing.T, p *gcptest.Project) gcpaudit.Services {
	t.Helper()
	gcptest.Start(t, p)
	s, err := gcpaudit.NewServices(t.Context(),
		oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "token"}), project, p.URL())
	if err != nil {
		t.Fatal(err)
	}
	s.Pause = func(context.Context, time.Duration) error { return nil }
	return s
}

func TestCheckNamesSortsTheNamesThatIAMDoesNotKnowOrTreatsSpecially(t *testing.T) {
	p := &gcptest.Project{Survey: &gcptest.Survey{Organization: "1234"},
		Audit: &gcptest.Audit{PageSize: 2, Testable: []*iam.Permission{
			{Name: "compute.networks.get"},
			{Name: "compute.networks.create", ApiDisabled: true},
			{Name: "run.jobs.create", CustomRolesSupportLevel: "NOT_SUPPORTED"},
			{Name: "old.things.get", Stage: "DEPRECATED"},
			{Name: "alias.things.get", PrimaryPermission: "primary.things.get"},
		}, OrganizationTestable: []*iam.Permission{{Name: "iam.denypolicies.create"}}}}
	s := services(t, p)
	report, err := gcpaudit.CheckNames(t.Context(), s, project, []string{
		"compute.networks.get", "compute.networks.create", "run.jobs.create", "old.things.get",
		"alias.things.get", "iam.denypolicies.create", "made.up.name"})
	if err != nil {
		t.Fatal(err)
	}
	want := gcpaudit.NameReport{Checked: 7, Unknown: []string{"made.up.name"},
		OrganizationOnly:  []string{"iam.denypolicies.create"},
		APIDisabled:       []string{"compute.networks.create"},
		NotForCustomRoles: []string{"run.jobs.create (NOT_SUPPORTED)"},
		Deprecated:        []string{"old.things.get"},
		Aliases:           map[string]string{"alias.things.get": "primary.things.get"},
		Organization:      "organizations/1234"}
	if !reflect.DeepEqual(report, want) || report.Problems() != 2 {
		t.Errorf("got %+v\nwant %+v", report, want)
	}
	if pages := len(p.Calls("iam.permissions.queryTestablePermissions")); pages != 4 {
		t.Errorf("got %d pages, want 3 of the project and 1 of the organization", pages)
	}
}

func TestCheckNamesWithoutAnOrganizationCountsAMissingNameAsUnknown(t *testing.T) {
	p := &gcptest.Project{Audit: &gcptest.Audit{Testable: []*iam.Permission{
		{Name: "compute.networks.get"}}}}
	report, err := gcpaudit.CheckNames(t.Context(), services(t, p), project,
		[]string{"iam.denypolicies.create"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(report.Unknown, []string{"iam.denypolicies.create"}) ||
		!strings.Contains(report.Note, "no organization") {
		t.Errorf("report: %+v", report)
	}
}

func TestCheckNamesSaysWhatToDoWhenIAMIsDisabled(t *testing.T) {
	p := &gcptest.Project{}
	s := services(t, p)
	p.Fail("iam.permissions.queryTestablePermissions", gcptest.Error{
		Status: http.StatusForbidden, Reason: "accessNotConfigured",
		Message: "IAM API has not been used in project 0 before or it is disabled."})
	_, err := gcpaudit.CheckNames(t.Context(), s, project, []string{"a.b.c"})
	if err == nil || !strings.Contains(err.Error(), "iam.googleapis.com is not enabled") {
		t.Fatalf("got %v", err)
	}
}

func TestCheckNamesWaitsWhileGoogleThrottles(t *testing.T) {
	p := &gcptest.Project{Audit: &gcptest.Audit{Testable: []*iam.Permission{{Name: "a.b.c"}}}}
	s := services(t, p)
	p.FailOnce("iam.permissions.queryTestablePermissions", gcptest.Error{
		Status: http.StatusTooManyRequests, Reason: "rateLimitExceeded", Message: "slow down"})
	if _, err := gcpaudit.CheckNames(t.Context(), s, project, []string{"a.b.c"}); err != nil {
		t.Fatal(err)
	}
	if calls := len(p.Calls("iam.permissions.queryTestablePermissions")); calls != 2 {
		t.Errorf("got %d calls, want 2", calls)
	}
}

func TestFetchRolesAndDiffRoles(t *testing.T) {
	p := &gcptest.Project{Audit: &gcptest.Audit{Roles: map[string][]string{
		"roles/compute.viewer": {"compute.networks.get", "compute.zones.list"}}}}
	s := services(t, p)
	roles, err := gcpaudit.FetchRoles(t.Context(), s, project, []string{"roles/compute.viewer"})
	if err != nil {
		t.Fatal(err)
	}
	diffs := gcpaudit.DiffRoles(map[string][]string{
		"roles/compute.viewer": {"compute.networks.get", "compute.firewalls.get"}}, roles)
	if len(diffs) != 1 || !slices.Equal(diffs[0].Added, []string{"compute.zones.list"}) ||
		!slices.Equal(diffs[0].Removed, []string{"compute.firewalls.get"}) {
		t.Errorf("diffs: %+v", diffs)
	}
	if _, err := gcpaudit.FetchRoles(t.Context(), s, project,
		[]string{"roles/none"}); err == nil {
		t.Error("a role that does not exist must fail")
	}
}

const table = `entries:
  - layer: 30-data
    roles: [applier]
    resource: google_sql_user
    phases: [read]
    permissions: [cloudsql.users.list, cloudsql.instances.get]
    source: [test]
  - layer: 30-data
    roles: [planner, applier]
    resource: google_sql_database_instance
    phases: [read]
    permissions: [cloudsql.instances.get]
    source: [test]
  - layer: 30-data
    roles: [applier]
    resource: google_secret_manager_secret
    phases: [read]
    permissions: [secretmanager.secrets.get]
    on: "//secretmanager.googleapis.com/projects/{project}/secrets/{env}-password"
    source: [test]
  - layer: 20-cluster
    roles: [applier]
    resource: google_container_node_pool
    phases: [create]
    permissions: [iam.serviceAccounts.actAs]
    on: "//iam.googleapis.com/projects/{project}/serviceAccounts/{node_account}"
    source: [test]
`

func loadTable(t *testing.T) gcppermtable.Table {
	t.Helper()
	parsed, err := gcppermtable.Parse([]byte(table), "test")
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestAccessesAreDistinctAndSayWhatValueIsMissing(t *testing.T) {
	accesses := gcpaudit.Accesses(loadTable(t), "applier-30-data",
		gcppermtable.Vars{Project: project})
	if len(accesses) != 3 {
		t.Fatalf("got %d accesses, want 3: %+v", len(accesses), accesses)
	}
	if !slices.Equal(accesses[1].Entries, []int{1, 2}) {
		t.Errorf("cloudsql.instances.get is needed by entries 1 and 2: %+v", accesses[1])
	}
	if !strings.Contains(accesses[2].Skip, "{env}") {
		t.Errorf("the secret needs a value for env: %+v", accesses[2])
	}
}
