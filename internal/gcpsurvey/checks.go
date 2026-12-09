package gcpsurvey

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"

	"google.golang.org/api/compute/v1"
	"google.golang.org/api/orgpolicy/v2"
	"google.golang.org/api/serviceusage/v1"
)

// neededAPIs are the APIs that the home stack needs.
var neededAPIs = []string{"artifactregistry.googleapis.com", "aiplatform.googleapis.com",
	"certificatemanager.googleapis.com", "cloudasset.googleapis.com",
	"cloudresourcemanager.googleapis.com", "compute.googleapis.com", "dns.googleapis.com",
	"iam.googleapis.com", "iamcredentials.googleapis.com", "logging.googleapis.com",
	"orgpolicy.googleapis.com", "policytroubleshooter.googleapis.com", "run.googleapis.com",
	"secretmanager.googleapis.com", "serviceusage.googleapis.com", "sqladmin.googleapis.com",
	"storage.googleapis.com"}

// checkAPIs lists the enabled APIs of the project and returns the needed ones that are not
// enabled, and the set of the enabled ones, or nil when the list cannot be read.
func checkAPIs(ctx context.Context, service *serviceusage.Service, project string) (APIs,
	map[string]bool) {
	report := APIs{Needed: neededAPIs, Missing: []string{}}
	enabled, err := EnabledAPIs(ctx, service, project)
	if err != nil {
		report.Error = explain(err)
		return report, nil
	}
	for _, api := range neededAPIs {
		if !enabled[api] {
			report.Missing = append(report.Missing, api)
		}
	}
	return report, enabled
}

