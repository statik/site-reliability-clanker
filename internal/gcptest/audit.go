package gcptest

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	crm "google.golang.org/api/cloudresourcemanager/v3"
	iam "google.golang.org/api/iam/v1"
	troubleshooter "google.golang.org/api/policytroubleshooter/v3"
)

// Audit is what the permission audit reads and changes in a project: the permissions that
// can be tested, the predefined roles, the service accounts, the IAM policies, and the
// answers of Policy Troubleshooter. IAM is below /iam/ and Policy Troubleshooter below
// /policytroubleshooter/.
type Audit struct {
	// Testable are the permissions that can be tested on the project, and
	// OrganizationTestable those on the organization of Survey.Organization.
	Testable             []*iam.Permission
	OrganizationTestable []*iam.Permission
	// PageSize is how many permissions a page of queryTestablePermissions holds; 0 is all.
	PageSize int
	// Roles are the permissions of the predefined roles by name.
	Roles map[string][]string
	// Accounts are the service accounts of the project by email.
	Accounts map[string]*iam.ServiceAccount
	// CustomRoles are the custom roles of the project by name, projects/ID/roles/ROLE_ID.
	CustomRoles map[string]*iam.Role
	// Policy is the IAM policy of the project, and AccountPolicies the policies of the
	// service accounts by email.
	Policy          *crm.Policy
	AccountPolicies map[string]*iam.Policy
	// Troubleshoot answers Policy Troubleshooter. Nil answers CAN_ACCESS.
	Troubleshoot func(tuple *troubleshooter.GoogleCloudPolicytroubleshooterIamV3AccessTuple) (
		*troubleshooter.GoogleCloudPolicytroubleshooterIamV3TroubleshootIamPolicyResponse, error)
}

// auditRoutes adds the methods of the audit to mux.
func (p *Project) auditRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /iam/v1/permissions:queryTestablePermissions",
		p.answer("iam.permissions.queryTestablePermissions", p.queryTestable))
	mux.HandleFunc("GET /iam/v1/roles/{role}", p.answer("iam.roles.get", p.getRole))
	mux.HandleFunc("POST /iam/v1/projects/{project}/serviceAccounts",
		p.answer("iam.projects.serviceAccounts.create", p.createAccount))
	mux.HandleFunc("GET /iam/v1/projects/{project}/serviceAccounts/{account}",
		p.answer("iam.projects.serviceAccounts.get", p.getAccount))
	mux.HandleFunc("DELETE /iam/v1/projects/{project}/serviceAccounts/{account}",
		p.answer("iam.projects.serviceAccounts.delete", p.deleteAccount))
	mux.HandleFunc("POST /iam/v1/projects/{project}/serviceAccounts/{call}", p.accountPolicy)
	p.customRoleRoutes(mux)
	mux.HandleFunc("POST /policytroubleshooter/v3/iam:troubleshoot",
		p.answer("policytroubleshooter.iam.troubleshoot", p.troubleshoot))
}

func (p *Project) audit() *Audit {
	if p.Audit == nil {
		p.Audit = &Audit{}
	}
	return p.Audit
}

// projectCall answers the POST methods of a project of Cloud Resource Manager by their verb.
func (p *Project) projectCall(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.PathValue("call"), ":getIamPolicy"):
		p.answer("cloudresourcemanager.projects.getIamPolicy", p.getProjectPolicy)(w, r)
	case strings.HasSuffix(r.PathValue("call"), ":setIamPolicy"):
		p.answer("cloudresourcemanager.projects.setIamPolicy", p.setProjectPolicy)(w, r)
	default:
		p.answer("cloudresourcemanager.projects.testIamPermissions", p.testProject)(w, r)
	}
}

func (p *Project) queryTestable(r *http.Request, body []byte) (any, error) {
	var asked iam.QueryTestablePermissionsRequest
	if err := json.Unmarshal(body, &asked); err != nil {
		return nil, Error{Reason: "badRequest", Message: err.Error()}
	}
	var all []*iam.Permission
	switch asked.FullResourceName {
	case "//cloudresourcemanager.googleapis.com/projects/" + p.ID:
		all = p.audit().Testable
	case "//cloudresourcemanager.googleapis.com/organizations/" + p.survey().Organization:
		all = p.audit().OrganizationTestable
	default:
		return nil, notFound(asked.FullResourceName)
	}
	start, _ := strconv.Atoi(asked.PageToken)
	end := len(all)
	if size := p.audit().PageSize; size > 0 && start+size < end {
		end = start + size
	}
	answer := iam.QueryTestablePermissionsResponse{Permissions: all[start:end]}
	if end < len(all) {
		answer.NextPageToken = strconv.Itoa(end)
	}
	return answer, nil
}

func (p *Project) getRole(r *http.Request, _ []byte) (any, error) {
	name := "roles/" + r.PathValue("role")
	permissions, found := p.audit().Roles[name]
	if !found {
		return nil, notFound(name)
	}
	return iam.Role{Name: name, IncludedPermissions: permissions}, nil
}

