package gcppermtable

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// The bindings come from `tofu test -json -verbose` of
// platform/stacks/gcp/00-bootstrap/tests/permissions.tftest.hcl: the plan of the module
// agent-identities with a mock google provider. Every mocked service account has the same
// email, so a binding is tied to its account through the configuration: a literal key of
// google_service_account, or the for_each key of the binding.

type testMessage struct {
	Type    string    `json:"type"`
	TestRun string    `json:"@testrun"`
	Plan    *testPlan `json:"test_plan"`
}

type testPlan struct {
	PlannedValues struct {
		RootModule struct {
			Resources []plannedResource `json:"resources"`
		} `json:"root_module"`
	} `json:"planned_values"`
	Configuration struct {
		RootModule struct {
			Resources []configResource `json:"resources"`
		} `json:"root_module"`
	} `json:"configuration"`
}

type plannedResource struct {
	Address string         `json:"address"`
	Type    string         `json:"type"`
	Name    string         `json:"name"`
	Index   any            `json:"index"`
	Values  map[string]any `json:"values"`
}

type configResource struct {
	Address     string                     `json:"address"`
	Expressions map[string]json.RawMessage `json:"expressions"`
}

// Levels of a binding: the resource whose IAM policy holds it.
const (
	LevelProject        = "project"
	LevelBucket         = "bucket"
	LevelServiceAccount = "service account"
	LevelSecret         = "secret"
)

// Binding is one role binding of a principal that the module makes.
type Binding struct {
	Address string
	// Identity is the key of the service account that gets the role, such as planner or
	// node.
	Identity string
	Role     string
	Level    string
	// Target is the bucket name for a bucket, the identity of the service account for a
	// service account, the ID of the secret for a secret, and the project for the project.
	Target    string
	Condition string
}

// Rendered is what the module makes for the agent identities.
type Rendered struct {
	// Accounts are the account IDs of the service accounts by identity.
	Accounts map[string]string
	Bindings []Binding
	// CustomRoles are the permissions of each custom role, by the role name that a binding
	// names: projects/PROJECT/roles/ROLE_ID, built from the planned project and role_id (a
	// mock provider makes up the computed name and id).
	CustomRoles map[string][]string
	// Denied are the permissions, in the v1 form, that a deny rule refuses to each identity.
	Denied map[string][]string
}

// ReadRendered reads the plan of the named run from the output of `tofu test -json -verbose`.
func ReadRendered(r io.Reader, run string) (Rendered, error) {
	plan, err := findPlan(r, run)
	if err != nil {
		return Rendered{}, err
	}
	return renderedOf(plan)
}

func findPlan(r io.Reader, run string) (*testPlan, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		var message testMessage
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			return nil, fmt.Errorf("a line of the tofu test output is not JSON: %w", err)
		}
		if message.Type == "test_plan" && message.TestRun == run && message.Plan != nil {
			return message.Plan, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the tofu test output: %w", err)
	}
	return nil, fmt.Errorf("the tofu test output has no plan of the run %q: run tofu test "+
		"with -json -verbose, and check that the run did not fail", run)
}

// planIndex holds the planned resources and the configuration of a plan.
type planIndex struct {
	planned []plannedResource
	config  map[string]configResource
	// accounts are the planned service accounts by resource ("google_service_account.agent").
	accounts map[string][]plannedResource
}

func indexPlan(plan *testPlan) planIndex {
	index := planIndex{planned: plan.PlannedValues.RootModule.Resources,
		config: map[string]configResource{}, accounts: map[string][]plannedResource{}}
	for _, resource := range plan.Configuration.RootModule.Resources {
		index.config[resource.Address] = resource
	}
	for _, resource := range index.planned {
		if resource.Type == "google_service_account" {
			key := resource.Type + "." + resource.Name
			index.accounts[key] = append(index.accounts[key], resource)
		}
	}
	return index
}

// bindingTypes are the IAM resources of a principal, with the attribute that names the
// principal and the level of the binding.
var bindingTypes = map[string]struct{ members, level, target string }{
	"google_project_iam_member":         {"member", LevelProject, "project"},
	"google_project_iam_binding":        {"members", LevelProject, "project"},
	"google_storage_bucket_iam_member":  {"member", LevelBucket, "bucket"},
	"google_storage_bucket_iam_binding": {"members", LevelBucket, "bucket"},
	"google_service_account_iam_member": {"member", LevelServiceAccount, accountTarget},
	"google_service_account_iam_binding": {"members", LevelServiceAccount,
		accountTarget},
	"google_secret_manager_secret_iam_member":  {"member", LevelSecret, "secret_id"},
	"google_secret_manager_secret_iam_binding": {"members", LevelSecret, "secret_id"},
}

// accountTarget is the attribute that names the service account of a binding on it.
const accountTarget = "service_account_id"

