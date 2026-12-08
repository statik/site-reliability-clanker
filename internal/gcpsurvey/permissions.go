package gcpsurvey

import (
	"context"
	"errors"
	"net/http"
	"slices"

	crmv1 "google.golang.org/api/cloudresourcemanager/v1"
	crm "google.golang.org/api/cloudresourcemanager/v3"
	"google.golang.org/api/googleapi"
)

// denyPermission lets a person create an IAM deny policy.
const denyPermission = "iam.denypolicies.create"

// Use is a run of the installer that needs a permission: Install, Removal, or both.
type Use int

// The runs of the installer. A permission with neither is one that only the survey reports.
const (
	Install Use = 1 << iota
	Removal
)

// needed are the permissions that the person needs on the project, by area, and the runs of
// the installer that need each one: the home stack, the import of the image of the core and
// the copy of the runner image, layer 00-bootstrap and its setting, and the removal, which
// stops the core and the runners, destroys the layers and the home, and checks that nothing
// is left. Google accepts at most 100 permissions in one test.
var needed = []struct {
	area, name string
	uses       Use
}{
	{"Compute", "compute.instances.create", Install},
	{"Compute", "compute.instanceTemplates.create", Install},
	{"Compute", "compute.instanceGroupManagers.create", Install},
	{"Compute", "compute.instanceGroupManagers.update", Removal},
	{"Compute", "compute.images.create", Install},
	{"Compute", "compute.subnetworks.use", Install},
	{"Compute", "compute.firewalls.create", Install},
	{"Compute", "compute.addresses.createInternal", Install},
	{"Compute", "compute.addresses.deleteInternal", Removal},
	{"Compute", "compute.regionHealthChecks.create", Install},
	{"Compute", "compute.regionBackendServices.create", Install},
	{"Compute", "compute.regionUrlMaps.create", Install},
	{"Compute", "compute.regionTargetHttpsProxies.create", Install},
	{"Compute", "compute.forwardingRules.create", Install},
	{"IAM service accounts", "iam.serviceAccounts.create", Install},
	{"IAM service accounts", "iam.serviceAccounts.delete", Removal},
	{"IAM service accounts", "iam.serviceAccounts.actAs", Install},
	{"IAM service accounts", "iam.serviceAccounts.setIamPolicy", Install},
	{"IAM service accounts", "iam.serviceAccounts.getAccessToken", 0},
	{"IAM service accounts", "resourcemanager.projects.setIamPolicy", Install | Removal},
	{"IAM roles", "iam.roles.create", Install},
	{"IAM roles", "iam.roles.delete", Removal},
	{"Secret Manager", "secretmanager.secrets.create", Install},
	{"Secret Manager", "secretmanager.secrets.setIamPolicy", Install},
	{"Secret Manager", "secretmanager.secrets.delete", Removal},
	{"Secret Manager", "secretmanager.versions.add", Install},
	{"Secret Manager", "secretmanager.versions.access", Install},
	{"Secret Manager", "secretmanager.versions.list", Removal},
	{"Secret Manager", "secretmanager.versions.destroy", Removal},
	{"Cloud SQL", "cloudsql.instances.create", Install},
	{"Cloud SQL", "cloudsql.instances.update", Removal},
	{"Cloud SQL", "cloudsql.instances.delete", Removal},
	{"Certificate Manager", "certificatemanager.certs.create", Install},
	{"Certificate Manager", "certificatemanager.dnsauthorizations.create", Install},
	{"DNS", "dns.managedZones.create", Install},
	{"DNS", "dns.changes.create", Install},
	{"Artifact Registry", "artifactregistry.repositories.create", Install},
	{"Artifact Registry", "artifactregistry.repositories.uploadArtifacts", Install},
	{"Storage", "storage.buckets.create", Install},
	{"Storage", "storage.buckets.get", Install | Removal},
	{"Storage", "storage.buckets.setIamPolicy", Install},
	{"Storage", "storage.buckets.delete", Removal},
	{"Storage", "storage.objects.create", Install | Removal},
	{"Storage", "storage.objects.delete", Removal},
	{"Service Usage", "serviceusage.services.enable", Install},
	{"Cloud Run", "run.jobs.create", Install},
	{"Cloud Run", "run.jobs.setIamPolicy", Install},
	{"Cloud Run", "run.executions.list", Removal},
	{"Cloud Run", "run.executions.cancel", Removal},
	{"Vertex AI", "aiplatform.endpoints.predict", 0},
	{"Org Policy", "orgpolicy.policy.get", Install},
	{"Asset Inventory", "cloudasset.assets.searchAllResources", Removal},
	{"Logging", "logging.logEntries.list", 0},
}

// tester asks whether the person has permissions on one resource and returns the ones the
// person has.
type tester func(ctx context.Context, permissions []string) ([]string, error)

// projectTester tests permissions on the project.
func projectTester(service *crm.Service, project string) tester {
	return func(ctx context.Context, permissions []string) ([]string, error) {
		answer, err := service.Projects.TestIamPermissions("projects/"+project,
			&crm.TestIamPermissionsRequest{Permissions: permissions}).Context(ctx).Do()
		if err != nil {
			return nil, err
		}
		return answer.Permissions, nil
	}
}

// organizationTester tests permissions on an organization, named organizations/ID.
func organizationTester(service *crm.Service, organization string) tester {
	return func(ctx context.Context, permissions []string) ([]string, error) {
		answer, err := service.Organizations.TestIamPermissions(organization,
			&crm.TestIamPermissionsRequest{Permissions: permissions}).Context(ctx).Do()
		if err != nil {
			return nil, err
		}
		return answer.Permissions, nil
	}
}

