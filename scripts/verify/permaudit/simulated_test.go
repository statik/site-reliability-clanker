package main

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// clusterTable has the create of the cluster as AWS authorizes it (on the cluster ARN) and
// the form that the simulator takes ("*" without the scope policy).
const clusterTable = `
entries:
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [create]
    actions: [eks:CreateCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/mine"
    simulate:
      arn: "*"
      without: ["arn:{partition}:iam::{account}:policy/scope"]
    source: [test]
`

func clusterRequests(t *testing.T, text string) (Table, []Request) {
	t.Helper()
	table, err := LoadTable(writeTable(t, text))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	return table, requests
}

func TestTheSimulatorGetsTheSimulatedFormOfTheCall(t *testing.T) {
	table, requests := clusterRequests(t, clusterTable)
	client := &fakeIAM{decide: func(role, action, resource string) types.EvaluationResult {
		return denied(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	}}
	verdicts := Simulate(context.Background(), client, testVars, table, requests)
	if len(client.calls) != 1 {
		t.Fatalf("%d simulations, want 1", len(client.calls))
	}
	call := client.calls[0]
	want := []types.PolicyIdentifier{&types.PolicyIdentifierMemberPolicyArn{
		Value: "arn:aws:iam::000000000000:policy/scope"}}
	if !reflect.DeepEqual(call.ResourceArns, []string{"*"}) ||
		!reflect.DeepEqual(call.PolicyExclusionList, want) {
		t.Fatalf("resources %v, left out %v; want * without the scope policy",
			call.ResourceArns, call.PolicyExclusionList)
	}
	var report strings.Builder
	WriteLiveReport(&report, table, verdicts)
	for _, line := range []string{
		"FAIL  eks:CreateCluster on arn:aws:eks:us-east-1:000000000000:cluster/mine",
		"the simulator got the resource * without the policies " +
			"arn:aws:iam::000000000000:policy/scope (simulate of the entry)",
	} {
		if !strings.Contains(report.String(), line) {
			t.Errorf("the report lacks %q:\n%s", line, report.String())
		}
	}
}

func TestAnAllowedSimulatedCallIsANote(t *testing.T) {
	table, requests := clusterRequests(t, clusterTable)
	client := &fakeIAM{decide: func(role, action, resource string) types.EvaluationResult {
		return denied(types.PolicyEvaluationDecisionTypeAllowed, true)
	}}
	var report strings.Builder
	failures := WriteLiveReport(&report, table,
		Simulate(context.Background(), client, testVars, table, requests))
	want := "note  eks:CreateCluster on arn:aws:eks:us-east-1:000000000000:cluster/mine: " +
		"allowed; the simulator got the resource *"
	if failures != 0 || !strings.Contains(report.String(), want) {
		t.Fatalf("%d failures, report:\n%s", failures, report.String())
	}
}

// clusterRole allows eks:* on allowed; its scope policy refuses eks:Create* on every
// resource but the cluster, "*" too.
func clusterRole(t *testing.T, allowed string) RolePolicies {
	t.Helper()
	inline := mustPolicy(t, "apply", `{"Statement":{"Sid":"Cluster","Effect":"Allow",
		"Action":"eks:*","Resource":"`+allowed+`"}}`)
	return RolePolicies{Identity: []Policy{inline, testRole(t).Identity[1]}}
}

func checkCluster(t *testing.T, text string, role RolePolicies) Verdict {
	t.Helper()
	table, requests := clusterRequests(t, text)
	verdicts, err := CheckOffline(table, requests, RenderedRoles{"applier-20-cluster": role})
	if err != nil {
		t.Fatal(err)
	}
	return verdicts[0]
}

func TestTheOfflineCheckAcceptsASimulatedFormThatStandsForTheCall(t *testing.T) {
	verdict := checkCluster(t, clusterTable, clusterRole(t, "*"))
	if verdict.Outcome != Pass || verdict.Simulation != "" {
		t.Fatalf("outcome %s, simulation %q; want a pass", verdict.Outcome, verdict.Simulation)
	}
}

func TestTheOfflineCheckRefusesASimulatedFormThatDoesNotStandForTheCall(t *testing.T) {
	cluster := "arn:aws:eks:us-east-1:000000000000:cluster/mine"
	cases := map[string]struct {
		text string
		role RolePolicies
		want string
	}{
		"a policy that the role lacks": {strings.Replace(clusterTable, "policy/scope",
			"policy/other", 1), clusterRole(t, "*"), "the role has no policy of"},
		"a left-out policy that refuses nothing": {strings.Replace(clusterTable, `arn: "*"`,
			`arn: "`+cluster+`"`, 1), clusterRole(t, "*"), "are not what alone refuses"},
		"a refusal of a policy that the simulation keeps": {clusterTable,
			RolePolicies{Identity: append(clusterRole(t, "*").Identity, mustPolicy(t, "deny",
				`{"Statement":{"Effect":"Deny","Action":"eks:CreateCluster","Resource":"?"}}`))},
			"are not what alone refuses"},
		// The Allow names only the cluster ARN: without the scope policy, the simulator
		// would refuse "*" although AWS allows the call.
		"an allowing statement that does not match the simulated resource": {clusterTable,
			clusterRole(t, cluster), "the simulated form gives implicit deny"},
	}
	for name, c := range cases {
		verdict := checkCluster(t, c.text, c.role)
		if verdict.Outcome != Fail || !strings.Contains(verdict.Simulation, c.want) {
			t.Errorf("%s: outcome %s, simulation %q; want a failure with %q", name,
				verdict.Outcome, verdict.Simulation, c.want)
		}
	}
}

// The table of the repository gives the create of the cluster the cluster ARN, which the
// scope policy of the environment allows, and the simulated form "*" without that policy.
func TestTheTableCreatesTheClusterOnItsARN(t *testing.T) {
	table, err := LoadTable(filepath.Join("..", "..", "..", defaultTable))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range requests {
		if request.Action != "eks:CreateCluster" {
			continue
		}
		want := &SimulatedCall{Resource: "*",
			Without: []string{"arn:aws:iam::000000000000:policy/clanker-test-env-scope"}}
		if request.Resource != "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env" ||
			!reflect.DeepEqual(request.Simulated, want) {
			t.Errorf("eks:CreateCluster on %s, simulated %+v", request.Resource,
				request.Simulated)
		}
		return
	}
	t.Fatal("the table has no eks:CreateCluster")
}