// unsupportedIAM are IAM resources that replace a whole policy. The check cannot tell what
// they grant, so a module that uses one fails it.
var unsupportedIAM = regexp.MustCompile(`^google_.*_iam_policy$`)

func renderedOf(plan *testPlan) (Rendered, error) {
	index := indexPlan(plan)
	rendered := Rendered{Accounts: index.accountIDs(), CustomRoles: map[string][]string{},
		Denied: map[string][]string{}}
	for _, resource := range index.planned {
		var err error
		switch {
		case resource.Type == "google_project_iam_custom_role":
			err = rendered.addCustomRole(resource)
		case resource.Type == "google_iam_deny_policy":
			err = rendered.addDenyPolicy(index, resource)
		case unsupportedIAM.MatchString(resource.Type):
			err = fmt.Errorf("%s replaces a whole IAM policy, which the check cannot read",
				resource.Address)
		default:
			err = rendered.addBinding(index, resource)
		}
		if err != nil {
			return Rendered{}, err
		}
	}
	if len(rendered.Accounts) == 0 || len(rendered.Bindings) == 0 {
		return Rendered{}, fmt.Errorf("the plan has no service account or no binding: is it " +
			"the plan of the module agent-identities?")
	}
	return rendered, nil
}

// accountIDs returns the account ID of each planned service account by identity.
func (p planIndex) accountIDs() map[string]string {
	ids := map[string]string{}
	for _, instances := range p.accounts {
		for _, account := range instances {
			id, _ := account.Values["account_id"].(string)
			ids[identityKey(account)] = id
		}
	}
	return ids
}

// identityKey names a service account: its for_each key, or the resource name without one.
func identityKey(account plannedResource) string {
	if key, ok := account.Index.(string); ok {
		return key
	}
	return account.Name
}

func (r *Rendered) addCustomRole(resource plannedResource) error {
	permissions := stringList(resource.Values["permissions"])
	if len(permissions) == 0 {
		return fmt.Errorf("the custom role %s has no permissions in the plan", resource.Address)
	}
	project, _ := resource.Values["project"].(string)
	roleID, _ := resource.Values["role_id"].(string)
	if project != "" && roleID != "" {
		r.CustomRoles["projects/"+project+"/roles/"+roleID] = permissions
		return nil
	}
	for _, attribute := range []string{"name", "id"} {
		if name, ok := resource.Values[attribute].(string); ok && name != "" {
			r.CustomRoles[name] = permissions
		}
	}
	return nil
}

func (r *Rendered) addBinding(index planIndex, resource plannedResource) error {
	kind, isBinding := bindingTypes[resource.Type]
	if !isBinding {
		if strings.Contains(resource.Type, "_iam_") {
			return fmt.Errorf("%s is an IAM resource that the check does not know",
				resource.Address)
		}
		return nil
	}
	members := index.references(resource, kind.members)
	identity, err := index.accountOf(resource, members)
	if err != nil || identity == "" {
		return err
	}
	binding := Binding{Address: resource.Address, Identity: identity, Level: kind.level,
		Condition: conditionOf(resource.Values["condition"])}
	binding.Role, _ = resource.Values["role"].(string)
	if binding.Target, err = index.targetOf(resource, kind.level, kind.target); err != nil {
		return err
	}
	if binding.Role == "" || binding.Target == "" {
		return fmt.Errorf("%s has no role or no %s in the plan", resource.Address, kind.target)
	}
	r.Bindings = append(r.Bindings, binding)
	return nil
}

// targetOf returns the resource whose policy holds a binding: the identity of the service
// account for a service account, else the value of the attribute that names it.
func (p planIndex) targetOf(resource plannedResource, level, attribute string) (string,
	error) {
	if level == LevelServiceAccount {
		return p.accountOf(resource, p.references(resource, attribute))
	}
	target, _ := resource.Values[attribute].(string)
	return target, nil
}

// references returns what the expression of an attribute of a resource refers to.
func (p planIndex) references(resource plannedResource, attribute string) []string {
	address := strings.TrimSuffix(resource.Address, indexSuffix(resource))
	var expression struct {
		References []string `json:"references"`
	}
	if json.Unmarshal(p.config[address].Expressions[attribute], &expression) != nil {
		return nil
	}
	return expression.References
}

func indexSuffix(resource plannedResource) string {
	switch index := resource.Index.(type) {
	case string:
		return fmt.Sprintf("[%q]", index)
	case float64:
		return fmt.Sprintf("[%d]", int(index))
	}
	return ""
}

var accountReference = regexp.MustCompile(`^google_service_account\.([a-z0-9_]+)(\["([^"]+)"\])?`)

