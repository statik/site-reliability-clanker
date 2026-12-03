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
	list := []Policy{}
	for _, c := range constraints {
		name := "projects/" + p.project + "/policies/" + c.name
		effective, err := service.Projects.Policies.GetEffectivePolicy(name).Context(ctx).Do()
		if err != nil {
			list = append(list, Policy{Constraint: c.name, Effect: "not read",
				Blocks: Unknown, Why: explain(err)})
			continue
		}
		list = append(list, evaluate(c, rulesOf(effective), p))
	}
	return Policies{List: list}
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
	err := service.MachineTypes.List(project, name).Filter(`name eq "(c4a|t2a)-.*"`).Pages(
		ctx, func(page *compute.MachineTypeList) error {
			for _, machine := range page.Items {
				zone.C4A = zone.C4A || strings.HasPrefix(machine.Name, "c4a-")
				zone.T2A = zone.T2A || strings.HasPrefix(machine.Name, "t2a-")
			}
			return nil
		})
	return zone, err
}

// DefaultModel is the Claude model that the survey calls on Vertex AI.
const DefaultModel = "claude-opus-5-5"

// vertexVersion is the version of the Messages API on Vertex AI, in the body.
const vertexVersion = "vertex-2023-10-16"

// checkModel makes one Messages call of one token to the model through the global endpoint
// of Vertex AI.
func checkModel(ctx context.Context, client *http.Client, base string, p plan,
	model string) Model {
	address := fmt.Sprintf("%s/v1/projects/%s/locations/global/publishers/anthropic/models/"+
		"%s:rawPredict", strings.TrimSuffix(base, "/"), p.project, model)
	body, err := json.Marshal(map[string]any{"anthropic_version": vertexVersion,
		"max_tokens": 1, "messages": []map[string]string{{"role": "user", "content": "Hi"}}})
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
	return Model{Model: model, Answers: Yes, Detail: "the model answered one token on the " +
		"global endpoint"}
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
		text += ": enable the model for the project in Model Garden"
	}
	return strings.TrimSpace(text)
}
