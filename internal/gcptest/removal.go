package gcptest

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	artifactregistry "google.golang.org/api/artifactregistry/v1"
	"google.golang.org/api/cloudasset/v1"
	"google.golang.org/api/iam/v1"
	run "google.golang.org/api/run/v2"
	sqladmin "google.golang.org/api/sqladmin/v1"
)

// The removal of the home stack on Google Cloud and its proof.
//
// Cloud Asset Inventory is below /cloudasset/. Its method
// "cloudasset.assets.searchAllResources" answers the assets of Project.Assets, one list
// after the other, the last one repeating, as an inventory that catches up with the
// deletions. A query labels.<key>:<value> keeps the assets whose label contains the value.
//
// Cloud SQL is below /sqladmin/: "sqladmin.instances.list" answers Project.SQLInstances,
// and "sqladmin.backups.list" Project.Backups. IAM lists the accounts of Audit.Accounts
// ("iam.projects.serviceAccounts.list").
//
// Cloud Run is below /run/: "run.jobs.list" answers Project.Jobs in any location,
// "run.executions.list" the executions of a job of Project.Executions, and
// "run.executions.cancel" gives an execution its completion time, in an operation that is
// done. Artifact
// Registry is below /artifactregistry/: "artifactregistry.repositories.list" and
// "artifactregistry.repositories.get" answer the repositories of Project.Repositories in
// any location, and "artifactregistry.packages.delete" removes a package of one, in an
// operation that "artifactregistry.operations.get" answers as done.

// removalRoutes adds the methods of the proof of the removal to mux.
func (p *Project) removalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /cloudasset/v1/projects/{call}",
		p.answer("cloudasset.assets.searchAllResources", p.searchAssets))
	mux.HandleFunc("GET /sqladmin/v1/projects/{project}/instances",
		p.answer("sqladmin.instances.list", p.listSQLInstances))
	mux.HandleFunc("GET /sqladmin/v1/projects/{project}/backups",
		p.answer("sqladmin.backups.list", p.listBackups))
	mux.HandleFunc("GET /iam/v1/projects/{project}/serviceAccounts",
		p.answer("iam.projects.serviceAccounts.list", p.listAccounts))
	mux.HandleFunc("GET /run/v2/projects/{project}/locations/{location}/jobs",
		p.answer("run.jobs.list", p.listJobs))
	executions := "/run/v2/projects/{project}/locations/{location}/jobs/{job}/executions"
	mux.HandleFunc("GET "+executions, p.answer("run.executions.list", p.listExecutions))
	mux.HandleFunc("POST "+executions+"/{call}",
		p.answer("run.executions.cancel", p.cancelExecution))
	registry := "/artifactregistry/v1/projects/{project}/locations/{location}/"
	mux.HandleFunc("GET "+registry+"repositories",
		p.answer("artifactregistry.repositories.list", p.listRepositories))
	mux.HandleFunc("GET "+registry+"repositories/{repository}",
		p.answer("artifactregistry.repositories.get", p.getRepository))
	mux.HandleFunc("DELETE "+registry+"repositories/{repository}/packages/{package}",
		p.answer("artifactregistry.packages.delete", p.deletePackage))
	mux.HandleFunc("GET "+registry+"operations/{operation}",
		p.answer("artifactregistry.operations.get", p.getRegistryOperation))
}

// location is the parent of the regional resources of a call.
func location(r *http.Request) string {
	return "projects/" + r.PathValue("project") + "/locations/" + r.PathValue("location")
}

func (p *Project) listJobs(r *http.Request, _ []byte) (any, error) {
	answer := run.GoogleCloudRunV2ListJobsResponse{Jobs: []*run.GoogleCloudRunV2Job{}}
	for _, job := range p.Jobs {
		answer.Jobs = append(answer.Jobs, &run.GoogleCloudRunV2Job{
			Name: location(r) + "/jobs/" + job})
	}
	return answer, nil
}

func (p *Project) listExecutions(r *http.Request, _ []byte) (any, error) {
	return run.GoogleCloudRunV2ListExecutionsResponse{
		Executions: p.Executions[r.PathValue("job")]}, nil
}

