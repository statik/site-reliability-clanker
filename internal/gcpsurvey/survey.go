package gcpsurvey

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"
	crmv1 "google.golang.org/api/cloudresourcemanager/v1"
	crm "google.golang.org/api/cloudresourcemanager/v3"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/orgpolicy/v2"
	"google.golang.org/api/serviceusage/v1"
	storage "google.golang.org/api/storage/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
)

// VertexURL is the global endpoint of Vertex AI.
const VertexURL = "https://aiplatform.googleapis.com"

// userAgent names the program in each request. It carries nothing about the person.
const userAgent = "clanker"

var (
	projectPattern = regexp.MustCompile(`^([a-z0-9.-]+:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	regionPattern  = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
)

// Services are the clients of the survey.
type Services struct {
	ResourceManager *crm.Service
	Ancestry        *crmv1.Service
	OrgPolicy       *orgpolicy.Service
	ServiceUsage    *serviceusage.Service
	Compute         *compute.Service
	// Storage tests the permissions of a bucket for Lacking. The survey does not call it.
	Storage *storage.Service
	// Vertex calls Vertex AI with the sign-in, at VertexURL.
	Vertex    *http.Client
	VertexURL string
}

// The path of each API below the address of a stand-in, as internal/gcptest serves them.
const (
	resourceManagerPath = "/cloudresourcemanager/"
	orgPolicyPath       = "/orgpolicy/"
	serviceUsagePath    = "/serviceusage/"
	computePath         = "/compute/v1/"
	storagePath         = "/storage/v1/"
	vertexPath          = "/aiplatform"
)

// clientOptions are the options of a client with the sign-in of source: the project as the
// quota project, and the stand-in at standIn+path when standIn is not "".
func clientOptions(source oauth2.TokenSource, project, standIn,
	path string) []option.ClientOption {
	options := []option.ClientOption{option.WithTokenSource(source),
		option.WithQuotaProject(project), option.WithUserAgent(userAgent)}
	if standIn != "" {
		options = append(options, option.WithEndpoint(standIn+path))
	}
	return options
}

// VertexClient returns an HTTP client for Vertex AI with the sign-in of source, for
// CheckModel.
func VertexClient(source oauth2.TokenSource) *http.Client {
	return &http.Client{Transport: &oauth2.Transport{Source: source,
		Base: gcpauth.NewHTTPClient(nil).Transport}}
}

// NewServices makes the clients of the survey with the sign-in of source. Each call names
// the project as its quota project, so the APIs of the project answer it. vertex is an HTTP
// client with the same sign-in. standIn is the address of a stand-in for the Google APIs, or
// "" for Google.
func NewServices(ctx context.Context, source oauth2.TokenSource, vertex *http.Client,
	project, standIn string) (Services, error) {
	at := func(path string) []option.ClientOption {
		return clientOptions(source, project, standIn, path)
	}
	s := Services{Vertex: vertex, VertexURL: VertexURL}
	if standIn != "" {
		s.VertexURL = standIn + vertexPath
	}
	var err error
	if s.ResourceManager, err = crm.NewService(ctx, at(resourceManagerPath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Cloud Resource Manager: %w", err)
	}
	if s.Ancestry, err = crmv1.NewService(ctx, at(resourceManagerPath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Cloud Resource Manager: %w", err)
	}
	if s.OrgPolicy, err = orgpolicy.NewService(ctx, at(orgPolicyPath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Org Policy: %w", err)
	}
	if s.ServiceUsage, err = serviceusage.NewService(ctx, at(serviceUsagePath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Service Usage: %w", err)
	}
	if s.Compute, err = compute.NewService(ctx, at(computePath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Compute Engine: %w", err)
	}
	if s.Storage, err = storage.NewService(ctx, at(storagePath)...); err != nil {
		return Services{}, fmt.Errorf("make the client of Cloud Storage: %w", err)
	}
	return s, nil
}

// Request is what to survey. Model is the Gemini model to call on Vertex AI, or "" to call
// none.
type Request struct {
	Project string
	Region  string
	Model   string
}

// Check checks the request before any call.
func (r Request) Check() error {
	if !projectPattern.MatchString(r.Project) {
		return fmt.Errorf("%q is not the ID of a Google Cloud project", r.Project)
	}
	if !regionPattern.MatchString(r.Region) {
		return fmt.Errorf("%q is not a Google Cloud region: use a name such as us-central1",
			r.Region)
	}
	return nil
}

// surveyTime is how long a survey may take. It makes some 50 calls.
const surveyTime = 2 * time.Minute

// Run surveys the project with the credentials of source: the Google Cloud sign-in of
// S.R.C., or other credentials of the person. standIn is the address of a stand-in for the
// Google APIs, or "" for Google. It gets an access token first, so that credentials that
// Google refused end it with their error, which gcpauth.ErrSignInEnded matches for the
// sign-in, before any call.
func Run(ctx context.Context, source oauth2.TokenSource, standIn string, r Request) (Report,
	error) {
	if err := r.Check(); err != nil {
		return Report{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, surveyTime)
	defer cancel()
	if _, err := source.Token(); err != nil {
		return Report{}, err
	}
	services, err := NewServices(ctx, source, VertexClient(source), r.Project, standIn)
	if err != nil {
		return Report{}, err
	}
	return Survey(ctx, services, r)
}

// Survey reads the project. It reads the enabled APIs first, and does not call an API that
// the project has not enabled: that section says so instead.
func Survey(ctx context.Context, s Services, r Request) (Report, error) {
	if err := r.Check(); err != nil {
		return Report{}, err
	}
	p := plan{project: r.Project, region: r.Region}
	report := Report{Project: r.Project, Region: r.Region}
	var enabled map[string]bool
	report.APIs, enabled = checkAPIs(ctx, s.ServiceUsage, r.Project)
	off := func(api string) string {
		if enabled == nil || enabled[api] {
			return ""
		}
		return "not checked: the API " + api + " is not enabled in the project, and the " +
			"survey enables nothing"
	}
	report.Permissions = Permissions{List: []Permission{}, Error: off(resourceManagerAPI)}
	report.DenyGuard = DenyGuard{OnProject: Unknown, OnOrganization: Unknown,
		Error: off(resourceManagerAPI)}
	if report.Permissions.Error == "" {
		report.Permissions = checkPermissions(ctx, projectTester(s.ResourceManager, r.Project))
		report.DenyGuard = checkDenyGuard(ctx, s.ResourceManager, s.Ancestry, r.Project)
	}
	report.Policies = Policies{List: []Policy{}, Error: off("orgpolicy.googleapis.com")}
	if report.Policies.Error == "" {
		report.Policies = checkPolicies(ctx, s.OrgPolicy, p)
	}
	report.Capacity = Capacity{Zones: []Zone{}, Quotas: []Quota{},
		Error: off("compute.googleapis.com")}
	if report.Capacity.Error == "" {
		report.Capacity = checkCapacity(ctx, s.Compute, p)
	}
	report.Model = surveyModel(ctx, s, p, r.Model, off("aiplatform.googleapis.com"))
	return report, nil
}

const resourceManagerAPI = "cloudresourcemanager.googleapis.com"

// surveyModel calls the model when the person asked for it and Vertex AI is enabled.
func surveyModel(ctx context.Context, s Services, p plan, model, off string) Model {
	switch {
	case model == "":
		return Model{Model: DefaultModel, Detail: "not checked: pass --check-model to call " +
			DefaultModel + " once"}
	case off != "":
		return Model{Model: model, Detail: off}
	}
	return CheckModel(ctx, s.Vertex, s.VertexURL, p.project, model)
}

// explain says why a call failed, with what to do when Google says it.
func explain(err error) string {
	var answer *googleapi.Error
	if !errors.As(err, &answer) {
		return err.Error()
	}
	text := strings.TrimSpace(fmt.Sprintf("HTTP %d %s", answer.Code, answer.Message))
	for _, detail := range answer.Details {
		info, _ := detail.(map[string]any)
		switch info["reason"] {
		case "SERVICE_DISABLED":
			return text + " (enable the API in the project that the message names)"
		case "USER_PROJECT_DENIED":
			return text + " (the survey bills its calls to the project, which needs the " +
				"permission serviceusage.services.use, as in the role Service Usage Consumer)"
		}
	}
	if answer.Code == http.StatusUnauthorized {
		return text + " (sign in again with `clanker gcp login`)"
	}
	return text
}
