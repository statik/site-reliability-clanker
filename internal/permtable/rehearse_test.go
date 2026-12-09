package permtable_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"

	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
)

// planTable has the state of 20-cluster, the create of a cluster, its read, an add-on
// whose create EKS authorizes on a path ARN, a planner read and an entry of another layer.
const planTable = `
entries:
  - layer: 20-cluster
    roles: [planner, applier]
    resource: s3 backend
    phases: [state]
    actions: [s3:ListBucket]
    arn: "arn:{partition}:s3:::clanker-{env}-state-{account}"
    source: [test]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [create]
    actions: [eks:CreateCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    simulate:
      arn: "*"
      without: ["arn:{partition}:iam::{account}:policy/clanker-{env}-scope"]
    context:
      aws:RequestTag/clanker_env: ["{env}"]
      aws:TagKeys: [clanker_env]
    source: [test]
  - layer: 20-cluster
    roles: [planner, applier]
    resource: aws_eks_cluster
    phases: [read]
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [test]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [delete]
    actions: [eks:DeleteCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [test]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_addon
    phases: [create]
    actions: [eks:CreateAddon]
    arn: "arn:{partition}:eks:{region}:{account}:/createaddon"
    simulate:
      arn: "*"
      without: ["arn:{partition}:iam::{account}:policy/clanker-{env}-scope"]
    context:
      aws:RequestTag/clanker_env: ["{env}"]
      aws:TagKeys: [clanker_env]
    source: [test]
  - layer: 20-cluster
    roles: [planner]
    resource: aws_eks_node_group
    phases: [read]
    actions: [eks:DescribeNodegroup]
    arn: "arn:{partition}:eks:{region}:{account}:nodegroup/clanker-{env}/*"
    source: [test]
  - layer: 30-data
    roles: [applier]
    resource: aws_eks_cluster
    phases: [create]
    actions: [rds:CreateDBInstance]
    arn: "*"
    source: [test]
`

