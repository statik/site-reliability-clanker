package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// fakeIAM answers SimulatePrincipalPolicy from a function of the role, action and resource,
// one result to a page, and records each call.
type fakeIAM struct {
	decide func(role, action, resource string) types.EvaluationResult
	calls  []*iam.SimulatePrincipalPolicyInput
}

func (f *fakeIAM) SimulatePrincipalPolicy(_ context.Context,
	input *iam.SimulatePrincipalPolicyInput, _ ...func(*iam.Options)) (
	*iam.SimulatePrincipalPolicyOutput, error) {
	copied := *input
	f.calls = append(f.calls, &copied)
	start := 0
	if input.Marker != nil {
		start = len(aws.ToString(input.Marker))
	}
	action := input.ActionNames[start]
	result := f.decide(aws.ToString(input.PolicySourceArn), action, input.ResourceArns[0])
	result.EvalActionName = aws.String(action)
	result.EvalResourceName = aws.String(input.ResourceArns[0])
	output := &iam.SimulatePrincipalPolicyOutput{EvaluationResults: []types.EvaluationResult{
		result}}
	if start+1 < len(input.ActionNames) {
		output.IsTruncated = true
		output.Marker = aws.String(strings.Repeat("m", start+1))
	}
	return output, nil
}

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

func denied(decision types.PolicyEvaluationDecisionType, boundary bool,
	statements ...string) types.EvaluationResult {
	result := types.EvaluationResult{EvalDecision: decision,
		PermissionsBoundaryDecisionDetail: &types.PermissionsBoundaryDecisionDetail{
			AllowedByPermissionsBoundary: boundary}}
	for _, statement := range statements {
		result.MatchedStatements = append(result.MatchedStatements, types.Statement{
			SourcePolicyId: aws.String(statement), SourcePolicyType: types.PolicySourceTypeUser,
			StartPosition: &types.Position{Line: 1, Column: 10},
			EndPosition:   &types.Position{Line: 1, Column: 90}})
	}
	return result
}

func simulateTestTable(t *testing.T) (Table, []Request) {
	t.Helper()
	table, err := LoadTable(writeTable(t, liveTable))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := table.Requests(testVars, nil)
	if err != nil {
		t.Fatal(err)
	}
	return table, requests
}

