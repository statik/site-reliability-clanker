package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// failingIAM refuses each simulation of one action and answers the others.
type failingIAM struct {
	fakeIAM
	refuse string
}

func (f *failingIAM) SimulatePrincipalPolicy(ctx context.Context,
	input *iam.SimulatePrincipalPolicyInput, optFns ...func(*iam.Options)) (
	*iam.SimulatePrincipalPolicyOutput, error) {
	if slices.Contains(input.ActionNames, f.refuse) {
		return nil, errors.New("InvalidInput: the resource is not valid")
	}
	return f.fakeIAM.SimulatePrincipalPolicy(ctx, input, optFns...)
}

func TestAFailedBatchIsReportedAndTheAuditGoesOn(t *testing.T) {
	table, requests := simulateTestTable(t)
	client := &failingIAM{refuse: "iam:CreateRole", fakeIAM: fakeIAM{
		decide: func(role, action, resource string) types.EvaluationResult {
			result := denied(types.PolicyEvaluationDecisionTypeAllowed, true)
			result.MissingContextValues = []string{"aws:RequestedRegion"}
			return result
		}}}
	verdicts := Simulate(context.Background(), client, testVars, table, requests)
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

func TestAResourcePolicyEntryNeedsAReportedBoundary(t *testing.T) {
	entry := Entry{Expect: ExpectResourcePolicy}
	unreported := denied(types.PolicyEvaluationDecisionTypeImplicitDeny, true)
	unreported.PermissionsBoundaryDecisionDetail = nil
	if liveOutcome(entry, unreported) != Fail {
		t.Fatal("a boundary that the simulator does not report must not pass the entry")
	}
	if got := yesNo(boundaryDecision(unreported)); got != "not reported" {
		t.Fatalf("an unreported boundary reads %q", got)
	}
}

func TestExtraContextJoinsEachRequestThatLacksTheKey(t *testing.T) {
	requests := []Request{
		{Context: map[string][]string{"aws:RequestedRegion": {"eu-west-1"}}},
		{Context: map[string][]string{"aws:ViaAWSService": {"false"}}},
		{Context: map[string][]string{}, Absent: []string{"aws:RequestedRegion"}},
	}
	shared := requests[1].Context
	requests = AddContext(requests, map[string]string{"aws:RequestedRegion": "us-east-1"})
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
