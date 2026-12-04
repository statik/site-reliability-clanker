package gcpaudit

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	iam "google.golang.org/api/iam/v1"
)

// PlanRole is one custom role of the plan: the role that the module makes, such as the role
// that holds only compute.addresses.setLabels.
type PlanRole struct {
	// Name is projects/PROJECT/roles/ID, the name that the bindings use.
	Name        string
	ID          string
	Permissions []string
}

// planRoles makes the custom roles of the plan from the custom roles that the module plans,
// sorted by name. It refuses a role of another project.
func planRoles(custom map[string][]string, project string) ([]PlanRole, error) {
	prefix := "projects/" + project + "/roles/"
	var roles []PlanRole
	for name, permissions := range custom {
		id, found := strings.CutPrefix(name, prefix)
		if !found || id == "" {
			return nil, fmt.Errorf("the custom role %s was planned for another project: "+
				"render the bindings with --project %s", name, project)
		}
		roles = append(roles, PlanRole{Name: name, ID: id,
			Permissions: slices.Sorted(slices.Values(permissions))})
	}
	slices.SortFunc(roles, func(a, b PlanRole) int { return strings.Compare(a.Name, b.Name) })
	return roles, nil
}

// ownRoles reads each custom role of the plan and returns the ones that exist with the
// Marker, by name. A role that exists without it is an error: it may be a role of a real
// installation.
func (s Services) ownRoles(ctx context.Context, plan Plan) (map[string]*iam.Role, error) {
	own := map[string]*iam.Role{}
	for _, role := range plan.Roles {
		found, err := s.IAM.Projects.Roles.Get(role.Name).Context(ctx).Do()
		switch {
		case statusOf(err) == http.StatusNotFound:
			continue
		case err != nil:
			return nil, explainAPI(fmt.Errorf("read the custom role %s: %w", role.Name, err),
				"iam.googleapis.com", plan.Project)
		case found.Description != Marker:
			return nil, fmt.Errorf("the custom role %s exists and the audit setup did not "+
				"make it; it may belong to a real installation, so the setup and the "+
				"teardown leave the project as it is", role.Name)
		}
		own[role.Name] = found
	}
	return own, nil
}

// ensureRoles makes each custom role of the plan that does not exist, undeletes one that was
// deleted, and sets the permissions of one that has others, so that each role holds exactly
// the permissions of the plan.
func (s Services) ensureRoles(ctx context.Context, plan Plan,
	existing map[string]*iam.Role) error {
	for _, role := range plan.Roles {
		found := existing[role.Name]
		if found == nil {
			if err := s.createRole(ctx, plan.Project, role); err != nil {
				return err
			}
			continue
		}
		if found.Deleted {
			if _, err := s.IAM.Projects.Roles.Undelete(role.Name,
				&iam.UndeleteRoleRequest{}).Context(ctx).Do(); err != nil {
				return fmt.Errorf("undelete the custom role %s: %w", role.Name, err)
			}
		}
		if slices.Equal(slices.Sorted(slices.Values(found.IncludedPermissions)),
			role.Permissions) {
			continue
		}
		patch := &iam.Role{IncludedPermissions: role.Permissions}
		if _, err := s.IAM.Projects.Roles.Patch(role.Name,
			patch).UpdateMask("includedPermissions").Context(ctx).Do(); err != nil {
			return fmt.Errorf("set the permissions of the custom role %s: %w", role.Name, err)
		}
	}
	return nil
}

func (s Services) createRole(ctx context.Context, project string, role PlanRole) error {
	request := &iam.CreateRoleRequest{RoleId: role.ID, Role: &iam.Role{
		Title: "Audit " + role.ID, Description: Marker, Stage: "GA",
		IncludedPermissions: role.Permissions}}
	if _, err := s.IAM.Projects.Roles.Create("projects/"+project,
		request).Context(ctx).Do(); err != nil {
		return explainAPI(fmt.Errorf("make the custom role %s: %w", role.Name, err),
			"iam.googleapis.com", project)
	}
	return nil
}

// deleteRoles deletes the custom roles of the plan that the setup made. Google Cloud keeps a
// deleted role for a while, so the role is undeleted by the next setup.
func (s Services) deleteRoles(ctx context.Context, own map[string]*iam.Role) error {
	for _, name := range slices.Sorted(maps.Keys(own)) {
		if own[name].Deleted {
			continue
		}
		if _, err := s.IAM.Projects.Roles.Delete(name).Context(ctx).Do(); err != nil {
			return fmt.Errorf("delete the custom role %s: %w", name, err)
		}
	}
	return nil
}
