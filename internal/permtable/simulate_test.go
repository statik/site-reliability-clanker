package permtable_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
)

const liveTable = `
entries:
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_node_group
    phases: [create]
    actions: [iam:GetRole, iam:ListAttachedRolePolicies]
    arn: "arn:{partition}:iam::{account}:role/aws-service-role/eks-nodegroup.amazonaws.com/X"
    context:
      aws:ViaAWSService: ["true"]
    source: [test]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_iam_role
    phases: [create]
    actions: [iam:CreateRole]
    arn: "arn:{partition}:iam::{account}:role/aws-service-role/eks-nodegroup.amazonaws.com/X"
    context:
      aws:RequestTag/clanker_env: ["{env}"]
      aws:TagKeys: [clanker_env]
    source: [test]
  - layer: 40-platform
    roles: [planner]
    resource: data.aws_secretsmanager_secret_version
    phases: [data]
    actions: [kms:Decrypt]
    arn: "arn:{partition}:kms:{region}:{account}:key/*"
    expect: resource-policy
    source: [test]
`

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

func tableRequests(t *testing.T, text string) (permtable.Table, []permtable.Request) {
	t.Helper()
	table, err := permtable.Parse([]byte(text), "test")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	return table, requests
}

func simulate(client permtable.IAM, table permtable.Table,
	requests []permtable.Request) []permtable.LiveVerdict {
	simulation := permtable.Simulator{IAM: client,
		RoleARN: func(role string) string { return permtable.RoleARN(testVars, role) }}
	return simulation.Run(context.Background(), table, requests)
}

func TestSimulationBatchesAndPages(t *testing.T) {
	table, requests := tableRequests(t, liveTable)
	client := &permtabletest.IAM{Decide: func(_, action, _ string) types.EvaluationResult {
		return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
	}}
	simulate(client, table, requests)
	// GetRole and ListAttachedRolePolicies share a batch, answered in two pages. CreateRole
	// has the same resource but another context, and kms:Decrypt another role.
	var got []string
	for _, call := range client.Calls() {
		got = append(got, fmt.Sprintf("%s %v %s", aws.ToString(call.PolicySourceArn),
			call.ActionNames, aws.ToString(call.Marker)))
	}
	applier := "arn:aws:iam::000000000000:role/clanker/clanker-test-env-applier-20-cluster"
	want := []string{
		applier + " [iam:GetRole iam:ListAttachedRolePolicies] ",
		applier + " [iam:GetRole iam:ListAttachedRolePolicies] m",
		applier + " [iam:CreateRole] ",
		"arn:aws:iam::000000000000:role/clanker/clanker-test-env-planner [kms:Decrypt] ",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var kinds []string
	for _, entry := range client.Calls()[2].ContextEntries {
		kinds = append(kinds, aws.ToString(entry.ContextKeyName)+"="+
			string(entry.ContextKeyType))
	}
	wantKinds := "aws:RequestTag/clanker_env=string aws:TagKeys=stringList " +
		"aws:ViaAWSService=boolean"
	if strings.Join(kinds, " ") != wantKinds {
		t.Fatalf("context entries %v, want %s", kinds, wantKinds)
	}
}

// outcomeOf simulates the one call of a table with an entry that has the line extra, and
// returns its outcome for the result.
func outcomeOf(t *testing.T, extra string, result types.EvaluationResult) permtable.Outcome {
	t.Helper()
	text := strings.Replace(clusterTable, "    source:", extra+"\n    source:", 1)
	table, requests := tableRequests(t, text)
	client := &permtabletest.IAM{Decide: func(string, string, string) types.EvaluationResult {
		return result
	}}
	return simulate(client, table, requests)[0].Outcome
}

func TestAResourcePolicyEntryFailsOnAnExplicitDenyOrTheBoundary(t *testing.T) {
	const expect = "    expect: resource-policy"
	unreported := permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	unreported.PermissionsBoundaryDecisionDetail = nil
	org := permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	org.OrganizationsDecisionDetail = &types.OrganizationsDecisionDetail{}
	cases := map[string]struct {
		result types.EvaluationResult
		want   permtable.Outcome
	}{
		"no allow, boundary allows": {permtabletest.Result(
			types.PolicyEvaluationDecisionTypeImplicitDeny, true), permtable.Pass},
		"boundary refuses": {permtabletest.Result(
			types.PolicyEvaluationDecisionTypeImplicitDeny, false), permtable.Fail},
		"explicit deny": {permtabletest.Result(
			types.PolicyEvaluationDecisionTypeExplicitDeny, true), permtable.Fail},
		"boundary not reported":    {unreported, permtable.Fail},
		"the organization refuses": {org, permtable.Fail},
	}
	for name, c := range cases {
		if got := outcomeOf(t, expect, c.result); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestAGapIsKnownWhileRefusedAndStaleWhenAllowed(t *testing.T) {
	const gap = "    gap: \"#1\""
	allowed := permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
	if got := outcomeOf(t, gap, allowed); got != permtable.StaleGap {
		t.Errorf("an allowed gap is %s, want stale", got)
	}
	refused := permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	if got := outcomeOf(t, gap, refused); got != permtable.KnownGap {
		t.Errorf("a refused gap is %s, want known", got)
	}
}

func TestTheSimulatorGetsTheSimulatedFormOfTheCall(t *testing.T) {
	table, requests := tableRequests(t, clusterTable)
	client := &permtabletest.IAM{Decide: func(_, action, _ string) types.EvaluationResult {
		return permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	}}
	simulate(client, table, requests)
	if len(client.Calls()) != 1 {
		t.Fatalf("%d simulations, want 1", len(client.Calls()))
	}
	call := client.Calls()[0]
	want := []types.PolicyIdentifier{&types.PolicyIdentifierMemberPolicyArn{
		Value: "arn:aws:iam::000000000000:policy/scope"}}
	if !reflect.DeepEqual(call.ResourceArns, []string{"*"}) ||
		!reflect.DeepEqual(call.PolicyExclusionList, want) {
		t.Fatalf("resources %v, left out %v; want * without the scope policy",
			call.ResourceArns, call.PolicyExclusionList)
	}
}

func TestExtraContextJoinsEachRequestThatLacksTheKey(t *testing.T) {
	requests := []permtable.Request{
		{Context: map[string][]string{"aws:RequestedRegion": {"eu-west-1"}}},
		{Context: map[string][]string{"aws:ViaAWSService": {"false"}}},
		{Context: map[string][]string{}, Absent: []string{"aws:RequestedRegion"}},
	}
	shared := requests[1].Context
	requests = permtable.AddContext(requests,
		map[string]string{"aws:RequestedRegion": "us-east-1"})
	var got []string
	for _, request := range requests {
		got = append(got, strings.Join(request.Context["aws:RequestedRegion"], ","))
	}
	if strings.Join(got, "|") != "eu-west-1|us-east-1|" {
		t.Fatalf("regions %v", got)
	}
	if _, changed := shared["aws:RequestedRegion"]; changed {
		t.Fatal("the context of the table entry must not change")
	}
}
