package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/iampolicy"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

type fakePlan struct {
	planned []map[string]any
	config  []map[string]any
}

func (p *fakePlan) resource(kind, name string, index any, values map[string]any) {
	p.planned = append(p.planned, map[string]any{"type": kind, "name": name, "index": index,
		"values": values})
}

func (p *fakePlan) references(address, attribute string, refs ...string) {
	p.config = append(p.config, map[string]any{"address": address,
		"expressions": map[string]any{attribute: map[string]any{"references": refs},
			"statement": []any{}}})
}

// output is the output of tofu test -json -verbose with this plan for the run.
func (p *fakePlan) output(t *testing.T, run string) string {
	t.Helper()
	lines := []map[string]any{
		{"type": "version", "@testrun": ""},
		{"type": "test_plan", "@testrun": run, "test_plan": map[string]any{
			"planned_values": map[string]any{"root_module": map[string]any{
				"resources": p.planned}},
			"configuration": map[string]any{"root_module": map[string]any{
				"resources": p.config}},
		}},
	}
	var out strings.Builder
	for _, line := range lines {
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(data)
		out.WriteString("\n")
	}
	return out.String()
}

const denyAll = `{"Statement":[{"Sid":"No","Effect":"Deny","Action":"*","Resource":"*"}]}`

const denyOtherClusters = `{"Statement":[{"Sid":"Own","Effect":"Deny","Action":"eks:*",
	"NotResource":"arn:aws:eks:*:000000000000:cluster/clanker-e"}]}`

// agentPlan is a small plan of the module agent-identities: a planner, an applier, an
// observer with an AWS managed policy, the boundary and two scope policies.
func agentPlan() *fakePlan {
	p := &fakePlan{}
	p.resource("aws_iam_policy", "boundary", nil, map[string]any{"name": "env-boundary",
		"policy": allowEverything})
	p.resource("aws_iam_policy", "scope", "names", map[string]any{"name": "env-scope",
		"policy": denyAll})
	p.resource("aws_iam_policy", "scope", "tags", map[string]any{"name": "env-scope-tags",
		"policy": allowEverything})
	p.resource("aws_iam_policy", "scope_workload", nil, map[string]any{
		"name": "env-scope-workload", "policy": denyOtherClusters})
	p.resource("aws_iam_role", "standing", "planner", map[string]any{"name": "clanker-e-planner"})
	p.resource("aws_iam_role", "standing", "observer", map[string]any{"name": "clanker-e-observer"})
	p.resource("aws_iam_role", "gated", "applier-20-cluster",
		map[string]any{"name": "clanker-e-applier-20-cluster"})
	p.resource("aws_iam_role_policy", "planner", nil, map[string]any{"name": "plan",
		"policy": allowEverything})
	p.resource("aws_iam_role_policy", "applier", "applier-20-cluster",
		map[string]any{"name": "apply-20-cluster", "policy": allowEverything})
	for _, role := range []string{"planner", "applier-20-cluster", "observer"} {
		for _, kind := range []string{"names", "tags"} {
			p.resource("aws_iam_role_policy_attachment", "scope", role+"/"+kind,
				map[string]any{"role": "clanker-e-" + role})
		}
	}
	p.resource("aws_iam_role_policy_attachment", "observer", "ViewOnlyAccess",
		map[string]any{"role": "clanker-e-observer",
			"policy_arn": "arn:aws:iam::aws:policy/job-function/ViewOnlyAccess"})
	p.references("aws_iam_role.standing", "permissions_boundary", "aws_iam_policy.boundary.arn",
		"aws_iam_policy.boundary")
	p.references("aws_iam_role.gated", "permissions_boundary", "aws_iam_policy.boundary.arn",
		"aws_iam_policy.boundary")
	p.references("aws_iam_role_policy.planner", "role", `aws_iam_role.standing["planner"].id`,
		`aws_iam_role.standing["planner"]`, "aws_iam_role.standing")
	p.references("aws_iam_role_policy.applier", "role", "aws_iam_role.gated", "each.key")
	return p
}

