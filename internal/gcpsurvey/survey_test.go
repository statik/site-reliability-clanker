package gcpsurvey

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"
)

func TestTheRequestNamesAProjectAndARegion(t *testing.T) {
	for _, request := range []Request{{Project: "Bad Name", Region: "us-central1"},
		{Project: "alpha-project", Region: "us central1"}, {Project: "", Region: ""}} {
		if err := request.Check(); err == nil {
			t.Errorf("%+v was accepted", request)
		}
	}
	if _, err := Survey(context.Background(), Services{}, Request{Project: "x"}); err == nil {
		t.Fatal("a survey of a project that is not valid ran")
	}
	good := Request{Project: "alpha-project", Region: "europe-west4"}
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
}

// headers records the headers of each request to a server of the test.
type headers struct {
	mu  sync.Mutex
	all []http.Header
}

func (h *headers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.all = append(h.all, r.Header.Clone())
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{}`))
}

func TestEachCallNamesTheProjectAsItsQuotaProjectAndOnlyClanker(t *testing.T) {
	recorded := &headers{}
	server := httptest.NewServer(recorded)
	t.Cleanup(server.Close)
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"})
	services, err := NewServices(context.Background(), source, server.Client(),
		"alpha-project", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	report, _ := checkAPIs(context.Background(), services.ServiceUsage, "alpha-project")
	if report.Error != "" {
		t.Fatal(report.Error)
	}
	if len(recorded.all) != 1 {
		t.Fatalf("%d requests", len(recorded.all))
	}
	sent := recorded.all[0]
	if sent.Get("X-Goog-User-Project") != "alpha-project" ||
		sent.Get("Authorization") != "Bearer test-token" {
		t.Fatalf("headers %v", sent)
	}
	if agent := sent.Get("User-Agent"); !strings.HasPrefix(agent, "clanker") {
		t.Fatalf("User-Agent %q", agent)
	}
}

func TestADisabledAPISaysWhereToEnableIt(t *testing.T) {
	err := &googleapi.Error{Code: http.StatusForbidden, Message: "Cloud Resource Manager " +
		"API has not been used in project 0 before or it is disabled.",
		Details: []any{map[string]any{"reason": "SERVICE_DISABLED"}}}
	if got := explain(err); !strings.Contains(got, "enable the API") ||
		!strings.Contains(got, "HTTP 403") {
		t.Fatalf("explain %q", got)
	}
	billing := &googleapi.Error{Code: http.StatusForbidden, Message: "Caller does not have " +
		"required permission to use project alpha-project.",
		Details: []any{map[string]any{"reason": "USER_PROJECT_DENIED"}}}
	if got := explain(billing); !strings.Contains(got, "serviceusage.services.use") {
		t.Fatalf("explain %q", got)
	}
	signedOut := &googleapi.Error{Code: http.StatusUnauthorized, Message: "invalid"}
	if got := explain(signedOut); !strings.Contains(got, "clanker gcp login") {
		t.Fatalf("explain %q", got)
	}
}

func TestTheReportReadsAsLines(t *testing.T) {
	report := Report{Project: "alpha-project", Region: "us-central1",
		APIs: APIs{Needed: neededAPIs, Missing: []string{"run.googleapis.com"}},
		Permissions: Permissions{List: []Permission{
			{Name: "run.jobs.create", Area: "Cloud Run", Has: No},
			{Name: "storage.buckets.create", Area: "Storage", Has: Yes},
			{Name: "storage.objects.create", Area: "Storage", Has: Unknown, Why: bucketWhy}}},
		DenyGuard: DenyGuard{Organization: "organizations/1", OnOrganization: No,
			OnProject: Yes},
		Policies: Policies{List: []Policy{{Constraint: "compute.requireShieldedVm",
			Effect: "enforced", Blocks: Check, Why: "the image must boot with UEFI"}}},
		Capacity: Capacity{Zones: []Zone{{Name: "us-central1-a", C4A: true}},
			Quotas: []Quota{{Metric: "CPUS", Limit: 24, Usage: 2}}},
		Model: Model{Model: DefaultModel, Detail: "not checked"}}
	var out bytes.Buffer
	if err := Write(&out, report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"It only read: it changed nothing.", "run.googleapis.com",
		"you lack 1 of the 3 that the home stack needs, and the survey cannot tell for 1:",
		"Cloud Run: run.jobs.create (missing)",
		"Storage: storage.objects.create (a test of the project cannot answer it: an owner",
		"on the organization organizations/1: no", "on the project: yes",
		"compute.requireShieldedVm: enforced. Blocks: check",
		"us-central1-a: C4A yes, T2A no", "quota CPUS: 2 used of 24", "not checked"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report has no %q:\n%s", want, out.String())
		}
	}
}
