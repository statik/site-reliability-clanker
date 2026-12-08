package gcptest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	iam "google.golang.org/api/iam/v1"
)

// customRoleRoutes adds the methods of the custom roles of a project to mux. A deleted role
// stays, with Deleted set, as in Google Cloud: its ID cannot be used again, but the role can
// be undeleted.
func (p *Project) customRoleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /iam/v1/projects/{project}/roles",
		p.answer("iam.projects.roles.create", p.createRole))
	mux.HandleFunc("GET /iam/v1/projects/{project}/roles",
		p.answer("iam.projects.roles.list", p.listRoles))
	mux.HandleFunc("GET /iam/v1/projects/{project}/roles/{role}",
		p.answer("iam.projects.roles.get", p.getCustomRole))
	mux.HandleFunc("PATCH /iam/v1/projects/{project}/roles/{role}",
		p.answer("iam.projects.roles.patch", p.patchRole))
	mux.HandleFunc("DELETE /iam/v1/projects/{project}/roles/{role}",
		p.answer("iam.projects.roles.delete", p.deleteRole))
	mux.HandleFunc("POST /iam/v1/projects/{project}/roles/{call}",
		p.answer("iam.projects.roles.undelete", p.undeleteRole))
}

func (p *Project) roleName(r *http.Request) string {
	return "projects/" + p.ID + "/roles/" + r.PathValue("role")
}

func (p *Project) createRole(_ *http.Request, body []byte) (any, error) {
	var asked iam.CreateRoleRequest
	if err := json.Unmarshal(body, &asked); err != nil || asked.RoleId == "" ||
		asked.Role == nil {
		return nil, Error{Reason: "badRequest", Message: "no roleId or role"}
	}
	name := "projects/" + p.ID + "/roles/" + asked.RoleId
	if _, found := p.audit().CustomRoles[name]; found {
		return nil, Error{Status: http.StatusConflict, Reason: "alreadyExists",
			Message: "The role " + name + " already exists"}
	}
	role := asked.Role
	role.Name = name
	role.Etag = "BwE="
	if p.audit().CustomRoles == nil {
		p.audit().CustomRoles = map[string]*iam.Role{}
	}
	p.audit().CustomRoles[name] = role
	return role, nil
}

// listRoles answers the custom roles by name. As in Google Cloud, a deleted role is in the list
// only when the call asks for it with showDeleted.
func (p *Project) listRoles(r *http.Request, _ []byte) (any, error) {
	showDeleted := r.URL.Query().Get("showDeleted") == "true"
	names := []string{}
	for name, role := range p.audit().CustomRoles {
		if showDeleted || !role.Deleted {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	answer := iam.ListRolesResponse{Roles: []*iam.Role{}}
	for _, name := range names {
		answer.Roles = append(answer.Roles, p.audit().CustomRoles[name])
	}
	return answer, nil
}

func (p *Project) getCustomRole(r *http.Request, _ []byte) (any, error) {
	role, found := p.audit().CustomRoles[p.roleName(r)]
	if !found {
		return nil, notFound(p.roleName(r))
	}
	return role, nil
}

func (p *Project) patchRole(r *http.Request, body []byte) (any, error) {
	role, found := p.audit().CustomRoles[p.roleName(r)]
	if !found {
		return nil, notFound(p.roleName(r))
	}
	var asked iam.Role
	if err := json.Unmarshal(body, &asked); err != nil {
		return nil, Error{Reason: "badRequest", Message: err.Error()}
	}
	if r.URL.Query().Get("updateMask") != "includedPermissions" {
		return nil, Error{Reason: "badRequest", Message: "gcptest patches includedPermissions " +
			"only"}
	}
	role.IncludedPermissions = asked.IncludedPermissions
	return role, nil
}

func (p *Project) deleteRole(r *http.Request, _ []byte) (any, error) {
	role, found := p.audit().CustomRoles[p.roleName(r)]
	if !found {
		return nil, notFound(p.roleName(r))
	}
	role.Deleted = true
	return role, nil
}

func (p *Project) undeleteRole(r *http.Request, _ []byte) (any, error) {
	id, isUndelete := strings.CutSuffix(r.PathValue("call"), ":undelete")
	if !isUndelete {
		return nil, notFound(r.URL.Path)
	}
	name := "projects/" + p.ID + "/roles/" + id
	role, found := p.audit().CustomRoles[name]
	if !found {
		return nil, notFound(name)
	}
	role.Deleted = false
	return role, nil
}
