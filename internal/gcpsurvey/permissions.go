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

// needed are the permissions that the home stack needs on the project, by area.
var needed = []struct{ area, name string }{
	{"Compute", "compute.instances.create"},
	{"Compute", "compute.instanceTemplates.create"},
	{"Compute", "compute.instanceGroupManagers.create"},
	{"Compute", "compute.images.create"},
	{"Compute", "compute.subnetworks.use"},
	{"Compute", "compute.firewalls.create"},
	{"Compute", "compute.addresses.createInternal"},
	{"Compute", "compute.regionHealthChecks.create"},
	{"Compute", "compute.regionBackendServices.create"},
	{"Compute", "compute.regionUrlMaps.create"},
	{"Compute", "compute.regionTargetHttpsProxies.create"},
	{"Compute", "compute.forwardingRules.create"},
	{"IAM service accounts", "iam.serviceAccounts.create"},
	{"IAM service accounts", "iam.serviceAccounts.actAs"},
	{"IAM service accounts", "iam.serviceAccounts.getAccessToken"},
	{"IAM service accounts", "resourcemanager.projects.setIamPolicy"},
	{"Secret Manager", "secretmanager.secrets.create"},
	{"Secret Manager", "secretmanager.versions.add"},
	{"Cloud SQL", "cloudsql.instances.create"},
	{"Certificate Manager", "certificatemanager.certs.create"},
	{"Certificate Manager", "certificatemanager.dnsauthorizations.create"},
	{"DNS", "dns.managedZones.create"},
	{"DNS", "dns.changes.create"},
	{"Artifact Registry", "artifactregistry.repositories.create"},
	{"Artifact Registry", "artifactregistry.repositories.uploadArtifacts"},
	{"Storage", "storage.buckets.create"},
	{"Cloud Run", "run.jobs.create"},
	{"Cloud Run", "run.jobs.setIamPolicy"},
	{"Vertex AI", "aiplatform.endpoints.predict"},
	{"Org Policy", "orgpolicy.policy.get"},
	{"Asset Inventory", "cloudasset.assets.searchAllResources"},
	{"Logging", "logging.logEntries.list"},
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
