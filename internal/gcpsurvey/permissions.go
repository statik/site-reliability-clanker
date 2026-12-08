package gcpsurvey

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	crmv1 "google.golang.org/api/cloudresourcemanager/v1"
	crm "google.golang.org/api/cloudresourcemanager/v3"
	"google.golang.org/api/googleapi"
	storage "google.golang.org/api/storage/v1"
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

// testedOn is the resource on which a check tests a permission of needed.
type testedOn int

const (
	// onProject: the test of the project answers for the permission. A grant on the project
	// holds for each resource of the project, as IAM policies are inherited down the
	// hierarchy (https://cloud.google.com/iam/docs/resource-hierarchy-access-control).
	onProject testedOn = iota
	// onBucket: the permission is one of a bucket or of its objects that a test of the
	// project cannot answer. The basic roles Owner and Editor do not hold it. A person with
	// one of them gets it on each bucket with uniform bucket-level access from the policy of
	// the bucket, through the convenience values, as roles/storage.legacyBucketOwner
	// (https://cloud.google.com/storage/docs/access-control/iam-roles, "Basic roles"). The
	// test of the project returns the permissions that the caller has on the project
	// (https://cloud.google.com/resource-manager/reference/rest/v3/projects/testIamPermissions),
	// and a policy of a bucket does not reach up to the project. So it answers No for such a
	// person; on 2026-12-08 it did so for an owner and did not refuse the names. Lacking tests
	// these on the state bucket (bucketTester), and the survey reports them as Unknown.
	onBucket
)

