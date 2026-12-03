package gcppermtable_test

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

const validEntry = `
  - layer: 10-network
    roles: [planner, applier]
    resource: google_compute_network
    phases: [read]
    permissions: [compute.networks.get]
    source: [test]
`

func TestTheRepositoryTableIsValid(t *testing.T) {
	table, err := gcppermtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Permissions()) < 100 {
		t.Errorf("the table names %d permissions; expected the layers and the home stack",
			len(table.Permissions()))
	}
}

func TestParseRefusesABrokenTable(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"unknown field": {"entries:" + validEntry + "    colour: red\n", "colour"},
		"no entries":    {"entries: []\n", "no entries"},
		"unknown layer": {"entries:" + strings.Replace(validEntry, "10-network", "60-x", 1),
			"layer"},
		"planner on home": {"entries:" + strings.Replace(validEntry, "10-network", "home", 1),
			"does not fit"},
		"person on a layer": {"entries:" + strings.Replace(validEntry, "planner, applier",
			"person", 1), "does not fit"},
		"planned layer": {"entries:" + validEntry + "    planned: true\n", "only an entry of home"},
		"gap without issue": {"entries:" + validEntry + "    gap: later\n",
			"must start with its issue"},
		"bad permission": {"entries:" + strings.Replace(validEntry, "compute.networks.get",
			"compute:GetNetwork", 1), "service.resource.verb"},
		"twice": {"entries:" + strings.Replace(validEntry, "compute.networks.get",
			"compute.networks.get, compute.networks.get", 1), "listed twice"},
		"relative on": {"entries:" + validEntry + "    on: projects/x\n", "full resource name"},
		"unknown phase": {"entries:" + strings.Replace(validEntry, "[read]", "[plan]", 1),
			"phase"},
		"no source": {"entries:" + strings.Replace(validEntry, "    source: [test]\n", "", 1),
			"source is required"},
		"overgrant of the person": {"entries:" + validEntry +
			"overgrants:\n  - identity: person\n    role: roles/owner\n    issue: \"#1\"\n",
			"is not planner"},
		"overgrant without issue": {"entries:" + validEntry +
			"overgrants:\n  - identity: planner\n    role: roles/owner\n    issue: soon\n",
			"must be an issue"},
		"overgrant twice": {"entries:" + validEntry + "overgrants:\n" +
			"  - {identity: planner, role: roles/owner, issue: \"#1\"}\n" +
			"  - {identity: planner, role: roles/owner, issue: \"#1\"}\n", "listed twice"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := gcppermtable.Parse([]byte(c.text), "test")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}

const secretEntry = `
  - layer: 30-data
    roles: [applier]
    resource: google_secret_manager_secret
    phases: [read]
    permissions: [secretmanager.secrets.get]
    on: "//secretmanager.googleapis.com/projects/{project}/secrets/{env}-password"
    source: [test]
`

func needsTable(t *testing.T) gcppermtable.Table {
	t.Helper()
	table, err := gcppermtable.Parse([]byte("entries:"+validEntry+secretEntry), "test")
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestNeedsResolveThePlaceholdersForEachIdentity(t *testing.T) {
	needs, err := needsTable(t).Needs(gcppermtable.Vars{Project: "p", Env: "e"})
	if err != nil {
		t.Fatal(err)
	}
	if len(needs) != 3 {
		t.Fatalf("got %d needs, want 3: %v", len(needs), needs)
	}
	last := needs[2]
	if last.Identity != "applier-30-data" ||
		last.Resource != "//secretmanager.googleapis.com/projects/p/secrets/e-password" {
		t.Errorf("got %+v", last)
	}
}

func TestNeedsKeepTheGivenIdentitiesAndNeedEveryValue(t *testing.T) {
	table := needsTable(t)
	only, err := table.Needs(gcppermtable.Vars{Project: "p", Env: "e"}, "planner")
	if err != nil || len(only) != 1 || only[0].Identity != "planner" {
		t.Errorf("Needs for the planner: %v, %v", only, err)
	}
	if _, err := table.Needs(gcppermtable.Vars{Project: "p"}); err == nil ||
		!strings.Contains(err.Error(), "{env}") {
		t.Errorf("a placeholder without a value must fail, got %v", err)
	}
}

func TestExpandRefusesAnUnknownPlaceholder(t *testing.T) {
	_, err := gcppermtable.Vars{Project: "p"}.Expand("//x/{zone}")
	if err == nil || !strings.Contains(err.Error(), "{zone}") {
		t.Fatalf("got %v", err)
	}
}

// The snapshot of the roles in the repository is in the form that WriteRoles writes, so a
// refresh changes only the roles and the source.
func TestTheRoleSnapshotRoundTrips(t *testing.T) {
	path := "../../" + gcppermtable.RolesPath
	snapshot, err := gcppermtable.LoadRoles(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := gcppermtable.WriteRoles(&out, snapshot); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Errorf("WriteRoles of %s differs from the file", path)
	}
}

func TestLoadRolesRefusesAnEmptySnapshot(t *testing.T) {
	path := t.TempDir() + "/roles.yaml"
	if err := os.WriteFile(path, []byte("source: x\nroles: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := gcppermtable.LoadRoles(path); err == nil {
		t.Fatal("an empty snapshot must fail")
	}
}
