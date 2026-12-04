package main

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/statik/site-reliability-clanker/internal/iampolicy"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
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

func TestTheReportSaysWhatTheSimulatorGot(t *testing.T) {
	table, requests := tableRequests(t, clusterTable)
	client := &permtabletest.IAM{Decide: func(_, action, _ string) types.EvaluationResult {
		return permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	}}
	verdicts := simulate(client, table, requests)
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
	table, requests := tableRequests(t, clusterTable)
	client := &permtabletest.IAM{Decide: func(_, action, _ string) types.EvaluationResult {
		return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
	}}
	var report strings.Builder
	failures := WriteLiveReport(&report, table,
		simulate(client, table, requests))
	want := "note  eks:CreateCluster on arn:aws:eks:us-east-1:000000000000:cluster/mine: " +
		"allowed; the simulator got the resource *"
	if failures != 0 || !strings.Contains(report.String(), want) {
		t.Fatalf("%d failures, report:\n%s", failures, report.String())
	}
}

// clusterRole allows eks:* on allowed; its scope policy refuses eks:Create* on every
// resource but the cluster, "*" too.
func clusterRole(t *testing.T, allowed string) iampolicy.RolePolicies {
	t.Helper()
	inline := mustPolicy(t, "apply", `{"Statement":{"Sid":"Cluster","Effect":"Allow",
		"Action":"eks:*","Resource":"`+allowed+`"}}`)
	scope := mustPolicy(t, "scope", `{"Statement":{"Sid":"OnlyThisCluster","Effect":"Deny",
		"Action":"eks:Create*","NotResource":"arn:aws:eks:*:000000000000:cluster/mine"}}`)
	return iampolicy.RolePolicies{Identity: []iampolicy.Policy{inline, scope}}
}

func checkCluster(t *testing.T, text string, role iampolicy.RolePolicies) Verdict {
	t.Helper()
	table, requests := tableRequests(t, text)
	verdicts, err := CheckOffline(table, requests, RenderedRoles{"applier-20-cluster": role})
	if err != nil {
		t.Fatal(err)
	}
	return verdicts[0]
}

func TestTheOfflineCheckAcceptsASimulatedFormThatStandsForTheCall(t *testing.T) {
	verdict := checkCluster(t, clusterTable, clusterRole(t, "*"))
	if verdict.Outcome != permtable.Pass || verdict.Simulation != "" {
		t.Fatalf("outcome %s, simulation %q; want a pass", verdict.Outcome, verdict.Simulation)
	}
}

func TestTheOfflineCheckRefusesASimulatedFormThatDoesNotStandForTheCall(t *testing.T) {
	cluster := "arn:aws:eks:us-east-1:000000000000:cluster/mine"
	cases := map[string]struct {
		text string
		role iampolicy.RolePolicies
		want string
	}{
		"a policy that the role lacks": {strings.Replace(clusterTable, "policy/scope",
			"policy/other", 1), clusterRole(t, "*"), "the role has no policy of"},
		"a left-out policy that refuses nothing": {strings.Replace(clusterTable, `arn: "*"`,
			`arn: "`+cluster+`"`, 1), clusterRole(t, "*"), "are not what alone refuses"},
		"a refusal of a policy that the simulation keeps": {clusterTable,
			iampolicy.RolePolicies{Identity: append(clusterRole(t, "*").Identity, mustPolicy(t, "deny",
				`{"Statement":{"Effect":"Deny","Action":"eks:CreateCluster","Resource":"?"}}`))},
			"are not what alone refuses"},
		// The Allow names only the cluster ARN: without the scope policy, the simulator
		// would refuse "*" although AWS allows the call.
		"an allowing statement that does not match the simulated resource": {clusterTable,
			clusterRole(t, cluster), "the simulated form gives implicit deny"},
	}
	for name, c := range cases {
		verdict := checkCluster(t, c.text, c.role)
		if verdict.Outcome != permtable.Fail || !strings.Contains(verdict.Simulation, c.want) {
			t.Errorf("%s: outcome %s, simulation %q; want a failure with %q", name,
				verdict.Outcome, verdict.Simulation, c.want)
		}
	}
}