// cancelExecution ends an execution of a job that has not ended, as Cloud Run does once its
// tasks stopped.
func (p *Project) cancelExecution(r *http.Request, _ []byte) (any, error) {
	id, err := verb(r, "cancel")
	if err != nil {
		return nil, err
	}
	name := location(r) + "/jobs/" + r.PathValue("job") + "/executions/" + id
	for _, execution := range p.Executions[r.PathValue("job")] {
		if execution.Name != name {
			continue
		}
		if execution.CompletionTime != "" {
			return nil, Error{Reason: "failedPrecondition",
				Message: "Execution " + id + " has already completed."}
		}
		execution.CompletionTime = "2026-12-04T09:30:00Z"
		execution.CancelledCount = 1
		return run.GoogleLongrunningOperation{Name: name, Done: true}, nil
	}
	return nil, notFound(name)
}

func (p *Project) listRepositories(r *http.Request, _ []byte) (any, error) {
	answer := artifactregistry.ListRepositoriesResponse{
		Repositories: []*artifactregistry.Repository{}}
	for _, id := range slices.Sorted(maps.Keys(p.Repositories)) {
		answer.Repositories = append(answer.Repositories, &artifactregistry.Repository{
			Name: location(r) + "/repositories/" + id, Format: "DOCKER"})
	}
	return answer, nil
}

func (p *Project) getRepository(r *http.Request, _ []byte) (any, error) {
	id := r.PathValue("repository")
	if _, found := p.Repositories[id]; !found {
		return nil, notFound(location(r) + "/repositories/" + id)
	}
	return artifactregistry.Repository{Name: location(r) + "/repositories/" + id,
		Format: "DOCKER"}, nil
}

func (p *Project) deletePackage(r *http.Request, _ []byte) (any, error) {
	id, name := r.PathValue("repository"), r.PathValue("package")
	packages, found := p.Repositories[id]
	if !found || !slices.Contains(packages, name) {
		return nil, notFound(location(r) + "/repositories/" + id + "/packages/" + name)
	}
	p.Repositories[id] = slices.DeleteFunc(packages, func(other string) bool {
		return other == name
	})
	return artifactregistry.Operation{Name: location(r) + "/operations/delete-" + name}, nil
}

func (p *Project) getRegistryOperation(r *http.Request, _ []byte) (any, error) {
	return artifactregistry.Operation{Name: location(r) + "/operations/" +
		r.PathValue("operation"), Done: true}, nil
}

func (p *Project) searchAssets(r *http.Request, _ []byte) (any, error) {
	project, err := verb(r, "searchAllResources")
	if err != nil {
		return nil, err
	}
	if project != p.ID {
		return nil, notFound("projects/" + project)
	}
	answer := cloudasset.SearchAllResourcesResponse{Results: []*cloudasset.ResourceSearchResult{}}
	if len(p.Assets) == 0 {
		return answer, nil
	}
	assets := p.Assets[0]
	if len(p.Assets) > 1 {
		p.Assets = p.Assets[1:]
	}
	key, value, labeled := strings.Cut(strings.TrimPrefix(r.URL.Query().Get("query"),
		"labels."), ":")
	for _, asset := range assets {
		if !labeled || strings.Contains(asset.Labels[key], value) {
			answer.Results = append(answer.Results, asset)
		}
	}
	return answer, nil
}

func (p *Project) listSQLInstances(*http.Request, []byte) (any, error) {
	return sqladmin.InstancesListResponse{Items: p.SQLInstances}, nil
}

func (p *Project) listBackups(*http.Request, []byte) (any, error) {
	return sqladmin.ListBackupsResponse{Backups: p.Backups}, nil
}

func (p *Project) listAccounts(*http.Request, []byte) (any, error) {
	emails := []string{}
	for email := range p.audit().Accounts {
		emails = append(emails, email)
	}
	slices.Sort(emails)
	answer := iam.ListServiceAccountsResponse{Accounts: []*iam.ServiceAccount{}}
	for _, email := range emails {
		answer.Accounts = append(answer.Accounts, p.audit().Accounts[email])
	}
	return answer, nil
}