// accountOf returns the identity of the service account that references name. It returns ""
// when they name no service account of the module, as for a principal from a variable. A
// reference that it cannot tie to one account is an error, so that no binding is skipped.
func (p planIndex) accountOf(resource plannedResource, references []string) (string, error) {
	for _, reference := range references {
		match := accountReference.FindStringSubmatch(reference)
		if match == nil {
			continue
		}
		if match[3] != "" {
			return match[3], nil
		}
		instances := p.accounts["google_service_account."+match[1]]
		if len(instances) == 1 && instances[0].Index == nil {
			return match[1], nil
		}
		if identity := keyedIdentity(resource, instances); identity != "" {
			return identity, nil
		}
		return "", fmt.Errorf("%s refers to google_service_account.%s, and the check cannot "+
			"tell which account: give the binding a for_each key that is the account key, or "+
			"starts with it and a slash", resource.Address, match[1])
	}
	return "", nil
}

// keyedIdentity returns the account key that the for_each key of a binding is, or starts
// with before a slash, such as planner in "planner/roles/compute.viewer".
func keyedIdentity(resource plannedResource, instances []plannedResource) string {
	key, ok := resource.Index.(string)
	if !ok {
		return ""
	}
	first, _, _ := strings.Cut(key, "/")
	for _, account := range instances {
		if account.Index == key || account.Index == first {
			return identityKey(account)
		}
	}
	return ""
}

// conditionOf returns the expression of the condition block of a binding, or "".
func conditionOf(value any) string {
	blocks, _ := value.([]any)
	for _, block := range blocks {
		fields, _ := block.(map[string]any)
		if expression, ok := fields["expression"].(string); ok {
			return expression
		}
	}
	return ""
}

func asList(value any) []any {
	items, _ := value.([]any)
	return items
}

func stringList(value any) []string {
	items := asList(value)
	var list []string
	for _, item := range items {
		if text, ok := item.(string); ok {
			list = append(list, text)
		}
	}
	return list
}

// addDenyPolicy records the permissions that each rule of a deny policy refuses to the
// accounts that it names. A rule with an exception or a condition is an error: the check does
// not evaluate them.
func (r *Rendered) addDenyPolicy(index planIndex, resource plannedResource) error {
	references := index.references(resource, "rules")
	if expression, ok := index.config[resource.Address].Expressions["rules"]; ok {
		references = append(references, nestedReferences(expression)...)
	}
	identities := deniedIdentities(index, references)
	for _, deny := range denyRules(resource.Values["rules"]) {
		if len(stringList(deny["exception_principals"])) > 0 ||
			len(stringList(deny["exception_permissions"])) > 0 ||
			len(asList(deny["denial_condition"])) > 0 {
			return fmt.Errorf("%s has a deny rule with an exception or a condition, which "+
				"the check does not evaluate", resource.Address)
		}
		for _, permission := range stringList(deny["denied_permissions"]) {
			for _, identity := range identities {
				r.Denied[identity] = append(r.Denied[identity], V1Permission(permission))
			}
		}
	}
	return nil
}

// denyRules returns the deny_rule blocks of the rules of a deny policy.
func denyRules(rules any) []map[string]any {
	var found []map[string]any
	for _, rule := range asList(rules) {
		fields, _ := rule.(map[string]any)
		for _, deny := range asList(fields["deny_rule"]) {
			if denyFields, ok := deny.(map[string]any); ok {
				found = append(found, denyFields)
			}
		}
	}
	return found
}

// nestedReferences collects the references of the expressions inside a block.
func nestedReferences(raw json.RawMessage) []string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	var found []string
	var walk func(any)
	walk = func(node any) {
		switch typed := node.(type) {
		case map[string]any:
			for key, child := range typed {
				if key == "references" {
					found = append(found, stringList(child)...)
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	walk(value)
	return found
}

// deniedIdentities returns the identities of the accounts that the references of a deny
// policy name: every instance of a resource that it names as a whole.
func deniedIdentities(index planIndex, references []string) []string {
	var identities []string
	for _, reference := range references {
		match := accountReference.FindStringSubmatch(reference)
		if match == nil {
			continue
		}
		if match[3] != "" {
			identities = append(identities, match[3])
			continue
		}
		for _, account := range index.accounts["google_service_account."+match[1]] {
			identities = append(identities, identityKey(account))
		}
	}
	slices.Sort(identities)
	return slices.Compact(identities)
}

// V1Permission turns a permission of a deny policy, service.googleapis.com/resource.verb,
// into the v1 form service.resource.verb. Cloud Resource Manager is the one service whose
// v1 prefix differs from its host: resourcemanager.
func V1Permission(v2 string) string {
	host, rest, found := strings.Cut(v2, ".googleapis.com/")
	if !found {
		return v2
	}
	if host == "cloudresourcemanager" {
		host = "resourcemanager"
	}
	return host + "." + rest
}
