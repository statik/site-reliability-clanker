package gcptest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/orgpolicy/v2"
)

// Survey is what the read-only survey of a project reads: the permissions of the person,
// the organization, the effective policies, the enabled APIs, the regions with their
// zones, machine types and quotas, and the Gemini models that answer on Vertex AI.
type Survey struct {
	// Lacking are the permissions that the person lacks on the project. The person has
	// every other one.
	Lacking []string
	// BucketLacking are the permissions that the person lacks on each bucket of
	// Project.Buckets. The person has every other permission of a bucket.
	BucketLacking []string
	// Invalid are the permission names that Google does not accept: a test of permissions
	// that names one fails with HTTP 400.
	Invalid []string
	// Organization is the ID of the organization of the project, or "" for none.
	Organization string
	// OrganizationLacking are the permissions that the person lacks on the organization.
	OrganizationLacking []string
	// Policies are the effective policies by constraint. A constraint that is not here has
	// no rule.
	Policies map[string]*orgpolicy.GoogleCloudOrgpolicyV2Policy
	// Enabled are the enabled APIs, such as compute.googleapis.com.
	Enabled []string
	// Regions are the regions by name.
	Regions map[string]Region
	// MachineTypes are the names of the machine types of each zone.
	MachineTypes map[string][]string
	// Models are the Gemini models that answer on Vertex AI.
	Models []string
}

// Region is one region of Compute Engine.
type Region struct {
	Zones  []string
	Quotas []*compute.Quota
}

// surveyRoutes adds the methods of the survey to mux.
func (p *Project) surveyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /cloudresourcemanager/v3/projects/{call}", p.projectCall)
	mux.HandleFunc("POST /cloudresourcemanager/v3/organizations/{call}",
		p.answer("cloudresourcemanager.organizations.testIamPermissions",
			p.testOrganization))
	mux.HandleFunc("POST /cloudresourcemanager/v1/projects/{call}",
		p.answer("cloudresourcemanager.projects.getAncestry", p.ancestry))
	mux.HandleFunc("GET /storage/v1/b/{bucket}/iam/testPermissions",
		p.answer("storage.buckets.testIamPermissions", p.testBucket))
	mux.HandleFunc("GET /orgpolicy/v2/projects/{project}/policies/{call}",
		p.answer("orgpolicy.projects.policies.getEffectivePolicy", p.effectivePolicy))
	mux.HandleFunc("GET /serviceusage/v1/projects/{project}/services",
		p.answer("serviceusage.services.list", p.enabledServices))
	mux.HandleFunc("GET /compute/v1/projects/{project}/regions/{region}",
		p.answer("compute.regions.get", p.region))
	mux.HandleFunc("GET /compute/v1/projects/{project}/zones/{zone}/machineTypes",
		p.answer("compute.machineTypes.list", p.machineTypes))
	mux.HandleFunc("POST /aiplatform/v1/projects/{project}/locations/global/endpoints/"+
		"openapi/chat/completions", p.answer("aiplatform.endpoints.predict", p.chat))
}

// verb splits a path segment such as "fixture-project:testIamPermissions" and checks its
// verb.
func verb(r *http.Request, want string) (string, error) {
	name, found := strings.CutSuffix(r.PathValue("call"), ":"+want)
	if !found {
		return "", Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: "no method " + r.PathValue("call")}
	}
	return name, nil
}

func (p *Project) survey() Survey {
	if p.Survey == nil {
		return Survey{}
	}
	return *p.Survey
}

func (p *Project) testProject(r *http.Request, body []byte) (any, error) {
	project, err := verb(r, "testIamPermissions")
	if err != nil {
		return nil, err
	}
	if project != p.ID {
		return nil, notFound("projects/" + project)
	}
	return p.test(body, p.survey().Lacking)
}

func (p *Project) testOrganization(r *http.Request, body []byte) (any, error) {
	organization, err := verb(r, "testIamPermissions")
	if err != nil {
		return nil, err
	}
	if organization == "" || organization != p.survey().Organization {
		return nil, notFound("organizations/" + organization)
	}
	return p.test(body, p.survey().OrganizationLacking)
}