func (p *Project) createAccount(_ *http.Request, body []byte) (any, error) {
	var asked iam.CreateServiceAccountRequest
	if err := json.Unmarshal(body, &asked); err != nil || asked.AccountId == "" {
		return nil, Error{Reason: "badRequest", Message: "no accountId"}
	}
	email := asked.AccountId + "@" + p.ID + ".iam.gserviceaccount.com"
	if _, found := p.audit().Accounts[email]; found {
		return nil, Error{Status: http.StatusConflict, Reason: "alreadyExists",
			Message: "Service account " + asked.AccountId + " already exists"}
	}
	account := &iam.ServiceAccount{Email: email,
		Name: "projects/" + p.ID + "/serviceAccounts/" + email}
	if asked.ServiceAccount != nil {
		account.Description = asked.ServiceAccount.Description
		account.DisplayName = asked.ServiceAccount.DisplayName
	}
	if p.audit().Accounts == nil {
		p.audit().Accounts = map[string]*iam.ServiceAccount{}
	}
	p.audit().Accounts[email] = account
	return account, nil
}

func (p *Project) getAccount(r *http.Request, _ []byte) (any, error) {
	account, found := p.audit().Accounts[r.PathValue("account")]
	if !found {
		return nil, notFound("serviceAccounts/" + r.PathValue("account"))
	}
	return account, nil
}

func (p *Project) deleteAccount(r *http.Request, _ []byte) (any, error) {
	email := r.PathValue("account")
	if _, found := p.audit().Accounts[email]; !found {
		return nil, notFound("serviceAccounts/" + email)
	}
	delete(p.audit().Accounts, email)
	delete(p.audit().AccountPolicies, email)
	return map[string]any{}, nil
}

// accountPolicy answers getIamPolicy and setIamPolicy of a service account.
func (p *Project) accountPolicy(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.PathValue("call"), ":setIamPolicy") {
		p.answer("iam.projects.serviceAccounts.setIamPolicy", p.setAccountPolicy)(w, r)
		return
	}
	p.answer("iam.projects.serviceAccounts.getIamPolicy", p.getAccountPolicy)(w, r)
}

func (p *Project) getAccountPolicy(r *http.Request, _ []byte) (any, error) {
	email, err := verb(r, "getIamPolicy")
	if err != nil {
		return nil, err
	}
	if _, found := p.audit().Accounts[email]; !found {
		return nil, notFound("serviceAccounts/" + email)
	}
	if policy := p.audit().AccountPolicies[email]; policy != nil {
		return policy, nil
	}
	return iam.Policy{Etag: "BwE="}, nil
}

func (p *Project) setAccountPolicy(r *http.Request, body []byte) (any, error) {
	email, err := verb(r, "setIamPolicy")
	if err != nil {
		return nil, err
	}
	var asked iam.SetIamPolicyRequest
	if err := json.Unmarshal(body, &asked); err != nil || asked.Policy == nil {
		return nil, Error{Reason: "badRequest", Message: "no policy"}
	}
	if p.audit().AccountPolicies == nil {
		p.audit().AccountPolicies = map[string]*iam.Policy{}
	}
	p.audit().AccountPolicies[email] = asked.Policy
	return asked.Policy, nil
}

func (p *Project) getProjectPolicy(r *http.Request, body []byte) (any, error) {
	if _, err := verb(r, "getIamPolicy"); err != nil {
		return nil, err
	}
	var asked crm.GetIamPolicyRequest
	if err := json.Unmarshal(body, &asked); err != nil {
		return nil, Error{Reason: "badRequest", Message: err.Error()}
	}
	if asked.Options == nil || asked.Options.RequestedPolicyVersion != 3 {
		return nil, Error{Reason: "badRequest", Message: "gcptest answers policy version 3 " +
			"only, which keeps the conditions"}
	}
	if p.audit().Policy == nil {
		p.audit().Policy = &crm.Policy{Etag: "BwE=", Version: 3}
	}
	return p.audit().Policy, nil
}

// setProjectPolicy writes the IAM policy of the project when its etag is the current one.
func (p *Project) setProjectPolicy(r *http.Request, body []byte) (any, error) {
	if _, err := verb(r, "setIamPolicy"); err != nil {
		return nil, err
	}
	var asked crm.SetIamPolicyRequest
	if err := json.Unmarshal(body, &asked); err != nil || asked.Policy == nil {
		return nil, Error{Reason: "badRequest", Message: "no policy"}
	}
	current := p.audit().Policy
	if current != nil && asked.Policy.Etag != current.Etag {
		return nil, Error{Status: http.StatusConflict, Reason: "aborted",
			Message: "There were concurrent policy changes."}
	}
	policy := asked.Policy
	policy.Etag = "BwE" + strconv.Itoa(len(p.calls)) + "="
	p.audit().Policy = policy
	return policy, nil
}

func (p *Project) troubleshoot(_ *http.Request, body []byte) (any, error) {
	var asked troubleshooter.GoogleCloudPolicytroubleshooterIamV3TroubleshootIamPolicyRequest
	if err := json.Unmarshal(body, &asked); err != nil || asked.AccessTuple == nil {
		return nil, Error{Reason: "badRequest", Message: "no accessTuple"}
	}
	if p.audit().Troubleshoot == nil {
		return troubleshooter.GoogleCloudPolicytroubleshooterIamV3TroubleshootIamPolicyResponse{
			AccessTuple: asked.AccessTuple, OverallAccessState: "CAN_ACCESS"}, nil
	}
	return p.audit().Troubleshoot(asked.AccessTuple)
}
