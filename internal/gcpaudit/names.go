package gcpaudit

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	crmv1 "google.golang.org/api/cloudresourcemanager/v1"
	iam "google.golang.org/api/iam/v1"
)

// NameReport is what IAM says about the permission names of the table.
type NameReport struct {
	Checked int
	// Unknown are the names that can be tested on neither the project nor its organization.
	Unknown []string
	// OrganizationOnly are the names that can be tested on the organization of the project
	// but not on the project: they cannot be granted on the project.
	OrganizationOnly []string
	// APIDisabled are the names whose API is not enabled in the project.
	APIDisabled []string
	// NotForCustomRoles are the names that a custom role cannot hold, or holds only in test.
	NotForCustomRoles []string
	Deprecated        []string
	// Aliases maps a name to its primary name.
	Aliases map[string]string
	// Organization is the organization of the project, organizations/ID, or "".
	Organization string
	// Note says why the organization was not read, when it was not.
	Note string
}

// pageSize is the largest page of queryTestablePermissions.
const pageSize = 1000

// testable lists the permissions that can be tested on a resource, by name.
func (s Services) testable(ctx context.Context, resource string) (map[string]*iam.Permission,
	error) {
	found := map[string]*iam.Permission{}
	token := ""
	for {
		request := &iam.QueryTestablePermissionsRequest{FullResourceName: resource,
			PageSize: pageSize, PageToken: token}
		page, err := retry(ctx, s.Pause, func() (*iam.QueryTestablePermissionsResponse, error) {
			return s.IAM.Permissions.QueryTestablePermissions(request).Context(ctx).Do()
		})
		if err != nil {
			return nil, fmt.Errorf("list the testable permissions of %s: %w", resource, err)
		}
		for _, permission := range page.Permissions {
			found[permission.Name] = permission
		}
		if page.NextPageToken == "" {
			return found, nil
		}
		token = page.NextPageToken
	}
}

// CheckNames checks permission names against the permissions that can be tested on the
// project, and on its organization for the names that the project does not know.
func CheckNames(ctx context.Context, s Services, project string, names []string) (NameReport,
	error) {
	report := NameReport{Checked: len(names), Aliases: map[string]string{}}
	onProject, err := s.testable(ctx, ProjectName(project))
	if err != nil {
		return NameReport{}, explainAPI(err, "iam.googleapis.com", project)
	}
	var missing []string
	for _, name := range names {
		permission, found := onProject[name]
		if !found {
			missing = append(missing, name)
			continue
		}
		report.classify(permission)
	}
	if len(missing) == 0 {
		return report, nil
	}
	onOrganization := s.organizationTestable(ctx, project, &report)
	for _, name := range missing {
		if _, found := onOrganization[name]; found {
			report.OrganizationOnly = append(report.OrganizationOnly, name)
		} else {
			report.Unknown = append(report.Unknown, name)
		}
	}
	return report, nil
}

// classify notes what is special about a permission that the project knows.
func (r *NameReport) classify(permission *iam.Permission) {
	if permission.ApiDisabled {
		r.APIDisabled = append(r.APIDisabled, permission.Name)
	}
	if permission.CustomRolesSupportLevel == "NOT_SUPPORTED" ||
		permission.CustomRolesSupportLevel == "TESTING" {
		r.NotForCustomRoles = append(r.NotForCustomRoles, permission.Name+" ("+
			permission.CustomRolesSupportLevel+")")
	}
	if permission.Stage == "DEPRECATED" {
		r.Deprecated = append(r.Deprecated, permission.Name)
	}
	if permission.PrimaryPermission != "" && permission.PrimaryPermission != permission.Name {
		r.Aliases[permission.Name] = permission.PrimaryPermission
	}
}

// organizationTestable lists the permissions that can be tested on the organization of the
// project. When the project has no organization, or its permissions cannot be read, it
// returns none and says so in the report: the missing names are then unknown.
func (s Services) organizationTestable(ctx context.Context, project string,
	report *NameReport) map[string]*iam.Permission {
	ancestry, err := s.Ancestry.Projects.GetAncestry(project,
		&crmv1.GetAncestryRequest{}).Context(ctx).Do()
	if err != nil {
		report.Note = "the organization of the project cannot be read, so a name that the " +
			"project does not know counts as unknown: " + err.Error()
		return nil
	}
	for _, ancestor := range ancestry.Ancestor {
		if ancestor.ResourceId != nil && ancestor.ResourceId.Type == "organization" {
			report.Organization = "organizations/" + ancestor.ResourceId.Id
		}
	}
	if report.Organization == "" {
		report.Note = "the project has no organization"
		return nil
	}
	found, err := s.testable(ctx, "//cloudresourcemanager.googleapis.com/"+report.Organization)
	if err != nil {
		report.Note = "the permissions of " + report.Organization + " cannot be read: " +
			err.Error()
		return nil
	}
	return found
}

// Problems counts the names that are wrong: unknown, or not grantable on the project.
func (r NameReport) Problems() int {
	return len(r.Unknown) + len(r.OrganizationOnly)
}

// WriteNames writes the report of the names.
func WriteNames(w io.Writer, project string, r NameReport) {
	fmt.Fprintf(w, "Checked %d permission names against the testable permissions of the "+
		"project %s.\n", r.Checked, project)
	if r.Note != "" {
		fmt.Fprintf(w, "Note: %s.\n", r.Note)
	}
	writeList(w, "Unknown to IAM", r.Unknown)
	writeList(w, "Testable only on "+orNone(r.Organization)+", not on the project",
		r.OrganizationOnly)
	writeList(w, "Their API is not enabled in the project (not an error)", r.APIDisabled)
	writeList(w, "A custom role cannot hold them, or holds them only in test",
		r.NotForCustomRoles)
	writeList(w, "Deprecated", r.Deprecated)
	var aliases []string
	for name, primary := range r.Aliases {
		aliases = append(aliases, name+" is an alias of "+primary)
	}
	slices.Sort(aliases)
	writeList(w, "Aliases", aliases)
}

func orNone(organization string) string {
	if organization == "" {
		return "the organization"
	}
	return organization
}

func writeList(w io.Writer, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s (%d):\n  %s\n", title, len(items), strings.Join(items, "\n  "))
}