// test answers testIamPermissions of Cloud Resource Manager, whose body names the
// permissions.
func (p *Project) test(body []byte, lacking []string) (any, error) {
	var asked struct{ Permissions []string }
	if err := json.Unmarshal(body, &asked); err != nil {
		return nil, Error{Reason: "badRequest", Message: err.Error()}
	}
	has, err := p.granted(asked.Permissions, lacking)
	if err != nil {
		return nil, err
	}
	return map[string]any{"permissions": has}, nil
}

// granted returns the asked permissions that the person does not lack, or HTTP 400 for a
// name that Google does not accept.
func (p *Project) granted(asked, lacking []string) ([]string, error) {
	has := []string{}
	for _, permission := range asked {
		if slices.Contains(p.survey().Invalid, permission) {
			return nil, Error{Reason: "badRequest", Message: fmt.Sprintf(
				"Permission %s is not valid for this resource.", permission)}
		}
		if !slices.Contains(lacking, permission) {
			has = append(has, permission)
		}
	}
	return has, nil
}

// testBucket answers buckets.testIamPermissions of Cloud Storage for a bucket of Buckets,
// whose query names the permissions, and 404 for another bucket. As Cloud Storage does, it
// refuses with HTTP 400 a permission that is not one of a bucket or of its objects, such as
// storage.buckets.create and storage.buckets.list, which are permissions of the project.
func (p *Project) testBucket(r *http.Request, _ []byte) (any, error) {
	if err := p.checkBucket(r.PathValue("bucket")); err != nil {
		return nil, err
	}
	asked := r.URL.Query()["permissions"]
	if len(asked) == 0 {
		return nil, Error{Reason: "required", Message: "Required parameter: permissions"}
	}
	for _, permission := range asked {
		if !strings.HasPrefix(permission, "storage.") ||
			slices.Contains(projectStoragePermissions, permission) {
			return nil, Error{Reason: "invalid", Message: fmt.Sprintf(
				"Permission %s is not valid for a bucket.", permission)}
		}
	}
	has, err := p.granted(asked, p.survey().BucketLacking)
	if err != nil {
		return nil, err
	}
	return map[string]any{"kind": "storage#testIamPermissionsResponse",
		"permissions": has}, nil
}

// projectStoragePermissions are the permissions of Cloud Storage that a test on a bucket
// does not accept:
// https://cloud.google.com/storage/docs/json_api/v1/buckets/testIamPermissions.
var projectStoragePermissions = []string{"storage.buckets.create", "storage.buckets.list"}

func (p *Project) ancestry(r *http.Request, _ []byte) (any, error) {
	project, err := verb(r, "getAncestry")
	if err != nil {
		return nil, err
	}
	if project != p.ID {
		return nil, notFound("projects/" + project)
	}
	ancestors := []map[string]any{{"resourceId": map[string]string{"type": "project",
		"id": p.ID}}}
	if organization := p.survey().Organization; organization != "" {
		ancestors = append(ancestors, map[string]any{"resourceId": map[string]string{
			"type": "organization", "id": organization}})
	}
	return map[string]any{"ancestor": ancestors}, nil
}

func (p *Project) effectivePolicy(r *http.Request, _ []byte) (any, error) {
	constraint, err := verb(r, "getEffectivePolicy")
	if err != nil {
		return nil, err
	}
	name := "projects/" + p.ID + "/policies/" + constraint
	if policy, found := p.survey().Policies[constraint]; found {
		answer := *policy
		answer.Name = name
		return answer, nil
	}
	return map[string]any{"name": name, "spec": map[string]any{}}, nil
}

func (p *Project) enabledServices(r *http.Request, _ []byte) (any, error) {
	if r.URL.Query().Get("filter") != "state:ENABLED" {
		return nil, Error{Reason: "badRequest", Message: "gcptest lists enabled APIs only"}
	}
	services := []map[string]string{}
	for _, api := range p.survey().Enabled {
		services = append(services, map[string]string{
			"name": "projects/0/services/" + api, "state": "ENABLED"})
	}
	return map[string]any{"services": services}, nil
}

func (p *Project) region(r *http.Request, _ []byte) (any, error) {
	name := r.PathValue("region")
	region, found := p.survey().Regions[name]
	if !found {
		return nil, notFound("regions/" + name)
	}
	zones := []string{}
	for _, zone := range region.Zones {
		zones = append(zones, "https://www.googleapis.com/compute/v1/projects/"+p.ID+
			"/zones/"+zone)
	}
	return map[string]any{"name": name, "zones": zones, "quotas": region.Quotas}, nil
}