func TestRenderedPoliciesGoToTheirRoles(t *testing.T) {
	rendered, err := ReadRendered(strings.NewReader(agentPlan().output(t, "policies")),
		"policies")
	if err != nil {
		t.Fatal(err)
	}
	roles := rendered.Agents
	if _, found := roles["observer"]; found {
		t.Fatal("a role with an AWS managed policy cannot be evaluated and must be left out")
	}
	for role, inline := range map[string]string{"planner": "plan",
		"applier-20-cluster": "apply-20-cluster"} {
		want := inline + ",env-scope,env-scope-tags + env-boundary"
		if got := policyNames(roles[role]); got != want {
			t.Errorf("%s has %s, want %s", role, got, want)
		}
	}
	result := evaluate(t, roles["planner"], iampolicy.NewCall("s3:GetObject", "*", nil, nil))
	if result.Decision != iampolicy.ExplicitDeny {
		t.Fatalf("the scope policy must take part: %+v", result)
	}
	if _, found := roles["node"]; found {
		t.Fatal("a role of 20-cluster must not be among the agent roles")
	}
}

// Each role of 20-cluster gets the boundary and the scope of those roles, and no policy of
// the agent roles.
func TestTheRolesOf20ClusterGetTheirScope(t *testing.T) {
	rendered, err := ReadRendered(strings.NewReader(agentPlan().output(t, "policies")),
		"policies")
	if err != nil {
		t.Fatal(err)
	}
	if len(rendered.Workload) != len(permtable.WorkloadRoles) {
		t.Fatalf("roles of 20-cluster %v, want %v", rendered.Workload, permtable.WorkloadRoles)
	}
	for _, role := range permtable.WorkloadRoles {
		if got := policyNames(rendered.Workload[role]); got != "env-scope-workload + env-boundary" {
			t.Errorf("%s has %s, want env-scope-workload + env-boundary", role, got)
		}
	}
	other := iampolicy.NewCall("eks:DescribeCluster",
		"arn:aws:eks:us-east-1:000000000000:cluster/other", nil, nil)
	if result := evaluate(t, rendered.Workload["node"], other); result.Decision !=
		iampolicy.ExplicitDeny {
		t.Fatalf("the scope of the roles of 20-cluster must take part: %+v", result)
	}
}

// policyNames lists the identity policies of a role and its boundary.
func policyNames(policies iampolicy.RolePolicies) string {
	var names []string
	for _, policy := range policies.Identity {
		names = append(names, policy.Name)
	}
	boundary := "no boundary"
	if policies.Boundary != nil {
		boundary = policies.Boundary.Name
	}
	return strings.Join(names, ",") + " + " + boundary
}

func TestRenderedPoliciesFailClosed(t *testing.T) {
	mock := agentPlan()
	mock.planned[0]["values"] = map[string]any{"name": "env-boundary"}
	noBoundary := agentPlan()
	noBoundary.config = noBoundary.config[1:]
	noWorkloadScope := agentPlan()
	noWorkloadScope.planned = slices.DeleteFunc(noWorkloadScope.planned,
		func(resource map[string]any) bool { return resource["name"] == "scope_workload" })
	unknownRole := agentPlan()
	unknownRole.resource("aws_iam_role_policy", "extra", nil, map[string]any{"name": "x",
		"policy": allowEverything})
	unknownRole.references("aws_iam_role_policy.extra", "role", `aws_iam_role.gated["nobody"]`)
	cases := map[string]string{
		"a mock provider":         mock.output(t, "policies"),
		"no boundary":             noBoundary.output(t, "policies"),
		"no scope of 20-cluster":  noWorkloadScope.output(t, "policies"),
		"a role not in plan":      unknownRole.output(t, "policies"),
		"another run":             agentPlan().output(t, "other"),
		"output that is not JSON": "plain text\n",
	}
	for name, output := range cases {
		if _, err := ReadRendered(strings.NewReader(output), "policies"); err == nil {
			t.Errorf("%s: the rendered policies must be refused", name)
		}
	}
}