// needed are the permissions that the person needs, by area, the runs of the installer that
// need each one, and the resource on which a check tests it. The runs: the home stack, the
// call of each model of the core on Vertex AI, the import of the image of the core and the
// copy of the runner image, layer 00-bootstrap and its setting, and the removal, which
// stops the core and the runners, destroys the layers and the home, and checks that nothing
// is left. Google accepts at most 100 permissions in one test.
var needed = []struct {
	area, name string
	uses       Use
	on         testedOn
}{
	{"Compute", "compute.instances.create", Install, onProject},
	{"Compute", "compute.instanceTemplates.create", Install, onProject},
	{"Compute", "compute.instanceGroupManagers.create", Install, onProject},
	{"Compute", "compute.instanceGroupManagers.update", Removal, onProject},
	{"Compute", "compute.images.create", Install, onProject},
	{"Compute", "compute.subnetworks.use", Install, onProject},
	{"Compute", "compute.firewalls.create", Install, onProject},
	{"Compute", "compute.addresses.createInternal", Install, onProject},
	{"Compute", "compute.addresses.deleteInternal", Removal, onProject},
	{"Compute", "compute.regionHealthChecks.create", Install, onProject},
	{"Compute", "compute.regionBackendServices.create", Install, onProject},
	{"Compute", "compute.regionUrlMaps.create", Install, onProject},
	{"Compute", "compute.regionTargetHttpsProxies.create", Install, onProject},
	{"Compute", "compute.forwardingRules.create", Install, onProject},
	{"IAM service accounts", "iam.serviceAccounts.create", Install, onProject},
	{"IAM service accounts", "iam.serviceAccounts.delete", Removal, onProject},
	{"IAM service accounts", "iam.serviceAccounts.actAs", Install, onProject},
	{"IAM service accounts", "iam.serviceAccounts.setIamPolicy", Install, onProject},
	{"IAM service accounts", "iam.serviceAccounts.getAccessToken", 0, onProject},
	{"IAM service accounts", "resourcemanager.projects.setIamPolicy", Install | Removal, onProject},
	{"IAM roles", "iam.roles.create", Install, onProject},
	{"IAM roles", "iam.roles.delete", Removal, onProject},
	{"Secret Manager", "secretmanager.secrets.create", Install, onProject},
	{"Secret Manager", "secretmanager.secrets.setIamPolicy", Install, onProject},
	{"Secret Manager", "secretmanager.secrets.delete", Removal, onProject},
	{"Secret Manager", "secretmanager.versions.add", Install, onProject},
	{"Secret Manager", "secretmanager.versions.access", Install, onProject},
	{"Secret Manager", "secretmanager.versions.list", Removal, onProject},
	{"Secret Manager", "secretmanager.versions.destroy", Removal, onProject},
	{"Cloud SQL", "cloudsql.instances.create", Install, onProject},
	{"Cloud SQL", "cloudsql.instances.update", Removal, onProject},
	{"Cloud SQL", "cloudsql.instances.delete", Removal, onProject},
	{"Certificate Manager", "certificatemanager.certs.create", Install, onProject},
	{"Certificate Manager", "certificatemanager.dnsauthorizations.create", Install, onProject},
	{"DNS", "dns.managedZones.create", Install, onProject},
	{"DNS", "dns.changes.create", Install, onProject},
	{"Artifact Registry", "artifactregistry.repositories.create", Install, onProject},
	{"Artifact Registry", "artifactregistry.repositories.uploadArtifacts", Install, onProject},
	{"Storage", "storage.buckets.create", Install, onProject},
	{"Storage", "storage.buckets.list", Install, onProject},
	{"Storage", "storage.buckets.get", Install | Removal, onBucket},
	{"Storage", "storage.buckets.setIamPolicy", Install, onBucket},
	{"Storage", "storage.buckets.delete", Removal, onProject},
	{"Storage", "storage.objects.create", Install | Removal, onBucket},
	{"Storage", "storage.objects.delete", Removal, onBucket},
	{"Service Usage", "serviceusage.services.enable", Install, onProject},
	{"Cloud Run", "run.jobs.create", Install, onProject},
	{"Cloud Run", "run.jobs.setIamPolicy", Install, onProject},
	{"Cloud Run", "run.executions.list", Removal, onProject},
	{"Cloud Run", "run.executions.cancel", Removal, onProject},
	{"Vertex AI", "aiplatform.endpoints.predict", Install, onProject},
	{"Org Policy", "orgpolicy.policy.get", Install, onProject},
	{"Asset Inventory", "cloudasset.assets.searchAllResources", Removal, onProject},
	{"Logging", "logging.logEntries.list", 0, onProject},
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

// bucketTester tests permissions on a bucket of Cloud Storage with the JSON API method
// buckets.testIamPermissions, which needs no permission of its own and does not accept a
// permission of the project, such as storage.buckets.create
// (https://cloud.google.com/storage/docs/json_api/v1/buckets/testIamPermissions). It answers
// from the policy of the bucket and from the policy of the project, whose grants hold for
// each bucket of the project (https://cloud.google.com/storage/docs/access-control/iam).
func bucketTester(service *storage.Service, bucket string) tester {
	return func(ctx context.Context, permissions []string) ([]string, error) {
		answer, err := service.Buckets.TestIamPermissions(bucket, permissions).Context(ctx).Do()
		if err != nil {
			return nil, err
		}
		return answer.Permissions, nil
	}
}

// errNoBucket says that the bucket of a test does not exist.
var errNoBucket = errors.New("the bucket does not exist")

// hasOnBucket tests permissions on a bucket as has does. A bucket that does not exist, which
// Cloud Storage answers with HTTP 404, is errNoBucket. A refusal of the test, HTTP 403, is
// No for each permission.
func hasOnBucket(ctx context.Context, test tester, permissions []string) (map[string]string,
	error) {
	if len(permissions) == 0 {
		return map[string]string{}, nil
	}
	answers, err := has(ctx, test, permissions)
	switch statusOf(err) {
	case http.StatusNotFound:
		return nil, errNoBucket
	case http.StatusForbidden:
		answers = map[string]string{}
		for _, name := range permissions {
			answers[name] = No
		}
		return answers, nil
	}
	return answers, err
}

// Rights is the answer of Lacking.
type Rights struct {
	// Lacking are the permissions of the run that the person does not have, in the order of
	// the survey: each one that Google answers No for.
	Lacking []string
	// NotTested are the permissions of the run on the state bucket, which Lacking does not
	// test when the bucket does not exist.
	NotTested []string
}

// Lacking tests the permissions that the run needs for the person of the sign-in of
// services. The installer asks it before it changes anything. It tests each permission of
// the project on the project, and each permission of a bucket (onBucket) on bucket, the
// state bucket of the environment, when that bucket exists. A name that Google does not
// accept is Unknown, as in the survey, and not lacking.
func Lacking(ctx context.Context, services Services, project, bucket string, run Use) (Rights,
	error) {
	names := namesOf(run)
	answers, err := has(ctx, projectTester(services.ResourceManager, project), names[onProject])
	if err != nil {
		return Rights{}, errors.New(explain(err))
	}
	rights := Rights{Lacking: []string{}, NotTested: []string{}}
	onTheBucket, err := hasOnBucket(ctx, bucketTester(services.Storage, bucket),
		names[onBucket])
	switch {
	case errors.Is(err, errNoBucket):
		rights.NotTested = names[onBucket]
	case err != nil:
		return Rights{}, fmt.Errorf("the test on the bucket %s failed: %s", bucket, explain(err))
	}
	maps.Copy(answers, onTheBucket)
	for _, permission := range needed {
		if answers[permission.name] == No {
			rights.Lacking = append(rights.Lacking, permission.name)
		}
	}
	return rights, nil
}

// namesOf returns the permissions that the run needs, by the resource that tests them.
func namesOf(run Use) map[testedOn][]string {
	names := map[testedOn][]string{}
	for _, permission := range needed {
		if permission.uses&run != 0 {
			names[permission.on] = append(names[permission.on], permission.name)
		}
	}
	return names
}

// Why an answer of the survey is Unknown.
const (
	refusedWhy = "Google did not accept the name for the project"
	bucketWhy  = "a test of the project cannot answer it: an owner or an editor of the " +
		"project gets it from the policy of each bucket. The installer tests it on the state " +
		"bucket"
)

// checkPermissions fills the permissions of the report. It tests each permission of the
// project on the project. It reports each permission of a bucket as Unknown: the survey
// names no environment, so it has no state bucket to test them on.
func checkPermissions(ctx context.Context, test tester) Permissions {
	names := []string{}
	for _, permission := range needed {
		if permission.on == onProject {
			names = append(names, permission.name)
		}
	}
	answers, err := has(ctx, test, names)
	if err != nil {
		return Permissions{List: []Permission{}, Error: explain(err)}
	}
	list := []Permission{}
	for _, permission := range needed {
		entry := Permission{Name: permission.name, Area: permission.area,
			Has: answers[permission.name]}
		switch {
		case permission.on == onBucket:
			entry.Has, entry.Why = Unknown, bucketWhy
		case entry.Has == Unknown:
			entry.Why = refusedWhy
		}
		list = append(list, entry)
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
	return statusOf(err) == http.StatusBadRequest
}

// statusOf is the HTTP status of a refusal of Google, or 0.
func statusOf(err error) int {
	var answer *googleapi.Error
	if errors.As(err, &answer) {
		return answer.Code
	}
	return 0
}

func joinErrors(first, second string) string {
	if first == "" {
		return second
	}
	return first + "; " + second
}