func TestSimulationReportsDenialsWithTheirStatements(t *testing.T) {
	table, requests := simulateTestTable(t)
	client := &fakeIAM{decide: func(role, action, resource string) types.EvaluationResult {
		switch action {
		case "iam:GetRole":
			return denied(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
		case "iam:CreateRole":
			return denied(types.PolicyEvaluationDecisionTypeExplicitDeny, true,
				"clanker-test-env-scope")
		case "kms:Decrypt":
			return denied(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
		}
		return denied(types.PolicyEvaluationDecisionTypeAllowed, true, "apply-20-cluster")
	}}
	verdicts := Simulate(context.Background(), client, testVars, table, requests)
	var report strings.Builder
	failures := WriteLiveReport(&report, table, verdicts)
	text := report.String()
	if failures != 2 {
		t.Fatalf("%d failures, want GetRole and CreateRole:\n%s", failures, text)
	}
	for _, want := range []string{
		"FAIL  iam:GetRole on arn:aws:iam::000000000000:role/aws-service-role/" +
			"eks-nodegroup.amazonaws.com/X: implicitDeny",
		"FAIL  iam:CreateRole",
		"matched: clanker-test-env-scope (user) line 1 column 10 to line 1 column 90",
		"matched: no statement",
		"permission boundary allows it: yes; organization allows it: not reported",
		"== 20-cluster, applier-20-cluster: 1 allowed, 0 known gaps, 2 failures",
		"== 40-platform, planner: 1 allowed",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
}

func TestSimulationBatchesAndPages(t *testing.T) {
	table, requests := simulateTestTable(t)
	client := &fakeIAM{decide: func(role, action, resource string) types.EvaluationResult {
		return denied(types.PolicyEvaluationDecisionTypeAllowed, true)
	}}
	Simulate(context.Background(), client, testVars, table, requests)
	// GetRole and ListAttachedRolePolicies share a batch, answered in two pages. CreateRole
	// has the same resource but another context, and kms:Decrypt another role.
	var got []string
	for _, call := range client.calls {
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
	for _, entry := range client.calls[2].ContextEntries {
		kinds = append(kinds, aws.ToString(entry.ContextKeyName)+"="+
			string(entry.ContextKeyType))
	}
	wantKinds := "aws:RequestTag/clanker_env=string aws:TagKeys=stringList " +
		"aws:ViaAWSService=boolean"
	if strings.Join(kinds, " ") != wantKinds {
		t.Fatalf("context entries %v, want %s", kinds, wantKinds)
	}
}

func TestAResourcePolicyEntryFailsOnAnExplicitDenyOrTheBoundary(t *testing.T) {
	entry := Entry{Expect: ExpectResourcePolicy}
	cases := []struct {
		result types.EvaluationResult
		want   Outcome
	}{
		{denied(types.PolicyEvaluationDecisionTypeImplicitDeny, true), Pass},
		{denied(types.PolicyEvaluationDecisionTypeImplicitDeny, false), Fail},
		{denied(types.PolicyEvaluationDecisionTypeExplicitDeny, true), Fail},
	}
	for _, c := range cases {
		if got := liveOutcome(entry, c.result); got != c.want {
			t.Errorf("%s with boundary %v: %s, want %s", c.result.EvalDecision,
				c.result.PermissionsBoundaryDecisionDetail.AllowedByPermissionsBoundary, got,
				c.want)
		}
	}
	gap := Entry{Gap: "#1"}
	if liveOutcome(gap, denied(types.PolicyEvaluationDecisionTypeAllowed, true)) != StaleGap {
		t.Error("an allowed gap is stale")
	}
	if liveOutcome(gap, denied(types.PolicyEvaluationDecisionTypeImplicitDeny, true)) != KnownGap {
		t.Error("a refused gap is known")
	}
	org := denied(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	org.OrganizationsDecisionDetail = &types.OrganizationsDecisionDetail{}
	if liveOutcome(entry, org) != Fail {
		t.Error("a resource-policy entry fails when the organization refuses it")
	}
}

type fakeSTS struct{ account string }

func (f fakeSTS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput,
	...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	if f.account == "" {
		return nil, errors.New("no credentials")
	}
	return &sts.GetCallerIdentityOutput{Account: aws.String(f.account)}, nil
}

func TestTheCredentialsMustBelongToTheAccount(t *testing.T) {
	ctx := context.Background()
	if err := checkAccount(ctx, fakeSTS{account: "000000000000"}, "000000000000"); err != nil {
		t.Fatal(err)
	}
	if err := checkAccount(ctx, fakeSTS{account: "111111111111"}, "000000000000"); err == nil {
		t.Fatal("credentials of another account must be refused")
	}
	if err := checkAccount(ctx, fakeSTS{}, "000000000000"); err == nil {
		t.Fatal("a failed sts:GetCallerIdentity must stop the audit")
	}
}

func TestSimulateRefusesAReportPathInTheRepository(t *testing.T) {
	_, err := parseSimulate([]string{"-env", "test-env", "-account", "000000000000",
		"-region", "us-east-1", "-out", "report.txt"})
	if err == nil || !strings.Contains(err.Error(), "git checkout") {
		t.Fatalf("a report in the checkout must be refused: %v", err)
	}
	if _, err := parseSimulate([]string{"-out", "/tmp/report.txt"}); err == nil {
		t.Fatal("-env, -account and -region are required")
	}
}

func TestRequiredTagsAreFlagsOfBothCommands(t *testing.T) {
	opts, err := parseSimulate([]string{"-env", "test-env", "-account", "000000000000",
		"-region", "us-east-1", "-out", filepath.Join(t.TempDir(), "report.txt"),
		"-required-tag", "team=test-team-value", "-required-tag", "cost-center=test-cost"})
	if err != nil {
		t.Fatal(err)
	}
	want := tagFlags{"team": "test-team-value", "cost-center": "test-cost"}
	if !reflect.DeepEqual(opts.tags, want) {
		t.Fatalf("tags %v, want %v", opts.tags, want)
	}
	if _, err := parseSimulate([]string{"-instance-tag", "team=x"}); err == nil {
		t.Fatal("-instance-tag is gone: -required-tag replaces it")
	}
	err = runCheck([]string{"-required-tag", "team=test-team-value"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "check needs -plan") {
		t.Fatalf("check must take -required-tag and then ask for -plan: %v", err)
	}
	if err := runCheck([]string{"-required-tag", "team"}, io.Discard); err == nil {
		t.Fatal("a required tag without = must be refused")
	}
}
