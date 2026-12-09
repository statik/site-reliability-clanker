package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/iampolicy"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// The policies come from `tofu test -json -verbose` of
// platform/stacks/aws/00-bootstrap/tests/permissions.tftest.hcl: the plan of the module
// agent-identities with the real AWS provider, which renders each policy document as AWS gets
// it. The verbose output has the planned values and the configuration of each run.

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
	Type   string         `json:"type"`
	Name   string         `json:"name"`
	Index  any            `json:"index"`
	Values map[string]any `json:"values"`
}

type configResource struct {
	Address string `json:"address"`
	// Expressions holds an object for an attribute and a list for a nested block.
	Expressions map[string]json.RawMessage `json:"expressions"`
}

// RenderedRoles are the policies of each role, by the key of the role: the key in the module
// for an agent role (planner, applier-20-cluster, ...), the end of the name for a role of
// 20-cluster (node, ...).
type RenderedRoles map[string]iampolicy.RolePolicies

// Rendered are the policies of the plan for the agent roles and for the roles of 20-cluster.
type Rendered struct {
	Agents RenderedRoles
	// Workload holds the policies of 00-bootstrap that each role of 20-cluster has: the
	// boundary and clanker-<env>-scope-workload, which 20-cluster attaches. Their AWS managed
	// policies are not in the plan.
	Workload RenderedRoles
}

// ReadRendered reads the plan of the named run from the output of `tofu test -json -verbose`.
func ReadRendered(r io.Reader, run string) (Rendered, error) {
	plan, err := findPlan(r, run)
	if err != nil {
		return Rendered{}, err
	}
	agents, err := rolesOf(plan)
	if err != nil {
		return Rendered{}, err
	}
	workload, err := workloadRolesOf(indexPlan(plan))
	if err != nil {
		return Rendered{}, err
	}
	return Rendered{Agents: agents, Workload: workload}, nil
}

