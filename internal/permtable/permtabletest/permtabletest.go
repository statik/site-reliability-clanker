// Package permtabletest gives the tests a fake IAM simulator.
package permtabletest

import (
	"context"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// IAM answers SimulatePrincipalPolicy from Decide, one result to a page, and records each
// call. Fail, when set, can refuse a call instead: it returns the error of the call.
type IAM struct {
	Decide func(role, action, resource string) types.EvaluationResult
	Fail   func(input *iam.SimulatePrincipalPolicyInput) error

	mu    sync.Mutex
	calls []*iam.SimulatePrincipalPolicyInput
}

// SimulatePrincipalPolicy answers one page of a simulation.
func (f *IAM) SimulatePrincipalPolicy(_ context.Context,
	input *iam.SimulatePrincipalPolicyInput, _ ...func(*iam.Options)) (
	*iam.SimulatePrincipalPolicyOutput, error) {
	copied := *input
	f.mu.Lock()
	f.calls = append(f.calls, &copied)
	f.mu.Unlock()
	if f.Fail != nil {
		if err := f.Fail(input); err != nil {
			return nil, err
		}
	}
	start := 0
	if input.Marker != nil {
		start = len(aws.ToString(input.Marker))
	}
	action := input.ActionNames[start]
	result := f.Decide(aws.ToString(input.PolicySourceArn), action, input.ResourceArns[0])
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

// Calls returns the calls so far.
func (f *IAM) Calls() []*iam.SimulatePrincipalPolicyInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*iam.SimulatePrincipalPolicyInput{}, f.calls...)
}

// Result is a result of the simulator with a decision, the decision of the permission
// boundary, and a matched statement for each policy name.
func Result(decision types.PolicyEvaluationDecisionType, boundary bool,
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
