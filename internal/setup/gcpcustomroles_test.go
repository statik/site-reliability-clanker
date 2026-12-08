package setup

import (
	"strings"
	"testing"

	"google.golang.org/api/iam/v1"
)

const rolesOfTheProject = "projects/fixture-project/roles/"

// A custom role has no labels. The proof lists the roles of the home by name. A deleted role
// stays in the project for some days, so it is removed; a live one is left.
func TestTheGCPRemovalProofTreatsADeletedCustomRoleAsRemoved(t *testing.T) {
	s := installed(t)
	s.project.Audit.CustomRoles = map[string]*iam.Role{
		rolesOfTheProject + "clanker_test_core_model": {
			Name: rolesOfTheProject + "clanker_test_core_model", Deleted: true},
		rolesOfTheProject + "clanker_test_other": {
			Name: rolesOfTheProject + "clanker_test_other"},
		rolesOfTheProject + "clanker_test2_core_model": {
			Name: rolesOfTheProject + "clanker_test2_core_model"}}
	if err := s.uninstall(GCPInstallInput{Env: "test"}); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
}

func TestTheGCPRemovalProofNamesALiveCustomRoleAsLeft(t *testing.T) {
	s := installed(t)
	s.project.Audit.CustomRoles = map[string]*iam.Role{
		rolesOfTheProject + "clanker_test_core_model": {
			Name: rolesOfTheProject + "clanker_test_core_model"},
		rolesOfTheProject + "clanker_test2_core_model": {
			Name: rolesOfTheProject + "clanker_test2_core_model"}}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(),
		"custom roles "+rolesOfTheProject+"clanker_test_core_model") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "clanker_test2") {
		t.Errorf("the proof names a role of another environment: %v", err)
	}
}
