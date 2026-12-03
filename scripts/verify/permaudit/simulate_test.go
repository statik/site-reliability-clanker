package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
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

// testVars are the values of the placeholders in the tests.
var testVars = permtable.Vars{Partition: "aws", Account: "000000000000", Region: "us-east-1",
	Env: "test-env"}

// simulate runs the requests through the simulator for the roles of testVars.
func simulate(client permtable.IAM, table permtable.Table,
	requests []permtable.Request) []permtable.LiveVerdict {
	simulation := permtable.Simulator{IAM: client,
		RoleARN: func(role string) string { return permtable.RoleARN(testVars, role) }}
	return simulation.Run(context.Background(), table, requests)
}

// tableRequests parses a table and resolves its requests for testVars.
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

func TestSimulationReportsDenialsWithTheirStatements(t *testing.T) {
	table, requests := tableRequests(t, liveTable)
	client := &permtabletest.IAM{Decide: func(_, action, _ string) types.EvaluationResult {
		switch action {
		case "iam:GetRole":
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
		case "iam:CreateRole":
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeExplicitDeny, true,
				"clanker-test-env-scope")
		case "kms:Decrypt":
			return permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
		}
		return permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true,
			"apply-20-cluster")
	}}
	verdicts := simulate(client, table, requests)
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