func parsePlanTable(t *testing.T) permtable.Table {
	t.Helper()
	table, err := permtable.Parse([]byte(planTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func actionsOf(table permtable.Table) []string {
	var actions []string
	for _, entry := range table.Entries {
		actions = append(actions, entry.Actions...)
	}
	return actions
}

func TestAnApplyNeedsTheStateAndThePhasesOfEachAction(t *testing.T) {
	table := parsePlanTable(t)
	cases := map[string]struct {
		changes []permtable.Change
		want    []string
	}{
		"create": {[]permtable.Change{{Type: "aws_eks_cluster", Action: "create"}},
			[]string{"s3:ListBucket", "eks:CreateCluster", "eks:DescribeCluster"}},
		"update": {[]permtable.Change{{Type: "aws_eks_cluster", Action: "update"}},
			[]string{"s3:ListBucket", "eks:DescribeCluster"}},
		"destroy": {[]permtable.Change{{Type: "aws_eks_cluster", Action: "destroy"}},
			[]string{"s3:ListBucket", "eks:DeleteCluster"}},
		"replace": {[]permtable.Change{{Type: "aws_eks_cluster", Action: "replace"}},
			[]string{"s3:ListBucket", "eks:CreateCluster", "eks:DescribeCluster",
				"eks:DeleteCluster"}},
		"only outputs": {nil, []string{"s3:ListBucket"}},
	}
	for name, c := range cases {
		entries, _ := table.ApplyEntries("20-cluster", c.changes)
		if got := actionsOf(entries); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: actions %v, want %v", name, got, c.want)
		}
	}
}

func TestAResourceTypeWithoutAnEntryOfTheApplierIsUnchecked(t *testing.T) {
	table := parsePlanTable(t)
	_, unchecked := table.ApplyEntries("20-cluster", []permtable.Change{
		{Type: "aws_eks_node_group", Action: "create"},
		{Type: "aws_eks_node_group", Action: "update"},
		{Type: "aws_eks_cluster", Action: "update"},
		{Type: "kubernetes_namespace", Action: "create"},
		{Type: "aws_eks_cluster", Action: "destroy"}})
	if !reflect.DeepEqual(unchecked, []string{"aws_eks_node_group"}) {
		t.Fatalf("unchecked %v; want the node group, which only the planner reads", unchecked)
	}
}

// rehearser rehearses with the fake simulator for the roles of testVars and records the
// pauses.
func rehearser(client permtable.IAM, pauses *[]time.Duration) permtable.Rehearser {
	return permtable.Rehearser{Vars: testVars,
		RequiredTags: map[string]string{"cost-center": "test-cost"},
		Context:      map[string]string{"aws:RequestedRegion": "us-east-1"},
		Simulator: permtable.Simulator{IAM: client,
			RoleARN: func(role string) string { return "arn:aws:iam::000000000000:role/" + role },
			Pause: func(_ context.Context, wait time.Duration) error {
				*pauses = append(*pauses, wait)
				return nil
			}}}
}

var createCluster = []permtable.Change{{Type: "aws_eks_cluster", Action: "create"},
	{Type: "aws_eks_addon", Action: "create"}}

func TestTheRehearsalSimulatesTheCallsOfTheApplierAndNamesARefusal(t *testing.T) {
	client := &permtabletest.IAM{Policies: theScope,
		Decide: func(_, action, _ string) types.EvaluationResult {
			if action == "eks:DescribeCluster" {
				return permtabletest.Result(types.PolicyEvaluationDecisionTypeExplicitDeny, true,
					"clanker-test-env-scope")
			}
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
		}}
	var pauses []time.Duration
	rehearsal := rehearser(client, &pauses).Rehearse(context.Background(),
		parsePlanTable(t), "20-cluster", createCluster)
	if rehearsal.Role != "applier-20-cluster" || rehearsal.Calls != 4 ||
		rehearsal.Error != "" {
		t.Fatalf("rehearsal %+v; want 4 calls of the applier", rehearsal)
	}
	want := "This apply would be refused: eks:DescribeCluster on " +
		"arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env by the statement at " +
		"line 1, column 10 of the policy clanker-test-env-scope (user)"
	if len(rehearsal.Refusals) != 1 || rehearsal.Refusals[0].Text != want {
		t.Fatalf("refusals %+v, want %q", rehearsal.Refusals, want)
	}
	for _, call := range client.Calls() {
		wantApplierCall(t, call)
	}
}

// wantApplierCall checks that a simulation is for the applier of 20-cluster, with the
// region, and with the required tag on the create of the cluster.
func wantApplierCall(t *testing.T, call *iam.SimulatePrincipalPolicyInput) {
	t.Helper()
	role := aws.ToString(call.PolicySourceArn)
	if role != "arn:aws:iam::000000000000:role/applier-20-cluster" {
		t.Errorf("a simulation for %s; the rehearsal is for the applier only", role)
	}
	if !hasContext(call, "aws:RequestedRegion", "us-east-1") {
		t.Errorf("%v lacks aws:RequestedRegion", call.ActionNames)
	}
	if has(call.ActionNames, "eks:CreateCluster") &&
		!hasContext(call, "aws:RequestTag/cost-center", "test-cost") {
		t.Error("the create of the cluster lacks the required tag")
	}
}

func has(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func hasContext(call *iam.SimulatePrincipalPolicyInput, key, value string) bool {
	for _, entry := range call.ContextEntries {
		if aws.ToString(entry.ContextKeyName) == key &&
			reflect.DeepEqual(entry.ContextKeyValues, []string{value}) {
			return true
		}
	}
	return false
}

// EKS authorizes CreateAddon on a path ARN that the simulator does not take (#300). The
// simulator gets "*" without the scope policy, so a scope that refuses every resource but
// the cluster does not give a false refusal.
func TestACallThatTheSimulatorMisModelsGetsTheFormOfTheTable(t *testing.T) {
	client := &permtabletest.IAM{Policies: theScope,
		Decide: func(_, action, resource string) types.EvaluationResult {
			if strings.HasPrefix(resource, "arn:aws:eks:") && strings.Contains(resource, ":/") {
				return permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
			}
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
		}}
	var pauses []time.Duration
	rehearsal := rehearser(client, &pauses).Rehearse(context.Background(),
		parsePlanTable(t), "20-cluster", createCluster)
	if len(rehearsal.Refusals) != 0 {
		t.Fatalf("refusals %+v; the add-on call must be simulated on *", rehearsal.Refusals)
	}
	for _, call := range client.Calls() {
		if has(call.ActionNames, "eks:CreateAddon") &&
			(call.ResourceArns[0] != "*" || len(call.PolicyExclusionList) != 1) {
			t.Errorf("CreateAddon simulated on %v without %v", call.ResourceArns,
				call.PolicyExclusionList)
		}
	}
}

func TestDecidedByNamesWhatRefusesTheCall(t *testing.T) {
	explicit := permtabletest.Result(types.PolicyEvaluationDecisionTypeExplicitDeny, true, "deny")
	organization := permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	organization.OrganizationsDecisionDetail = &types.OrganizationsDecisionDetail{}
	boundary := permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, false)
	cases := map[string]struct {
		result types.EvaluationResult
		want   string
	}{
		"explicit deny": {explicit,
			"the statement at line 1, column 10 of the policy deny (user)"},
		"organization": {organization, "a service control policy of the organization"},
		"boundary":     {boundary, "the permission boundary of the role"},
		"no allow": {permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny,
			true), "no statement: no policy of the role allows it"},
	}
	for name, c := range cases {
		if got := permtable.DecidedBy(c.result); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestAMissingContextKeyAndAKnownGapAreInTheText(t *testing.T) {
	table, err := permtable.Parse([]byte(strings.Replace(planTable,
		"    actions: [eks:DescribeCluster]",
		"    actions: [eks:DescribeCluster]\n    gap: \"#9\"", 1)), "test")
	if err != nil {
		t.Fatal(err)
	}
	client := &permtabletest.IAM{Policies: theScope,
		Decide: func(_, action, _ string) types.EvaluationResult {
			result := permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
			if action == "eks:DescribeCluster" {
				result = permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
				result.MissingContextValues = []string{"aws:PrincipalOrgID"}
			}
			return result
		}}
	var pauses []time.Duration
	rehearsal := rehearser(client, &pauses).Rehearse(context.Background(), table,
		"20-cluster", createCluster)
	if len(rehearsal.Refusals) != 1 {
		t.Fatalf("refusals %+v, want the known gap", rehearsal.Refusals)
	}
	text := rehearsal.Refusals[0].Text
	for _, want := range []string{"lacked the context keys aws:PrincipalOrgID",
		"The table knows this gap: #9"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
}

var throttling = &smithy.GenericAPIError{Code: "Throttling", Message: "Rate exceeded"}

func TestAThrottledCallWaitsLongerEachTimeAndThenGoesOn(t *testing.T) {
	throttled := 3
	client := &permtabletest.IAM{Policies: theScope,
		Decide: func(string, string, string) types.EvaluationResult {
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
		},
		Fail: func(*iam.SimulatePrincipalPolicyInput) error {
			if throttled > 0 {
				throttled--
				return throttling
			}
			return nil
		}}
	var pauses []time.Duration
	rehearsal := rehearser(client, &pauses).Rehearse(context.Background(),
		parsePlanTable(t), "20-cluster", createCluster)
	if rehearsal.Error != "" || len(rehearsal.Refusals) != 0 {
		t.Fatalf("rehearsal %+v; the throttled calls must succeed later", rehearsal)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if !reflect.DeepEqual(pauses, want) {
		t.Fatalf("pauses %v, want %v", pauses, want)
	}
}

// The create of the cluster and of the add-on share a batch: the same simulated resource,
// left-out policy and context.
func TestACallThatStaysThrottledIsAnErrorAndNotARefusal(t *testing.T) {
	client := &permtabletest.IAM{Policies: theScope,
		Decide: func(string, string, string) types.EvaluationResult {
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
		},
		Fail: func(input *iam.SimulatePrincipalPolicyInput) error {
			if has(input.ActionNames, "eks:CreateCluster") {
				return throttling
			}
			return nil
		}}
	var pauses []time.Duration
	rehearsal := rehearser(client, &pauses).Rehearse(context.Background(),
		parsePlanTable(t), "20-cluster", createCluster)
	if len(rehearsal.Refusals) != 0 ||
		!strings.Contains(rehearsal.Error, "IAM did not answer for 2 of the calls") ||
		!strings.Contains(rehearsal.Error, "Rate exceeded") {
		t.Fatalf("rehearsal %+v; want an error for the throttled call", rehearsal)
	}
	if len(pauses) != permtable.Attempts-1 {
		t.Fatalf("%d pauses, want %d", len(pauses), permtable.Attempts-1)
	}
}

func TestTheRehearsalStopsWhenItsTimeIsOver(t *testing.T) {
	client := &permtabletest.IAM{Policies: theScope,
		Decide: func(string, string, string) types.EvaluationResult {
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
		},
		Fail: func(*iam.SimulatePrincipalPolicyInput) error { return throttling }}
	ctx, cancel := context.WithCancel(context.Background())
	r := rehearser(client, nil)
	r.Simulator.Pause = func(context.Context, time.Duration) error {
		cancel()
		return context.Canceled
	}
	rehearsal := r.Rehearse(ctx, parsePlanTable(t), "20-cluster", createCluster)
	if len(client.Calls()) != 1 || !strings.Contains(rehearsal.Error, "context canceled") {
		t.Fatalf("%d calls, rehearsal %+v; want one call, then an end", len(client.Calls()),
			rehearsal)
	}
}

const guessedTable = `
entries:
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [update]
    actions: [eks:UpdateClusterConfig, eks:UpdateClusterVersion]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    form: guessed
    source: [test]
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [read]
    actions: [eks:DescribeCluster]
    arn: "arn:{partition}:eks:{region}:{account}:cluster/clanker-{env}"
    source: [test]
`

func TestARehearsalNamesTheActionsWhoseFormTheTableGuesses(t *testing.T) {
	table, err := permtable.Parse([]byte(guessedTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	client := &permtabletest.IAM{Decide: func(_, _, _ string) types.EvaluationResult {
		return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
	}}
	var pauses []time.Duration
	update := []permtable.Change{{Type: "aws_eks_cluster", Action: "update"}}
	rehearsal := rehearser(client, &pauses).Rehearse(context.Background(), table,
		"20-cluster", update)
	want := []string{"eks:UpdateClusterConfig", "eks:UpdateClusterVersion"}
	if !reflect.DeepEqual(rehearsal.Guessed, want) || len(rehearsal.Refusals) != 0 {
		t.Fatalf("rehearsal %+v; want the guessed actions %v and no refusal", rehearsal, want)
	}
	create := []permtable.Change{{Type: "aws_eks_cluster", Action: "create"}}
	rehearsal = rehearser(client, &pauses).Rehearse(context.Background(), table,
		"20-cluster", create)
	if len(rehearsal.Guessed) != 0 {
		t.Errorf("guessed %v; a create makes no call of a guessed form", rehearsal.Guessed)
	}
}
