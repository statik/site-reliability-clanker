package setup

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"google.golang.org/api/iam/v1"
)

const rolesOfTheProject = "projects/fixture-project/roles/"

func roleOf(id string, deleted bool) *iam.Role {
	return &iam.Role{Name: rolesOfTheProject + id, Deleted: deleted}
}

// A custom role has no labels. The proof lists the roles of the home and of 00-bootstrap by
// ID. A deleted role stays in the project for some days, so it is removed; a live one is
// left.
func TestTheGCPRemovalProofTreatsADeletedCustomRoleAsRemoved(t *testing.T) {
	s := installed(t)
	s.project.Audit.CustomRoles = map[string]*iam.Role{
		rolesOfTheProject + "clanker_test_core_model":      roleOf("clanker_test_core_model", true),
		rolesOfTheProject + "clanker_test_address_labels":  roleOf("clanker_test_address_labels", true),
		rolesOfTheProject + "clanker_test_other":           roleOf("clanker_test_other", false),
		rolesOfTheProject + "clanker_test2_core_model":     roleOf("clanker_test2_core_model", false),
		rolesOfTheProject + "clanker_test2_address_labels": roleOf("clanker_test2_address_labels", false)}
	if err := s.uninstall(GCPInstallInput{Env: "test"}); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
}

func TestTheGCPRemovalProofNamesALiveCustomRoleAsLeft(t *testing.T) {
	s := installed(t)
	s.project.Audit.CustomRoles = map[string]*iam.Role{
		rolesOfTheProject + "clanker_test_core_model":     roleOf("clanker_test_core_model", false),
		rolesOfTheProject + "clanker_test_address_labels": roleOf("clanker_test_address_labels", false),
		rolesOfTheProject + "clanker_test2_core_model":    roleOf("clanker_test2_core_model", false)}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil {
		t.Fatal("the proof passes with live custom roles")
	}
	for _, want := range []string{"custom roles " + rolesOfTheProject + "clanker_test_core_model",
		"custom roles " + rolesOfTheProject + "clanker_test_address_labels"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the proof does not name %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "clanker_test2") {
		t.Errorf("the proof names a role of another environment: %v", err)
	}
}

// The environment prod-core has the role clanker_prod_core_core_model, which a prefix of the
// environment prod would match.
func TestTheCustomRolesOfAnEnvironmentAreNotThoseOfAnEnvironmentWithItsNameAsPrefix(t *testing.T) {
	prod, prodCore := &gcpRun{}, &gcpRun{}
	prod.in.Env, prodCore.in.Env = "prod", "prod-core"
	if !slices.Contains(prodCore.customRoleIDs(), "clanker_prod_core_core_model") {
		t.Fatalf("roles of prod-core: %v", prodCore.customRoleIDs())
	}
	for _, id := range prod.customRoleIDs() {
		if slices.Contains(prodCore.customRoleIDs(), id) {
			t.Errorf("the role %s is of prod and of prod-core", id)
		}
	}
}

var (
	roleResource = regexp.MustCompile(
		`(?s)resource\s+"google_project_iam_custom_role"\s+"[^"]+"\s*\{.*?\n\s*role_id\s*=\s*` +
			`([^\n]+)`)
	roleSuffix = regexp.MustCompile(
		`^"clanker_\$\{replace\(var\.env_name, "-", "_"\)\}_([a-z_]+)"$`)
	localValue = regexp.MustCompile(`(?m)^\s*(\w+)\s*=\s*("clanker_[^\n]+")\s*$`)
)

// The role IDs of each .tf file of the home stack and of 00-bootstrap, as suffixes.
func customRoleSuffixesInTerraform(t *testing.T, roots ...string) []string {
	t.Helper()
	found := []string{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(file, ".tf") {
				return err
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			text := string(data)
			for _, match := range roleResource.FindAllStringSubmatch(text, -1) {
				expression := strings.TrimSpace(match[1])
				if name, isLocal := strings.CutPrefix(expression, "local."); isLocal {
					for _, local := range localValue.FindAllStringSubmatch(text, -1) {
						if local[1] == name {
							expression = local[2]
						}
					}
				}
				suffix := roleSuffix.FindStringSubmatch(expression)
				if suffix == nil {
					t.Errorf("%s: the role_id %s is not clanker_${replace(var.env_name, "+
						"\"-\", \"_\")}_<suffix>; the proof of the removal cannot name it", file,
						expression)
					continue
				}
				found = append(found, suffix[1])
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func TestTheProofOfTheGCPRemovalNamesEachCustomRoleOfTheStacks(t *testing.T) {
	found := customRoleSuffixesInTerraform(t, "stack/gcp",
		filepath.Join("..", "..", "platform", "modules", "gcp"),
		filepath.Join("..", "..", "platform", "stacks", "gcp"))
	if len(found) < len(gcpCustomRoleSuffixes) {
		t.Errorf("the .tf files make %v; the proof names %v", found, gcpCustomRoleSuffixes)
	}
	for _, suffix := range found {
		if !slices.Contains(gcpCustomRoleSuffixes, suffix) {
			t.Errorf("a stack makes the custom role clanker_<env>_%s, which the proof of the "+
				"removal does not name: add it to gcpCustomRoleSuffixes", suffix)
		}
	}
	for _, suffix := range gcpCustomRoleSuffixes {
		if !slices.Contains(found, suffix) {
			t.Errorf("the proof names clanker_<env>_%s, which no stack makes", suffix)
		}
	}
}
