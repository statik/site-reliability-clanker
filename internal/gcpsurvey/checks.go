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
	enabled := map[string]bool{}
	err := service.Services.List("projects/"+project).Filter("state:ENABLED").Pages(ctx,
		func(page *serviceusage.ListServicesResponse) error {
			for _, api := range page.Services {
				enabled[path.Base(api.Name)] = true
			}
			return nil
		})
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

// checkPolicies reads the effective policy of each constraint on the project.
func checkPolicies(ctx context.Context, service *orgpolicy.Service, p plan) Policies {
	return Policies{List: readPolicies(ctx, service, p, constraints)}
}

// HomePolicies reads the effective policies of the constraints that the home stack depends
// on, for the checks of the installer before it creates anything.
func HomePolicies(ctx context.Context, service *orgpolicy.Service, project,
	region string) []Policy {
	needed := []constraint{}
	for _, c := range constraints {
		if c.home {
			needed = append(needed, c)
		}
	}
	return readPolicies(ctx, service, plan{project: project, region: region}, needed)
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

// checkModel makes one chat call with a very short answer to the model, through the
// OpenAI-compatible route on the global endpoint of Vertex AI. It is the route that the core
// uses.
func checkModel(ctx context.Context, client *http.Client, base string, p plan,
	model string) Model {
	address := fmt.Sprintf("%s/v1/projects/%s/locations/global/endpoints/openapi/"+
		"chat/completions", strings.TrimSuffix(base, "/"), p.project)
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
		return Model{Model: model, Answers: No, Detail: modelError(response.StatusCode, answer)}
	}
	return Model{Model: model, Answers: Yes, Detail: "It answered on the global endpoint."}
}

// modelError says why a call of the model failed.
func modelError(status int, body []byte) string {
	var answer struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &answer)
	text := fmt.Sprintf("HTTP %d %s", status, answer.Error.Message)
	if status == http.StatusNotFound {
		text += ": this model is not available in this project; set another model for the role"
	}
	return strings.TrimSpace(text)
}
