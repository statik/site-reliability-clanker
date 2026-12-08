package gcpsurvey

import (
	"slices"
	"strings"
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

// stateBucketName is the full resource name of the state bucket in the table.
const stateBucketName = "//storage.googleapis.com/projects/_/buckets/{state_bucket}"

// A permission that the installer tests on the state bucket is one that an entry of the
// person names on the state bucket or on an object in it, and each permission of the survey
// that such an entry names is tested on the bucket.
func TestTheBucketPermissionsAreThoseOfThePersonOnTheStateBucket(t *testing.T) {
	table, err := gcppermtable.LoadTable("../../" + gcppermtable.Path)
	if err != nil {
		t.Fatal(err)
	}
	var onState []string
	for _, entry := range table.Entries {
		if slices.Contains(entry.Roles, gcppermtable.Person) &&
			strings.HasPrefix(entry.On, stateBucketName) {
			onState = append(onState, entry.Permissions...)
		}
	}
	for _, permission := range needed {
		named := slices.Contains(onState, permission.name)
		if named != (permission.on == onBucket) {
			t.Errorf("%s: tested on the bucket %t, named by an entry of the person on the "+
				"state bucket in %s %t", permission.name, permission.on == onBucket,
				gcppermtable.Path, named)
		}
	}
}

// The plan of 00-bootstrap reads its data sources before it changes anything, so the
// installation tests each permission that they need on the project first.
func TestTheInstallationTestsTheReadsOfThePlanOf00Bootstrap(t *testing.T) {
	table, err := gcppermtable.LoadTable("../../" + gcppermtable.Path)
	if err != nil {
		t.Fatal(err)
	}
	tested := map[string]bool{}
	for _, permission := range needed {
		tested[permission.name] = permission.uses&Install != 0 && permission.on == onProject
	}
	reads := 0
	for _, entry := range table.Entries {
		if entry.Layer != "00-bootstrap" || entry.On != "" ||
			!slices.Contains(entry.Phases, "data") {
			continue
		}
		for _, permission := range entry.Permissions {
			reads++
			if !tested[permission] {
				t.Errorf("%s reads with %s, which the installation does not test on the "+
					"project", entry.Resource, permission)
			}
		}
	}
	if reads == 0 {
		t.Fatalf("no entry of %s names a read of the plan of 00-bootstrap on the project",
			gcppermtable.Path)
	}
}

func names() []string {
	list := make([]string, 0, len(needed))
	for _, permission := range needed {
		list = append(list, permission.name)
	}
	return list
}
