package awstest

import (
	"cmp"
	"encoding/xml"
	"net/http"
	"strconv"
	"strings"
)

// Role is an IAM role.
type Role struct {
	Name string
	// Path is / when it is empty.
	Path string
	Tags map[string]string
}

func init() {
	register("iam", map[string]handler{
		"GetRole":                 (*Account).getRole,
		"SimulatePrincipalPolicy": (*Account).simulatePrincipalPolicy,
		"ListRoles":               (*Account).listRoles,
		"ListRoleTags":            (*Account).listRoleTags,
	})
}

// arn returns the ARN of a role of an account.
func (r Role) arn(account string) string {
	return "arn:aws:iam::" + account + ":role" + cmp.Or(r.Path, "/") + r.Name
}

func (a *Account) role(name string) (Role, error) {
	for _, role := range a.Roles {
		if role.Name == name {
			return role, nil
		}
	}
	return Role{}, &Error{Status: http.StatusNotFound, Code: "NoSuchEntity",
		Message: "The role with name " + name + " cannot be found."}
}

func (a *Account) getRole(req *request) (any, error) {
	role, err := a.role(req.Params.Get("RoleName"))
	if err != nil {
		return nil, err
	}
	type found struct {
		Name string `xml:"RoleName"`
		Path string `xml:"Path"`
		ARN  string `xml:"Arn"`
		ID   string `xml:"RoleId"`
	}
	return struct {
		XMLName xml.Name `xml:"GetRoleResponse"`
		Role    found    `xml:"GetRoleResult>Role"`
	}{Role: found{Name: role.Name, Path: cmp.Or(role.Path, "/"), ARN: role.arn(a.accountID()),
		ID: "AROAFIXTURE"}}, nil
}

func (a *Account) simulatePrincipalPolicy(req *request) (any, error) {
	type result struct {
		Action   string `xml:"EvalActionName"`
		Decision string `xml:"EvalDecision"`
	}
	results := []result{}
	for _, action := range list(req.Params, "ActionNames.member") {
		results = append(results, result{Action: action,
			Decision: cmp.Or(a.Decisions[action], "allowed")})
	}
	items, next, err := page(results, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"SimulatePrincipalPolicyResponse"`
		Results   []result `xml:"SimulatePrincipalPolicyResult>EvaluationResults>member"`
		Truncated string   `xml:"SimulatePrincipalPolicyResult>IsTruncated"`
		Marker    string   `xml:"SimulatePrincipalPolicyResult>Marker,omitempty"`
	}{Results: items, Truncated: strconv.FormatBool(next != ""), Marker: next}, err
}

type iamRole struct {
	Name string `xml:"RoleName"`
	Path string `xml:"Path"`
	ARN  string `xml:"Arn"`
	ID   string `xml:"RoleId"`
}

func (a *Account) listRoles(req *request) (any, error) {
	prefix := cmp.Or(req.Params.Get("PathPrefix"), "/")
	roles := []iamRole{}
	for _, role := range a.Roles {
		path := cmp.Or(role.Path, "/")
		if strings.HasPrefix(path, prefix) {
			roles = append(roles, iamRole{Name: role.Name, Path: path,
				ARN: role.arn(a.accountID()), ID: "AROAFIXTURE"})
		}
	}
	items, next, err := page(roles, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name  `xml:"ListRolesResponse"`
		Roles     []iamRole `xml:"ListRolesResult>Roles>member"`
		Truncated string    `xml:"ListRolesResult>IsTruncated"`
		Marker    string    `xml:"ListRolesResult>Marker,omitempty"`
	}{Roles: items, Truncated: strconv.FormatBool(next != ""), Marker: next}, err
}

func (a *Account) listRoleTags(req *request) (any, error) {
	role, err := a.role(req.Params.Get("RoleName"))
	if err != nil {
		return nil, err
	}
	type tag struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	}
	tags := []tag{}
	for _, key := range sortedKeys(role.Tags) {
		tags = append(tags, tag{Key: key, Value: role.Tags[key]})
	}
	items, next, err := page(tags, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"ListRoleTagsResponse"`
		Tags      []tag    `xml:"ListRoleTagsResult>Tags>member"`
		Truncated string   `xml:"ListRoleTagsResult>IsTruncated"`
		Marker    string   `xml:"ListRoleTagsResult>Marker,omitempty"`
	}{Tags: items, Truncated: strconv.FormatBool(next != ""), Marker: next}, err
}
