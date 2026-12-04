package gcpsurvey

import (
	"slices"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcppermtable"
)

// Each permission that the survey tests is a permission that the person needs in the table
// of platform/stacks/gcp/permissions.yaml, so that the survey and the table do not drift.
func TestTheSurveyTestsPermissionsOfThePersonInTheTable(t *testing.T) {
	table, err := gcppermtable.LoadTable("../../" + gcppermtable.Path)
	if err != nil {
		t.Fatal(err)
	}
	var person []string
	for _, entry := range table.Entries {
		if slices.Contains(entry.Roles, gcppermtable.Person) {
			person = append(person, entry.Permissions...)
		}
	}
	for _, permission := range append(names(), denyPermission) {
		if !slices.Contains(person, permission) {
			t.Errorf("the survey tests %s, which no entry of the person in %s names",
				permission, gcppermtable.Path)
		}
	}
}

func names() []string {
	list := make([]string, 0, len(needed))
	for _, permission := range needed {
		list = append(list, permission.name)
	}
	return list
}
