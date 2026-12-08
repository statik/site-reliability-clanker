package gcpsurvey

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	"google.golang.org/api/orgpolicy/v2"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// readMethods are the methods that the survey may call. None of them changes anything.
var readMethods = []string{"serviceusage.services.list",
	"cloudresourcemanager.projects.testIamPermissions",
	"cloudresourcemanager.organizations.testIamPermissions",
	"cloudresourcemanager.projects.getAncestry",
	"orgpolicy.projects.policies.getEffectivePolicy", "compute.regions.get",
	"compute.machineTypes.list", "aiplatform.endpoints.predict"}

// standIn serves a project with the survey of change, or with the fixture when change is
// nil, and returns the clients of the survey for it.
func standIn(t *testing.T, change func(*gcptest.Survey)) (*gcptest.Project, Services) {
	t.Helper()
	survey := gcptest.FixtureSurvey()
	if change != nil {
		change(survey)
	}
	project := gcptest.Start(t, &gcptest.Project{ID: "alpha-project", Token: "test-token",
		Survey: survey})
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"})
	services, err := NewServices(context.Background(), source,
		oauth2.NewClient(context.Background(), source), "alpha-project", project.URL())
	if err != nil {
		t.Fatal(err)
	}
	return project, services
}

func survey(t *testing.T, services Services, model string) Report {
	t.Helper()
	report, err := Survey(context.Background(), services, Request{Project: "alpha-project",
		Region: "us-central1", Model: model})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// onlyRead fails the test when the survey called a method that is not a read.
func onlyRead(t *testing.T, project *gcptest.Project) {
	t.Helper()
	for _, call := range project.Calls("") {
		if !slices.Contains(readMethods, call.Method) {
			t.Errorf("the survey called %s", call.Method)
		}
	}
}

func TestASurveyReadsTheAPIsAndThePermissions(t *testing.T) {
	project, services := standIn(t, nil)
	report := survey(t, services, "")
	if !slices.Equal(report.APIs.Missing, []string{"run.googleapis.com"}) {
		t.Errorf("missing APIs %v, %s", report.APIs.Missing, report.APIs.Error)
	}
	answers := map[string][]string{}
	for _, permission := range report.Permissions.List {
		answers[permission.Has] = append(answers[permission.Has], permission.Name)
		if permission.Has == Unknown && permission.Why != bucketWhy {
			t.Errorf("%s is unknown because %q", permission.Name, permission.Why)
		}
	}
	if !slices.Equal(answers[No], []string{"run.jobs.create"}) ||
		!slices.Equal(answers[Unknown], bucketPermissions) ||
		len(report.Permissions.List) != len(needed) {
		t.Errorf("answers %v of %d", answers, len(report.Permissions.List))
	}
	for _, name := range askedOfTheProject(t, project) {
		if slices.Contains(bucketPermissions, name) {
			t.Errorf("the survey tested %s on the project", name)
		}
	}
	onlyRead(t, project)
}

// bucketPermissions are the permissions of needed that a test of the project cannot answer,
// in their order: Google answers No for them to an owner of the project, who gets them from
// the policy of each bucket.
var bucketPermissions = []string{"storage.buckets.get", "storage.buckets.setIamPolicy",
	"storage.objects.create", "storage.objects.delete"}

// askedOfTheProject returns each permission that a test of the project asked.
func askedOfTheProject(t *testing.T, project *gcptest.Project) []string {
	t.Helper()
	asked := []string{}
	for _, call := range project.Calls("cloudresourcemanager.projects.testIamPermissions") {
		var body struct{ Permissions []string }
		if err := json.Unmarshal(call.Body, &body); err != nil {
			t.Fatal(err)
		}
		asked = append(asked, body.Permissions...)
	}
	return asked
}

// askedOfTheBucket returns the permissions that each test of the bucket asked, and fails the
// test when a test asked another bucket.
func askedOfTheBucket(t *testing.T, project *gcptest.Project, bucket string) [][]string {
	t.Helper()
	asked := [][]string{}
	for _, call := range project.Calls("storage.buckets.testIamPermissions") {
		address, err := url.Parse(call.Path)
		if err != nil {
			t.Fatal(err)
		}
		if address.Path != "/storage/v1/b/"+bucket+"/iam/testPermissions" {
			t.Errorf("a test of %s", address.Path)
		}
		asked = append(asked, address.Query()["permissions"])
	}
	return asked
}

func TestASurveyReadsTheGuardAndThePoliciesAndChangesNothing(t *testing.T) {
	project, services := standIn(t, nil)
	report := survey(t, services, "")
	want := DenyGuard{Organization: "organizations/1234", OnOrganization: No, OnProject: Yes}
	if report.DenyGuard != want {
		t.Errorf("deny guard %+v", report.DenyGuard)
	}
	blocks := []string{}
	for _, policy := range report.Policies.List[:3] {
		blocks = append(blocks, policy.Blocks)
	}
	if len(report.Policies.List) != len(constraints) ||
		!slices.Equal(blocks, []string{Yes, Yes, No}) {
		t.Errorf("policies %+v", report.Policies)
	}
	if report.Model.Answers != "" || len(project.Calls("aiplatform.endpoints.predict")) != 0 {
		t.Errorf("the model was called without --check-model: %+v", report.Model)
	}
	onlyRead(t, project)
}

func TestTheArmZonesAndTheQuotasOfTheRegion(t *testing.T) {
	_, services := standIn(t, nil)
	capacity := survey(t, services, "").Capacity
	want := []Zone{{Name: "us-central1-a", C4A: true, T2A: true},
		{Name: "us-central1-b", C4A: true}, {Name: "us-central1-c"}}
	if !slices.Equal(capacity.Zones, want) || capacity.Error != "" {
		t.Errorf("zones %+v, %s", capacity.Zones, capacity.Error)
	}
	quotas := []Quota{{Metric: "CPUS", Limit: 24, Usage: 2}, {Metric: "T2A_CPUS", Limit: 8}}
	if !slices.Equal(capacity.Quotas, quotas) {
		t.Errorf("quotas %+v", capacity.Quotas)
	}
}

func TestAPermissionNameThatGoogleRefusesIsUnknown(t *testing.T) {
	refused := "certificatemanager.dnsauthorizations.create"
	project, services := standIn(t, func(s *gcptest.Survey) { s.Invalid = []string{refused} })
	report := survey(t, services, "")
	for _, permission := range report.Permissions.List {
		want, why := Yes, ""
		switch {
		case permission.Name == refused:
			want, why = Unknown, refusedWhy
		case permission.Name == "run.jobs.create":
			want = No
		case slices.Contains(bucketPermissions, permission.Name):
			want, why = Unknown, bucketWhy
		}
		if permission.Has != want || permission.Why != why {
			t.Errorf("%s: %s (%s), want %s (%s)", permission.Name, permission.Has,
				permission.Why, want, why)
		}
	}
	tests := project.Calls("cloudresourcemanager.projects.testIamPermissions")
	if len(tests) != 1+len(needed)-len(bucketPermissions)+1 {
		t.Errorf("%d tests of permissions, want the batch, each one of the project alone, and "+
			"the guard", len(tests))
	}
}

func TestASectionWhoseAPIIsNotEnabledIsNotCalled(t *testing.T) {
	project, services := standIn(t, func(s *gcptest.Survey) {
		s.Enabled = slices.DeleteFunc(s.Enabled, func(api string) bool {
			return api == "orgpolicy.googleapis.com" || api == "compute.googleapis.com" ||
				api == "aiplatform.googleapis.com"
		})
	})
	report := survey(t, services, DefaultModel)
	for name, text := range map[string]string{"policies": report.Policies.Error,
		"capacity": report.Capacity.Error, "model": report.Model.Detail} {
		if !strings.Contains(text, "is not enabled in the project") {
			t.Errorf("%s: %q", name, text)
		}
	}
	for _, method := range []string{"orgpolicy.projects.policies.getEffectivePolicy",
		"compute.regions.get", "aiplatform.endpoints.predict"} {
		if calls := project.Calls(method); len(calls) != 0 {
			t.Errorf("%s was called %d times", method, len(calls))
		}
	}
}

func TestAProjectWithoutAnOrganization(t *testing.T) {
	_, services := standIn(t, func(s *gcptest.Survey) { s.Organization = "" })
	guard := survey(t, services, "").DenyGuard
	if guard != (DenyGuard{OnProject: Yes}) {
		t.Errorf("deny guard %+v", guard)
	}
}

func TestAListOfAPIsThatFailsLeavesTheOtherSections(t *testing.T) {
	project, services := standIn(t, nil)
	project.Fail("serviceusage.services.list", gcptest.Error{Status: 403,
		Reason: "forbidden", Message: "Permission denied"})
	report := survey(t, services, "")
	if !strings.Contains(report.APIs.Error, "HTTP 403") || report.Permissions.Error != "" ||
		report.Policies.Error != "" || report.Capacity.Error != "" {
		t.Errorf("report %+v", report)
	}
}

func TestTheModelGetsOneShortChatCall(t *testing.T) {
	project, services := standIn(t, nil)
	model := survey(t, services, DefaultModel).Model
	if model.Answers != Yes {
		t.Fatalf("model %+v", model)
	}
	calls := project.Calls("aiplatform.endpoints.predict")
	if len(calls) != 1 {
		t.Fatalf("%d calls of the model", len(calls))
	}
	var body struct {
		Model          string            `json:"model"`
		MaxTokens      int               `json:"max_tokens"`
		ResponseFormat map[string]string `json:"response_format"`
	}
	if err := json.Unmarshal(calls[0].Body, &body); err != nil || body.MaxTokens != 8 ||
		body.Model != "google/gemini-3.1-pro-preview" ||
		body.ResponseFormat["type"] != "json_object" {
		t.Fatalf("body %s, %v", calls[0].Body, err)
	}
	other := survey(t, services, "gemini-9-unknown").Model
	if other.Answers != No || !strings.Contains(other.Detail, "HTTP 404") ||
		!strings.Contains(other.Detail, "this model is not available in this project; "+
			"set another") {
		t.Fatalf("a model that is not there gave %+v", other)
	}
}

func TestWithoutResourceManagerTheGuardIsUnknown(t *testing.T) {
	project, services := standIn(t, func(s *gcptest.Survey) {
		s.Enabled = slices.DeleteFunc(s.Enabled, func(api string) bool {
			return api == resourceManagerAPI
		})
	})
	report := survey(t, services, "")
	guard := report.DenyGuard
	if guard.OnProject != Unknown || guard.OnOrganization != Unknown ||
		!strings.Contains(guard.Error, "is not enabled") ||
		!strings.Contains(report.Permissions.Error, "is not enabled") {
		t.Fatalf("report %+v", report)
	}
	if text := reportText(t, report); strings.Contains(text, "no organization") ||
		!strings.Contains(text, "on the organization: unknown") {
		t.Fatalf("the report says:\n%s", text)
	}
	if calls := project.Calls("cloudresourcemanager.projects.getAncestry"); len(calls) != 0 {
		t.Fatalf("%d calls of getAncestry", len(calls))
	}
}

func reportText(t *testing.T, report Report) string {
	t.Helper()
	var out strings.Builder
	if err := Write(&out, report); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestARequestThatGoogleRefusesIsNotAListOfUnknownNames(t *testing.T) {
	project, services := standIn(t, nil)
	project.Fail("cloudresourcemanager.projects.testIamPermissions", gcptest.Error{
		Status: 400, Reason: "badRequest", Message: "Request contains an invalid argument."})
	report := survey(t, services, "")
	if !strings.Contains(report.Permissions.Error, "invalid argument") ||
		len(report.Permissions.List) != 0 || report.DenyGuard.OnProject != Unknown {
		t.Fatalf("report %+v %+v", report.Permissions, report.DenyGuard)
	}
}

func TestTheHomePoliciesAreTheConstraintsThatTheHomeDependsOn(t *testing.T) {
	project, services := standIn(t, func(s *gcptest.Survey) {
		s.Policies["run.managed.requireInvokerIam"] = &orgpolicy.GoogleCloudOrgpolicyV2Policy{
			Spec: &orgpolicy.GoogleCloudOrgpolicyV2PolicySpec{
				Rules: []*orgpolicy.GoogleCloudOrgpolicyV2PolicySpecPolicyRule{{Enforce: true}}}}
	})
	policies := HomePolicies(context.Background(), services.OrgPolicy, "alpha-project",
		"us-central1")
	names := []string{}
	for _, policy := range policies {
		names = append(names, policy.Constraint)
	}
	for _, want := range []string{"run.managed.requireInvokerIam", "compute.requireOsLogin",
		"compute.trustedImageProjects", "run.allowedVPCEgress",
		"run.allowedBinaryAuthorizationPolicies"} {
		if !slices.Contains(names, want) {
			t.Errorf("the home policies %v lack %s", names, want)
		}
	}
	for _, policy := range policies {
		if policy.Constraint == "run.managed.requireInvokerIam" &&
			(policy.Effect != "enforced" || policy.Blocks != No) {
			t.Errorf("requireInvokerIam = %+v", policy)
		}
	}
	onlyRead(t, project)
}

// stateBucket is the state bucket of the environment test of alpha-project.
const stateBucket = "alpha-project-test-state"

// lacking asks Lacking for the run on the state bucket.
func lacking(t *testing.T, services Services, run Use) (Rights, error) {
	t.Helper()
	return Lacking(context.Background(), services, "alpha-project", stateBucket, run)
}

// The installer asks only the permissions of its run. A permission that only the survey
// reports is never lacking, and neither is a name that Google does not accept.
func TestLackingNamesThePermissionsOfTheRunThatThePersonLacks(t *testing.T) {
	_, services := standIn(t, func(s *gcptest.Survey) {
		s.Lacking = []string{"run.jobs.create", "run.executions.cancel",
			"logging.logEntries.list", "iam.roles.create", "iam.roles.delete"}
		s.Invalid = []string{"secretmanager.versions.destroy"}
	})
	for run, want := range map[Use][]string{
		Install: {"iam.roles.create", "run.jobs.create"},
		Removal: {"iam.roles.delete", "run.executions.cancel"},
	} {
		rights, err := lacking(t, services, run)
		if err != nil || !slices.Equal(rights.Lacking, want) {
			t.Errorf("run %d: lacking %v, error %v; want %v", run, rights.Lacking, err, want)
		}
	}
}

// A first installation has no state bucket yet. The project test does not ask for the
// permissions of a bucket, which Google answers No for to an owner of the project, and the
// test of the bucket that does not exist leaves them not tested.
func TestLackingDoesNotTestTheBucketPermissionsBeforeTheStateBucketExists(t *testing.T) {
	project, services := standIn(t, func(s *gcptest.Survey) {
		s.Lacking = slices.Clone(bucketPermissions)
	})
	rights, err := lacking(t, services, Install)
	want := Rights{Lacking: []string{}, NotTested: []string{"storage.buckets.get",
		"storage.buckets.setIamPolicy", "storage.objects.create"}}
	if err != nil || !reflect.DeepEqual(rights, want) {
		t.Fatalf("rights %+v, error %v; want %+v", rights, err, want)
	}
	for _, name := range askedOfTheProject(t, project) {
		if slices.Contains(bucketPermissions, name) {
			t.Errorf("the project test asked %s", name)
		}
	}
	if asked := askedOfTheBucket(t, project, stateBucket); len(asked) != 1 {
		t.Errorf("tests of the bucket %v, want the one that found no bucket", asked)
	}
}

// With the state bucket, Lacking tests the permissions of a bucket that the run needs on it,
// and a permission that the person lacks there blocks the run.
func TestLackingTestsTheBucketPermissionsOnTheStateBucket(t *testing.T) {
	project, services := standIn(t, func(s *gcptest.Survey) {
		s.Lacking = slices.Clone(bucketPermissions)
		s.BucketLacking = []string{"storage.objects.create"}
	})
	project.Update(func(p *gcptest.Project) { p.Buckets = []string{stateBucket} })
	want := Rights{Lacking: []string{"storage.objects.create"}, NotTested: []string{}}
	for _, run := range []Use{Install, Removal} {
		rights, err := lacking(t, services, run)
		if err != nil || !reflect.DeepEqual(rights, want) {
			t.Errorf("run %d: rights %+v, error %v; want %+v", run, rights, err, want)
		}
	}
	asked := [][]string{{"storage.buckets.get", "storage.buckets.setIamPolicy",
		"storage.objects.create"}, {"storage.buckets.get", "storage.objects.create",
		"storage.objects.delete"}}
	if got := askedOfTheBucket(t, project, stateBucket); !reflect.DeepEqual(got, asked) {
		t.Errorf("the tests of the bucket asked %v, want %v", got, asked)
	}
}

// A refusal of the test of the bucket is No for each permission of the bucket; another
// failure stops the check with the bucket in its message.
func TestLackingAnswersARefusalOfTheBucketTestWithNo(t *testing.T) {
	project, services := standIn(t, nil)
	project.Update(func(p *gcptest.Project) { p.Buckets = []string{stateBucket} })
	project.FailOnce("storage.buckets.testIamPermissions", gcptest.Error{Status: 403,
		Reason: "forbidden", Message: "The caller does not have access to the bucket"})
	rights, err := lacking(t, services, Removal)
	want := []string{"storage.buckets.get", "storage.objects.create", "storage.objects.delete"}
	if err != nil || !slices.Equal(rights.Lacking, want) {
		t.Errorf("lacking %v, error %v; want %v", rights.Lacking, err, want)
	}
	project.FailOnce("storage.buckets.testIamPermissions", gcptest.Error{Status: 503,
		Reason: "backendError", Message: "Backend Error"})
	if _, err := lacking(t, services, Removal); err == nil || !strings.Contains(err.Error(),
		"the test on the bucket "+stateBucket+" failed: HTTP 503 Backend Error") {
		t.Errorf("a failed test of the bucket gave %v", err)
	}
}

func TestLackingFailsWhenGoogleRefusesTheTest(t *testing.T) {
	project, services := standIn(t, nil)
	project.Fail("cloudresourcemanager.projects.testIamPermissions", gcptest.Error{
		Status: 403, Reason: "forbidden", Message: "The caller does not have permission"})
	if _, err := lacking(t, services, Install); err == nil ||
		!strings.Contains(err.Error(), "The caller does not have permission") {
		t.Fatalf("got %v", err)
	}
}