// machineTypes lists the machine types of a zone. It does not read the filter: the
// survey reads the names itself.
func (p *Project) machineTypes(r *http.Request, _ []byte) (any, error) {
	items := []map[string]string{}
	for _, name := range p.survey().MachineTypes[r.PathValue("zone")] {
		items = append(items, map[string]string{"name": name})
	}
	return map[string]any{"items": items}, nil
}

// chat answers a chat call of the OpenAI-compatible route of Vertex AI for a model of
// Models. The model is named google/<id>. A project that has not enabled the API refuses
// the call as Google does: 403 with the detail SERVICE_DISABLED.
func (p *Project) chat(_ *http.Request, body []byte) (any, error) {
	if !slices.Contains(p.survey().Enabled, "aiplatform.googleapis.com") {
		return nil, Error{Status: http.StatusForbidden, Reason: "forbidden",
			Message: "Vertex AI API has not been used in project " + p.ID + " before or it " +
				"is disabled.", Info: "SERVICE_DISABLED"}
	}
	var asked struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
	}
	if err := json.Unmarshal(body, &asked); err != nil || asked.Model == "" {
		return nil, Error{Reason: "badRequest", Message: "the body is not a chat call " +
			"with a model"}
	}
	id, prefixed := strings.CutPrefix(asked.Model, "google/")
	if !prefixed || !slices.Contains(p.survey().Models, id) {
		return nil, Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: "Publisher Model " + asked.Model + " was not found"}
	}
	return map[string]any{"model": asked.Model, "choices": []map[string]any{{
		"message":       map[string]string{"role": "assistant", "content": "{}"},
		"finish_reason": "length"}},
		"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": asked.MaxTokens}}, nil
}

func notFound(resource string) Error {
	return Error{Status: http.StatusNotFound, Reason: "notFound",
		Message: "The resource '" + resource + "' was not found"}
}

// FixtureSurvey is a project as the survey reads it in the tests and in the browser walk:
// Cloud Run is not enabled, the person lacks run.jobs.create, the organization 1234 does
// not let the person create deny policies, the trusted image projects leave out the project,
// Shielded VM is enforced, us-central1 has C4A machines in two zones and T2A in one, and
// the two default Gemini models of the core answer on Vertex AI.
func FixtureSurvey() *Survey {
	return &Survey{
		Lacking: []string{"run.jobs.create"}, Organization: "1234",
		OrganizationLacking: []string{"iam.denypolicies.create"},
		Policies: map[string]*orgpolicy.GoogleCloudOrgpolicyV2Policy{
			"compute.trustedImageProjects": {Spec: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpec{
				Rules: []*orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRule{{
					Values: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRuleStringValues{
						AllowedValues: []string{"projects/other-images"}}}}}},
			"compute.requireShieldedVm": {Spec: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpec{
				Rules: []*orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRule{
					{Enforce: true}}}},
		},
		Enabled: []string{"artifactregistry.googleapis.com", "aiplatform.googleapis.com",
			"certificatemanager.googleapis.com", "cloudasset.googleapis.com",
			"cloudresourcemanager.googleapis.com", "compute.googleapis.com",
			"dns.googleapis.com", "iam.googleapis.com", "iamcredentials.googleapis.com",
			"logging.googleapis.com", "orgpolicy.googleapis.com",
			"policytroubleshooter.googleapis.com", "secretmanager.googleapis.com",
			"serviceusage.googleapis.com", "sqladmin.googleapis.com", "storage.googleapis.com"},
		Regions: map[string]Region{"us-central1": {
			Zones: []string{"us-central1-a", "us-central1-b", "us-central1-c"},
			Quotas: []*compute.Quota{{Metric: "CPUS", Limit: 24, Usage: 2},
				{Metric: "T2A_CPUS", Limit: 8}, {Metric: "INSTANCES", Limit: 100}}}},
		MachineTypes: map[string][]string{
			"us-central1-a": {"c4a-standard-1", "t2a-standard-1", "e2-small"},
			"us-central1-b": {"c4a-standard-1", "e2-small"},
			"us-central1-c": {"e2-small"}},
		Models: []string{"gemini-3.1-pro-preview", "gemini-3.5-flash-lite"},
	}
}
