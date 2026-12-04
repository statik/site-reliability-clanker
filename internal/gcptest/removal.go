package gcptest

import (
	"net/http"
	"slices"
	"strings"

	"google.golang.org/api/cloudasset/v1"
	"google.golang.org/api/iam/v1"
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