// workloadRolesOf gives each role of 20-cluster the boundary and the scope of those roles.
func workloadRolesOf(index planIndex) (RenderedRoles, error) {
	boundary, err := singlePolicy(index, "aws_iam_policy.boundary")
	if err != nil {
		return nil, err
	}
	scope, err := singlePolicy(index, "aws_iam_policy.scope_workload")
	if err != nil {
		return nil, err
	}
	roles := RenderedRoles{}
	for _, role := range permtable.WorkloadRoles {
		roles[role] = iampolicy.RolePolicies{Identity: []iampolicy.Policy{scope},
			Boundary: &boundary}
	}
	return roles, nil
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

// planIndex holds the planned resources and their configuration by address.
type planIndex struct {
	planned map[string][]plannedResource
	config  map[string]configResource
}

func indexPlan(plan *testPlan) planIndex {
	index := planIndex{planned: map[string][]plannedResource{}, config: map[string]configResource{}}
	for _, resource := range plan.PlannedValues.RootModule.Resources {
		key := resource.Type + "." + resource.Name
		index.planned[key] = append(index.planned[key], resource)
	}
	for _, resource := range plan.Configuration.RootModule.Resources {
		index.config[resource.Address] = resource
	}
	return index
}

// references returns what the expression of an attribute refers to, or nothing when the
// attribute is a literal or a block.
func (p planIndex) references(address, attribute string) []string {
	var expression struct {
		References []string `json:"references"`
	}
	if json.Unmarshal(p.config[address].Expressions[attribute], &expression) != nil {
		return nil
	}
	return expression.References
}

func rolesOf(plan *testPlan) (RenderedRoles, error) {
	index := indexPlan(plan)
	boundary, err := singlePolicy(index, "aws_iam_policy.boundary")
	if err != nil {
		return nil, err
	}
	names, err := roleNames(index)
	if err != nil {
		return nil, err
	}
	roles := RenderedRoles{}
	for _, role := range names {
		roles[role] = iampolicy.RolePolicies{Boundary: &boundary}
	}
	if err := addInlinePolicies(index, roles); err != nil {
		return nil, err
	}
	if err := addAttachedPolicies(index, roles, names); err != nil {
		return nil, err
	}
	return roles, nil
}

// roleNames maps the name of each role (clanker-test-env-planner) to its key in the module
// (planner). Each role must have the boundary.
func roleNames(index planIndex) (map[string]string, error) {
	names := map[string]string{}
	for _, address := range []string{"aws_iam_role.standing", "aws_iam_role.gated"} {
		if !slices.Contains(index.references(address, "permissions_boundary"),
			"aws_iam_policy.boundary") {
			return nil, fmt.Errorf("%s does not take aws_iam_policy.boundary as its "+
				"permission boundary", address)
		}
		for _, role := range index.planned[address] {
			key, isString := role.Index.(string)
			name, hasName := role.Values["name"].(string)
			if !isString || !hasName {
				return nil, fmt.Errorf("%s has an instance without a key or a name", address)
			}
			names[name] = key
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the plan has no agent role")
	}
	return names, nil
}

func singlePolicy(index planIndex, address string) (iampolicy.Policy, error) {
	instances := index.planned[address]
	if len(instances) != 1 {
		return iampolicy.Policy{}, fmt.Errorf("the plan has %d instances of %s, not 1", len(instances),
			address)
	}
	return policyOf(address, instances[0])
}

func policyOf(address string, resource plannedResource) (iampolicy.Policy, error) {
	text, isString := resource.Values["policy"].(string)
	if !isString || text == "" {
		return iampolicy.Policy{}, fmt.Errorf("%s has no rendered policy: the run must use the real AWS "+
			"provider, not a mock", address)
	}
	name, _ := resource.Values["name"].(string)
	if name == "" {
		name = address
	}
	return iampolicy.ParsePolicy(name, text)
}

var roleReference = regexp.MustCompile(`^aws_iam_role\.[a-z_]+\["([^"]+)"\]$`)

// addInlinePolicies adds each aws_iam_role_policy to its role. The role comes from the
// configuration: a reference to aws_iam_role.<group>["<key>"], or each.key of a for_each.
func addInlinePolicies(index planIndex, roles RenderedRoles) error {
	for _, address := range slices.Sorted(maps.Keys(index.planned)) {
		if !strings.HasPrefix(address, "aws_iam_role_policy.") {
			continue
		}
		references := index.references(address, "role")
		for _, instance := range index.planned[address] {
			role, err := inlineRole(address, references, instance)
			if err != nil {
				return err
			}
			if err := roles.add(role, address, instance); err != nil {
				return err
			}
		}
	}
	return nil
}

func inlineRole(address string, references []string, instance plannedResource) (string, error) {
	for _, reference := range references {
		if match := roleReference.FindStringSubmatch(reference); match != nil {
			return match[1], nil
		}
	}
	key, isString := instance.Index.(string)
	if slices.Contains(references, "each.key") && isString {
		return key, nil
	}
	return "", fmt.Errorf("cannot tell the role of %s from its configuration", address)
}

func (roles RenderedRoles) add(role, address string, resource plannedResource) error {
	policies, found := roles[role]
	if !found {
		return fmt.Errorf("%s names the role %s, which the plan does not have", address, role)
	}
	policy, err := policyOf(address, resource)
	if err != nil {
		return err
	}
	policies.Identity = append(policies.Identity, policy)
	roles[role] = policies
	return nil
}

// addAttachedPolicies adds the scope policies that aws_iam_role_policy_attachment.scope
// attaches: its key is <role>/<kind> and the policy is aws_iam_policy.scope[<kind>]. Other
// attachments name AWS managed policies, which the plan cannot render; a role with one is
// left out, so that the check refuses an entry of that role.
func addAttachedPolicies(index planIndex, roles RenderedRoles, names map[string]string) error {
	scopes := map[string]plannedResource{}
	for _, policy := range index.planned["aws_iam_policy.scope"] {
		if kind, isString := policy.Index.(string); isString {
			scopes[kind] = policy
		}
	}
	for _, address := range slices.Sorted(maps.Keys(index.planned)) {
		if !strings.HasPrefix(address, "aws_iam_role_policy_attachment.") {
			continue
		}
		for _, instance := range index.planned[address] {
			if err := roles.attach(address, instance, scopes, names); err != nil {
				return err
			}
		}
	}
	return nil
}

// attach adds one attachment to its role. The attachment names the role by its name, which
// names maps to the key of the role.
func (roles RenderedRoles) attach(address string, instance plannedResource,
	scopes map[string]plannedResource, names map[string]string) error {
	roleName, _ := instance.Values["role"].(string)
	role, known := names[roleName]
	if !known {
		return fmt.Errorf("%s attaches a policy to %q, which is not an agent role of the plan",
			address, roleName)
	}
	key, _ := instance.Index.(string)
	_, kind, found := strings.Cut(key, "/")
	if address != "aws_iam_role_policy_attachment.scope" || !found {
		delete(roles, role)
		return nil
	}
	policy, known := scopes[kind]
	if !known {
		return fmt.Errorf("%s[%q] attaches the scope policy %q, which the plan does not have",
			address, key, kind)
	}
	if _, present := roles[role]; !present {
		return nil
	}
	return roles.add(role, address, policy)
}