// EnabledAPIs returns the set of the enabled APIs of the project, such as
// aiplatform.googleapis.com. It needs the permission serviceusage.services.list.
func EnabledAPIs(ctx context.Context, service *serviceusage.Service,
	project string) (map[string]bool, error) {
	enabled := map[string]bool{}
	err := service.Services.List("projects/"+project).Filter("state:ENABLED").Pages(ctx,
		func(page *serviceusage.ListServicesResponse) error {
			for _, api := range page.Services {
				enabled[path.Base(api.Name)] = true
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return enabled, nil
}

// checkPolicies reads the effective policy of each constraint on the project.
func checkPolicies(ctx context.Context, service *orgpolicy.Service, p plan) Policies {
	return Policies{List: readPolicies(ctx, service, p, constraints)}
}

// HomePolicies reads the effective policies of the constraints of the survey, which the home
// stack depends on, for the checks of the installer before it creates anything.
func HomePolicies(ctx context.Context, service *orgpolicy.Service, project,
	region string) []Policy {
	return readPolicies(ctx, service, plan{project: project, region: region}, constraints)
}

func readPolicies(ctx context.Context, service *orgpolicy.Service, p plan,
	read []constraint) []Policy {
	list := []Policy{}
	for _, c := range read {
		name := "projects/" + p.project + "/policies/" + c.name
		effective, err := service.Projects.Policies.GetEffectivePolicy(name).Context(ctx).Do()
		if err != nil {
			list = append(list, Policy{Constraint: c.name, Effect: "not read",
				Blocks: Unknown, Why: explain(err)})
			continue
		}
		list = append(list, evaluate(c, rulesOf(effective), p))
	}
	return list
}

// cpuQuotas are the regional quotas of the report.
var cpuQuotas = []string{"CPUS", "T2A_CPUS", "C4A_CPUS"}

// checkCapacity lists the zones of the region with their C4A and T2A machine types, and
// the regional quotas of CPUs.
func checkCapacity(ctx context.Context, service *compute.Service, p plan) Capacity {
	region, err := service.Regions.Get(p.project, p.region).Context(ctx).Do()
	if err != nil {
		return Capacity{Zones: []Zone{}, Quotas: []Quota{}, Error: explain(err)}
	}
	capacity := Capacity{Zones: []Zone{}, Quotas: []Quota{}}
	for _, quota := range region.Quotas {
		if slices.Contains(cpuQuotas, quota.Metric) {
			capacity.Quotas = append(capacity.Quotas, Quota{Metric: quota.Metric,
				Limit: quota.Limit, Usage: quota.Usage})
		}
	}
	for _, zoneURL := range region.Zones {
		zone, err := armZone(ctx, service, p.project, path.Base(zoneURL))
		if err != nil {
			capacity.Error = joinErrors(capacity.Error, explain(err))
			continue
		}
		capacity.Zones = append(capacity.Zones, zone)
	}
	sort.Slice(capacity.Zones, func(i, j int) bool {
		return capacity.Zones[i].Name < capacity.Zones[j].Name
	})
	return capacity
}

// armZone reads the Arm machine types of one zone.
func armZone(ctx context.Context, service *compute.Service, project, name string) (Zone,
	error) {
	zone := Zone{Name: name}
	err := service.MachineTypes.List(project, name).Pages(ctx,
		func(page *compute.MachineTypeList) error {
			for _, machine := range page.Items {
				zone.C4A = zone.C4A || strings.HasPrefix(machine.Name, "c4a-")
				zone.T2A = zone.T2A || strings.HasPrefix(machine.Name, "t2a-")
			}
			return nil
		})
	return zone, err
}

// DefaultModel is the Gemini model that the survey calls on Vertex AI: the model of the
// roles Author, Investigator and Reviewer.
const DefaultModel = "gemini-3.1-pro-preview"

// CheckModel makes one chat call with a very short answer to a Gemini model, through the
// OpenAI-compatible route on the global endpoint of Vertex AI at base: the route that the
// core uses. client carries the sign-in. When the model does not answer, Detail says why
// and what to do.
func CheckModel(ctx context.Context, client *http.Client, base, project,
	model string) Model {
	address := fmt.Sprintf("%s/v1/projects/%s/locations/global/endpoints/openapi/"+
		"chat/completions", strings.TrimSuffix(base, "/"), project)
	body, err := json.Marshal(map[string]any{"model": "google/" + model, "max_tokens": 8,
		"messages":        []map[string]string{{"role": "user", "content": "Hi"}},
		"response_format": map[string]string{"type": "json_object"}})
	if err != nil {
		return Model{Model: model, Answers: No, Detail: err.Error()}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address,
		bytes.NewReader(body))
	if err != nil {
		return Model{Model: model, Answers: No, Detail: err.Error()}
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return Model{Model: model, Answers: No, Detail: explain(err)}
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	if response.StatusCode != http.StatusOK {
		return Model{Model: model, Answers: No, Status: response.StatusCode,
			Detail: modelError(response.StatusCode, answer)}
	}
	return Model{Model: model, Answers: Yes, Status: http.StatusOK,
		Detail: "It answered on the global endpoint."}
}

// googleError is the error body of a Google API. The OpenAI-compatible route of Vertex AI
// can send it as a list of one.
type googleError struct {
	Error struct {
		Message string `json:"message"`
		Details []struct {
			Reason string `json:"reason"`
		} `json:"details"`
	} `json:"error"`
}

// readGoogleError reads the error body of a refused call, or returns an empty one.
func readGoogleError(body []byte) googleError {
	var answer googleError
	if json.Unmarshal(body, &answer) == nil {
		return answer
	}
	var list []googleError
	if json.Unmarshal(body, &list) == nil && len(list) > 0 {
		return list[0]
	}
	return googleError{}
}

// infoAdvice says what to do for the reason of the ErrorInfo detail of a refused call of the
// model, a google.rpc.ErrorInfo.
var infoAdvice = map[string]string{
	"SERVICE_DISABLED": "the Vertex AI API (aiplatform.googleapis.com) is not enabled in " +
		"the project: enable it, and give Google a few minutes after it is enabled",
	"BILLING_DISABLED": "the project has no active billing account, which Vertex AI needs: " +
		"link one to the project",
}

// statusAdvice says what to do for the HTTP status of a refused call of the model that has
// no detail of infoAdvice.
var statusAdvice = map[int]string{
	http.StatusUnauthorized: "the sign-in has ended: sign in again with `clanker gcp login`",
	http.StatusForbidden: "the sign-in needs the permission aiplatform.endpoints.predict on " +
		"the project, as in the role Vertex AI User",
	http.StatusNotFound: "this model is not available in this project; set another model " +
		"for the role. The core calls the global endpoint, so a model that only a regional " +
		"endpoint serves does not answer it",
	http.StatusTooManyRequests: "the project has no quota left for this model now: try " +
		"again in a minute, or ask for more quota of the model on the global endpoint",
}

// modelError says why a call of the model failed, with what to do when the answer says it.
func modelError(status int, body []byte) string {
	answer := readGoogleError(body).Error
	text := strings.TrimSpace(fmt.Sprintf("HTTP %d %s", status, answer.Message))
	for _, detail := range answer.Details {
		if advice, known := infoAdvice[detail.Reason]; known {
			return text + ": " + advice
		}
	}
	if advice, known := statusAdvice[status]; known {
		return text + ": " + advice
	}
	return text
}