// has tests permissions and returns Yes, No or Unknown for each. When Google refuses the
// names together, it tests each one alone: a name that Google does not accept for the
// resource is Unknown, not No. When Google refuses every name of several, the request is
// at fault, not the names, and has returns the refusal.
func has(ctx context.Context, test tester, permissions []string) (map[string]string, error) {
	answers := map[string]string{}
	granted, err := test(ctx, permissions)
	if err == nil {
		for _, name := range permissions {
			answers[name] = yesNo(slices.Contains(granted, name))
		}
		return answers, nil
	}
	if !badRequest(err) {
		return nil, err
	}
	answers, refused, eachErr := hasEach(ctx, test, permissions)
	switch {
	case eachErr != nil:
		return nil, eachErr
	case len(permissions) > 1 && refused == len(permissions):
		return nil, err
	}
	return answers, nil
}

// hasEach tests each permission alone and returns the answers and the number of names that
// Google refused.
func hasEach(ctx context.Context, test tester, permissions []string) (map[string]string, int,
	error) {
	answers, refused := map[string]string{}, 0
	for _, name := range permissions {
		granted, err := test(ctx, []string{name})
		switch {
		case badRequest(err):
			answers[name], refused = Unknown, refused+1
		case err != nil:
			return nil, 0, err
		default:
			answers[name] = yesNo(slices.Contains(granted, name))
		}
	}
	return answers, refused, nil
}

// Lacking returns the permissions on the project that the run needs and that the person of
// the sign-in of services does not have: each one that Google answers No for, in the order
// of the survey. A name that Google does not accept on a project is Unknown, as in the
// survey, and not lacking. The installer asks it before it changes anything.
func Lacking(ctx context.Context, services Services, project string, run Use) ([]string,
	error) {
	names := []string{}
	for _, permission := range needed {
		if permission.uses&run != 0 {
			names = append(names, permission.name)
		}
	}
	answers, err := has(ctx, projectTester(services.ResourceManager, project), names)
	if err != nil {
		return nil, errors.New(explain(err))
	}
	lacking := []string{}
	for _, name := range names {
		if answers[name] == No {
			lacking = append(lacking, name)
		}
	}
	return lacking, nil
}

// checkPermissions fills the permissions of the report.
func checkPermissions(ctx context.Context, test tester) Permissions {
	names := []string{}
	for _, permission := range needed {
		names = append(names, permission.name)
	}
	answers, err := has(ctx, test, names)
	if err != nil {
		return Permissions{List: []Permission{}, Error: explain(err)}
	}
	list := []Permission{}
	for _, permission := range needed {
		list = append(list, Permission{Name: permission.name, Area: permission.area,
			Has: answers[permission.name]})
	}
	return Permissions{List: list}
}

// organizationOf returns the organization of the project, organizations/ID, or "" when
// the project has none.
func organizationOf(ctx context.Context, service *crmv1.Service, project string) (string,
	error) {
	ancestry, err := service.Projects.GetAncestry(project,
		&crmv1.GetAncestryRequest{}).Context(ctx).Do()
	if err != nil {
		return "", err
	}
	for _, ancestor := range ancestry.Ancestor {
		if ancestor.ResourceId != nil && ancestor.ResourceId.Type == "organization" {
			return "organizations/" + ancestor.ResourceId.Id, nil
		}
	}
	return "", nil
}

// checkDenyGuard says whether the person can create the deny policy of the guard, on the
// organization of the project and on the project. An answer that the survey cannot read is
// Unknown.
func checkDenyGuard(ctx context.Context, crmService *crm.Service, v1 *crmv1.Service,
	project string) DenyGuard {
	guard := DenyGuard{OnProject: Unknown}
	answers, err := has(ctx, projectTester(crmService, project), []string{denyPermission})
	if err != nil {
		guard.Error = explain(err)
	} else {
		guard.OnProject = answers[denyPermission]
	}
	organization, err := organizationOf(ctx, v1, project)
	if err != nil {
		guard.OnOrganization = Unknown
		guard.Error = joinErrors(guard.Error, "the organization of the project cannot be "+
			"read: "+explain(err))
		return guard
	}
	if organization == "" {
		return guard
	}
	guard.Organization, guard.OnOrganization = organization, Unknown
	answers, err = has(ctx, organizationTester(crmService, organization),
		[]string{denyPermission})
	if err != nil {
		guard.Error = joinErrors(guard.Error, explain(err))
		return guard
	}
	guard.OnOrganization = answers[denyPermission]
	return guard
}

// CheckDenyGuard says whether the person of the sign-in of services can create the deny
// policy of the guard, as the survey says it. The installer asks it before it lets a person
// choose to run without the guard.
func CheckDenyGuard(ctx context.Context, services Services, project string) DenyGuard {
	return checkDenyGuard(ctx, services.ResourceManager, services.Ancestry, project)
}

// Allowed says whether the person can create the deny policy on the project or on its
// organization.
func (g DenyGuard) Allowed() bool {
	return g.OnProject == Yes || g.OnOrganization == Yes
}

func yesNo(value bool) string {
	if value {
		return Yes
	}
	return No
}

// badRequest reports whether Google refused a request as not valid, as it does for a
// permission name that does not exist for the resource.
func badRequest(err error) bool {
	var answer *googleapi.Error
	return errors.As(err, &answer) && answer.Code == http.StatusBadRequest
}

func joinErrors(first, second string) string {
	if first == "" {
		return second
	}
	return first + "; " + second
}
