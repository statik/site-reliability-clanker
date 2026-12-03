package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
)

func TestAFailedBatchIsReportedAndTheAuditGoesOn(t *testing.T) {
	table, requests := tableRequests(t, liveTable)
	client := &permtabletest.IAM{
		Decide: func(role, action, resource string) types.EvaluationResult {
			result := permtabletest.Result(types.PolicyEvaluationDecisionTypeAllowed, true)
			result.MissingContextValues = []string{"aws:RequestedRegion"}
			return result
		},
		Fail: func(input *iam.SimulatePrincipalPolicyInput) error {
			if slices.Contains(input.ActionNames, "iam:CreateRole") {
				return errors.New("InvalidInput: the resource is not valid")
			}
			return nil
		}}
	verdicts := permtable.Simulate(context.Background(), client, testVars, table, requests)
	var report strings.Builder
	failures := WriteLiveReport(&report, table, verdicts)
	text := report.String()
	if failures != 1 {
		t.Fatalf("%d failures, want the refused batch only:\n%s", failures, text)
	}
	slr := "arn:aws:iam::000000000000:role/aws-service-role/eks-nodegroup.amazonaws.com/X"
	for _, want := range []string{
		"ERROR iam:CreateRole on " + slr + ": simulate iam:CreateRole",
		"applier-20-cluster: aws:RequestedRegion",
		"note  iam:GetRole on " + slr + ": allowed, with missing context values: " +
			"aws:RequestedRegion",
		"== 40-platform, planner: 1 allowed, 0 known gaps, 0 failures",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
}

func TestABoundaryThatTheSimulatorDoesNotReportReadsSo(t *testing.T) {
	unreported := permtabletest.Result(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	unreported.PermissionsBoundaryDecisionDetail = nil
	if got := yesNo(permtable.BoundaryDecision(unreported)); got != "not reported" {
		t.Fatalf("an unreported boundary reads %q", got)
	}
}
