package awstest

import (
	"cmp"
	"encoding/xml"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Policy is a customer managed IAM policy.
type Policy struct {
	Name string
	// Path is / when it is empty.
	Path string
	Tags map[string]string
}

func init() {
	register("iam", map[string]handler{
		"ListPolicies":         (*Account).listPolicies,
		"ListPolicyTags":       (*Account).listPolicyTags,
		"ListInstanceProfiles": (*Account).listInstanceProfiles,
	})
	register("logs", map[string]handler{"DescribeLogGroups": (*Account).describeLogGroups})
	register("ssm", map[string]handler{
		"GetParametersByPath": (*Account).getParametersByPath,
		"PutParameter":        (*Account).putParameter,
	})
	register("ecr", map[string]handler{
		"DescribeRepositories": (*Account).describeRepositories,
	})
	register("kms", map[string]handler{
		"DescribeKey": (*Account).describeKey,
		"ListAliases": (*Account).listAliases,
	})
	register("tagging", map[string]handler{"GetResources": (*Account).getResources})
}

func (p Policy) arn(account string) string {
	return "arn:aws:iam::" + account + ":policy" + cmp.Or(p.Path, "/") + p.Name
}

func (a *Account) listPolicies(req *request) (any, error) {
	type policy struct {
		Name string `xml:"PolicyName"`
		ARN  string `xml:"Arn"`
		Path string `xml:"Path"`
	}
	prefix := cmp.Or(req.Params.Get("PathPrefix"), "/")
	found := []policy{}
	for _, one := range a.Policies {
		path := cmp.Or(one.Path, "/")
		if strings.HasPrefix(path, prefix) {
			found = append(found, policy{Name: one.Name, ARN: one.arn(a.accountID()),
				Path: path})
		}
	}
	items, next, err := page(found, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"ListPoliciesResponse"`
		Policies  []policy `xml:"ListPoliciesResult>Policies>member"`
		Truncated string   `xml:"ListPoliciesResult>IsTruncated"`
		Marker    string   `xml:"ListPoliciesResult>Marker,omitempty"`
	}{Policies: items, Truncated: strconv.FormatBool(next != ""), Marker: next}, err
}

func (a *Account) listPolicyTags(req *request) (any, error) {
	arn := req.Params.Get("PolicyArn")
	index := slices.IndexFunc(a.Policies, func(p Policy) bool {
		return p.arn(a.accountID()) == arn
	})
	if index < 0 {
		return nil, &Error{Status: http.StatusNotFound, Code: "NoSuchEntity",
			Message: "Policy " + arn + " does not exist."}
	}
	type tag struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	}
	tags := []tag{}
	for _, key := range sortedKeys(a.Policies[index].Tags) {
		tags = append(tags, tag{Key: key, Value: a.Policies[index].Tags[key]})
	}
	return struct {
		XMLName   xml.Name `xml:"ListPolicyTagsResponse"`
		Tags      []tag    `xml:"ListPolicyTagsResult>Tags>member"`
		Truncated string   `xml:"ListPolicyTagsResult>IsTruncated"`
	}{Tags: tags, Truncated: "false"}, nil
}

func (a *Account) listInstanceProfiles(req *request) (any, error) {
	type profile struct {
		Name string `xml:"InstanceProfileName"`
		ARN  string `xml:"Arn"`
	}
	found := []profile{}
	for _, name := range a.InstanceProfiles {
		found = append(found, profile{Name: name,
			ARN: "arn:aws:iam::" + a.accountID() + ":instance-profile/" + name})
	}
	items, next, err := page(found, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name  `xml:"ListInstanceProfilesResponse"`
		Profiles  []profile `xml:"ListInstanceProfilesResult>InstanceProfiles>member"`
		Truncated string    `xml:"ListInstanceProfilesResult>IsTruncated"`
		Marker    string    `xml:"ListInstanceProfilesResult>Marker,omitempty"`
	}{Profiles: items, Truncated: strconv.FormatBool(next != ""), Marker: next}, err
}

// listed returns the names of a list that start with a prefix, as a page of JSON objects
// with the name under key.
func (a *Account) listed(names []string, prefix, key, token string) ([]map[string]any,
	string, error) {
	found := []map[string]any{}
	for _, name := range names {
		if strings.HasPrefix(name, prefix) {
			found = append(found, map[string]any{key: name})
		}
	}
	return page(found, token, a.pageSize())
}

func (a *Account) describeLogGroups(req *request) (any, error) {
	items, next, err := a.listed(a.LogGroups, req.str("logGroupNamePrefix"), "logGroupName",
		req.str("nextToken"))
	return map[string]any{"logGroups": items, "nextToken": optional(next)}, err
}

// getParametersByPath lists the parameters below a path; without Recursive, only those
// one level below it.
func (a *Account) getParametersByPath(req *request) (any, error) {
	path := strings.TrimSuffix(req.str("Path"), "/") + "/"
	recursive, _ := req.body["Recursive"].(bool)
	names := []string{}
	for _, name := range sortedKeys(a.Parameters) {
		rest, below := strings.CutPrefix(name, path)
		if below && (recursive || !strings.Contains(rest, "/")) {
			names = append(names, name)
		}
	}
	items, next, err := a.listed(names, "", "Name", req.str("NextToken"))
	return map[string]any{"Parameters": items, "NextToken": optional(next)}, err
}

// putParameter stores a parameter. A parameter that exists needs Overwrite.
func (a *Account) putParameter(req *request) (any, error) {
	name := req.str("Name")
	overwrite, _ := req.body["Overwrite"].(bool)
	if _, found := a.Parameters[name]; found && !overwrite {
		return nil, &Error{Code: "ParameterAlreadyExists",
			Message: "The parameter already exists."}
	}
	if a.Parameters == nil {
		a.Parameters = map[string]string{}
	}
	a.Parameters[name] = req.str("Value")
	return map[string]any{"Version": 1, "Tier": "Standard"}, nil
}

func (a *Account) describeRepositories(req *request) (any, error) {
	names := []string{}
	for name := range a.Repositories {
		names = append(names, name)
	}
	slices.Sort(names)
	items, next, err := a.listed(names, "", "repositoryName", req.str("nextToken"))
	return map[string]any{"repositories": items, "nextToken": optional(next)}, err
}

// describeKey answers the state of a key by its ARN.
func (a *Account) describeKey(req *request) (any, error) {
	arn := req.str("KeyId")
	state, found := a.Keys[arn]
	if !found {
		return nil, &Error{Code: "NotFoundException", Message: "Key '" + arn + "' does not exist"}
	}
	return map[string]any{"KeyMetadata": map[string]any{"Arn": arn, "KeyId": nameOf(arn),
		"KeyState": state}}, nil
}

func (a *Account) listAliases(req *request) (any, error) {
	items, next, err := a.listed(a.Aliases, "", "AliasName", req.str("Marker"))
	answer := map[string]any{"Aliases": items, "Truncated": next != ""}
	if next != "" {
		answer["NextMarker"] = next
	}
	return answer, err
}

// getResources answers the resources that carry the tags of the filters of a call.
func (a *Account) getResources(req *request) (any, error) {
	filters, _ := req.body["TagFilters"].([]any)
	arns := []string{}
	for arn := range a.Tagged {
		arns = append(arns, arn)
	}
	slices.Sort(arns)
	found := []any{}
	for _, arn := range arns {
		if taggedWith(a.Tagged[arn], filters) {
			found = append(found, map[string]any{"ResourceARN": arn})
		}
	}
	items, next, err := page(found, req.str("PaginationToken"), a.pageSize())
	answer := map[string]any{"ResourceTagMappingList": items}
	if next != "" {
		answer["PaginationToken"] = next
	}
	return answer, err
}

// taggedWith reports whether tags pass each tag filter of GetResources.
func taggedWith(tags map[string]string, filters []any) bool {
	for _, item := range filters {
		filter, _ := item.(map[string]any)
		key, _ := filter["Key"].(string)
		value, found := tags[key]
		values, _ := filter["Values"].([]any)
		if !found || (len(values) > 0 && !slices.Contains(values, any(value))) {
			return false
		}
	}
	return true
}
