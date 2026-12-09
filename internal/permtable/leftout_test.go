package permtable_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
)

// scopeARN is the scope policy of test-env, which simulate.without of the tables names.
const scopeARN = "arn:aws:iam::000000000000:policy/clanker-test-env-scope"

// scopeDocument is the statement ClusterOfThisEnvironmentOnly of the scope policy of
// test-env (platform/modules/aws/agent-identities/scope.tf): the ARNs of the cluster and the
// ones that it passes beyond them.
func scopeDocument(passed ...string) string {
	resources := []string{"arn:aws:eks:*:000000000000:cluster/clanker-test-env"}
	for _, kind := range []string{"access-entry", "addon", "fargateprofile",
		"identityproviderconfig", "nodegroup", "podidentityassociation"} {
		resources = append(resources, "arn:aws:eks:*:000000000000:"+kind+"/clanker-test-env/*")
	}
	for _, arn := range passed {
		resources = append(resources, "arn:aws:eks:*:000000000000:"+arn)
	}
	statement := map[string]any{"Sid": "ClusterOfThisEnvironmentOnly", "Effect": "Deny",
		"Action": []string{"eks:Associate*", "eks:Create*", "eks:Delete*", "eks:Deregister*",
			"eks:Disassociate*", "eks:Put*", "eks:Register*", "eks:Start*", "eks:Tag*",
			"eks:Untag*", "eks:Update*"},
		"NotResource": resources}
	text, err := json.Marshal(map[string]any{"Version": "2012-10-17",
		"Statement": []any{statement}})
	if err != nil {
		panic(err)
	}
	return string(text)
}

var (
	// theScope passes what is below the cluster of test-env, as the scope does.
	theScope = map[string]string{scopeARN: scopeDocument("/createaddon",
		"/clusters/clanker-test-env/addons/*", "cluster/clanker-test-env/*")}
	// scopeBefore398 is the scope that refused the update of the endpoint of the cluster
	// (#398): it passes the cluster ARN and not cluster/<name>/*, which EKS also checks.
	scopeBefore398 = map[string]string{scopeARN: scopeDocument("/createaddon",
		"/clusters/clanker-test-env/addons/*")}
)

func allowEverything(_, _, _ string) types.EvaluationResult {
	return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
}

// rehearseUpdate rehearses the update of the cluster and the node group of 20-cluster with
// the table of this repository, a simulator that allows every call, and the scope policy.
func rehearseUpdate(t *testing.T, scope map[string]string) (permtable.Rehearsal,
	*permtabletest.IAM) {
	t.Helper()
	table, err := permtable.LoadTable(repositoryTable)
	if err != nil {
		t.Fatal(err)
	}
	client := &permtabletest.IAM{Decide: allowEverything, Policies: scope}
	var pauses []time.Duration
	rehearsal := rehearser(client, &pauses).Rehearse(context.Background(), table,
		"20-cluster", []permtable.Change{{Type: "aws_eks_cluster", Action: "update"},
			{Type: "aws_eks_node_group", Action: "update"}})
	return rehearsal, client
}

func refusedActions(rehearsal permtable.Rehearsal) []string {
	var actions []string
	for _, refusal := range rehearsal.Refusals {
		actions = append(actions, refusal.Action+" on "+refusal.Resource)
	}
	slices.Sort(actions)
	return actions
}

// The simulator allowed UpdateClusterConfig on the cluster ARN, and the scope refused the
// call of the apply on cluster/<name>/<something>, which EKS also checks (#398). The
// rehearsal evaluates the scope policy of the account on that ARN, so it refuses what the
// apply would.
func TestTheRehearsalRefusesAnUpdateThatTheScopeDeniesBelowTheCluster(t *testing.T) {
	rehearsal, client := rehearseUpdate(t, scopeBefore398)
	const below = "arn:aws:eks:us-east-1:000000000000:cluster/clanker-test-env/*"
	want := []string{
		"eks:DeleteCluster on " + below,
		"eks:TagResource on " + below,
		"eks:UntagResource on " + below,
		"eks:UpdateClusterConfig on " + below,
		"eks:UpdateClusterVersion on " + below,
	}
	if got := refusedActions(rehearsal); !slices.Equal(got, want) || rehearsal.Error != "" {
		t.Fatalf("refusals %v, error %q; want %v", got, rehearsal.Error, want)
	}
	text := rehearsal.Refusals[0].Text
	for _, part := range []string{"by the statement ClusterOfThisEnvironmentOnly of the " +
		"policy clanker-test-env-scope", "The IAM simulator does not take this resource"} {
		if !strings.Contains(text, part) {
			t.Errorf("%q lacks %q", text, part)
		}
	}
	if reads := client.PolicyReads(); !slices.Equal(reads, []string{scopeARN}) {
		t.Errorf("policy reads %v; want the scope policy once", reads)
	}
}

func TestTheRehearsalPassesAnUpdateBelowTheCluster(t *testing.T) {
	rehearsal, _ := rehearseUpdate(t, theScope)
	if len(rehearsal.Refusals) != 0 || rehearsal.Error != "" {
		t.Fatalf("rehearsal %+v; the scope passes what is below the cluster", rehearsal)
	}
}

// Without iam:GetPolicy the rehearsal cannot check the calls on a path. It says so, and
// refuses nothing that it did not check.
func TestAScopePolicyThatTheCoreCannotReadIsAnError(t *testing.T) {
	rehearsal, _ := rehearseUpdate(t, nil)
	if len(rehearsal.Refusals) != 0 {
		t.Fatalf("refusals %+v; nothing was checked", rehearsal.Refusals)
	}
	for _, part := range []string{"did not check 5 calls", scopeARN, "iam:GetPolicy",
		"AccessDenied"} {
		if !strings.Contains(rehearsal.Error, part) {
			t.Errorf("error %q lacks %q", rehearsal.Error, part)
		}
	}
}
