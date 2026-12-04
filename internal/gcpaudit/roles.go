package gcpaudit

import (
	"context"
	"fmt"
	"maps"
	"slices"

	iam "google.golang.org/api/iam/v1"
)

// FetchRoles reads the permissions of predefined roles, such as roles/compute.viewer, from
// the IAM API.
func FetchRoles(ctx context.Context, s Services, project string, roles []string) (
	map[string][]string, error) {
	found := map[string][]string{}
	for _, role := range roles {
		answer, err := retry(ctx, s.Pause, func() (*iam.Role, error) {
			return s.IAM.Roles.Get(role).Context(ctx).Do()
		})
		if err != nil {
			return nil, explainAPI(fmt.Errorf("read the role %s: %w", role, err),
				"iam.googleapis.com", project)
		}
		found[role] = answer.IncludedPermissions
	}
	return found, nil
}

// RoleDiff is how the permissions of a role differ between two snapshots.
type RoleDiff struct {
	Role    string
	Added   []string
	Removed []string
}

// DiffRoles returns the roles whose permissions differ from before to after, sorted. A role
// that only one side has counts with all its permissions.
func DiffRoles(before, after map[string][]string) []RoleDiff {
	roles := slices.Sorted(maps.Keys(before))
	for role := range after {
		if _, found := before[role]; !found {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	var diffs []RoleDiff
	for _, role := range roles {
		diff := RoleDiff{Role: role, Added: missingFrom(after[role], before[role]),
			Removed: missingFrom(before[role], after[role])}
		if len(diff.Added) > 0 || len(diff.Removed) > 0 {
			diffs = append(diffs, diff)
		}
	}
	return diffs
}

// missingFrom returns the items of list that other lacks, sorted.
func missingFrom(list, other []string) []string {
	var missing []string
	for _, item := range list {
		if !slices.Contains(other, item) {
			missing = append(missing, item)
		}
	}
	slices.Sort(missing)
	return missing
}
