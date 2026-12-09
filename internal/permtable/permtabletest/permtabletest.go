// Package permtabletest gives the tests a fake IAM simulator.
package permtabletest

import (
	"context"
	"net/url"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"
)

// IAM answers SimulatePrincipalPolicy from Decide, one result to a page, and records each
// call. Fail, when set, can refuse a call instead: it returns the error of the call.
// GetPolicy and GetPolicyVersion answer from Policies, the document of each managed policy
// by its ARN, and refuse a policy that it does not have as IAM refuses a role without
// iam:GetPolicy on it.
type IAM struct {
	Decide   func(role, action, resource string) types.EvaluationResult
	Fail     func(input *iam.SimulatePrincipalPolicyInput) error
	Policies map[string]string

	mu    sync.Mutex
	calls []*iam.SimulatePrincipalPolicyInput
	reads []string
}

// policyVersion is the version of each document of Policies.
const policyVersion = "v3"

// GetPolicy answers the default version of a policy of Policies.
func (f *IAM) GetPolicy(_ context.Context, input *iam.GetPolicyInput,
	_ ...func(*iam.Options)) (*iam.GetPolicyOutput, error) {
	arn := aws.ToString(input.PolicyArn)
	f.mu.Lock()
	f.reads = append(f.reads, arn)
	f.mu.Unlock()
	if _, found := f.Policies[arn]; !found {
		return nil, &smithy.GenericAPIError{Code: "AccessDenied",
			Message: "not authorized to perform: iam:GetPolicy on resource: " + arn}
	}
	return &iam.GetPolicyOutput{Policy: &types.Policy{Arn: input.PolicyArn,
		DefaultVersionId: aws.String(policyVersion)}}, nil
}

// GetPolicyVersion answers the document of a policy of Policies, URL-encoded as IAM gives it.
func (f *IAM) GetPolicyVersion(_ context.Context, input *iam.GetPolicyVersionInput,
	_ ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error) {
	document, found := f.Policies[aws.ToString(input.PolicyArn)]
	if !found || aws.ToString(input.VersionId) != policyVersion {
		return nil, &smithy.GenericAPIError{Code: "NoSuchEntity", Message: "no such version"}
	}
	return &iam.GetPolicyVersionOutput{PolicyVersion: &types.PolicyVersion{
		VersionId: input.VersionId, IsDefaultVersion: true,
		Document: aws.String(url.PathEscape(document))}}, nil
}

// PolicyReads returns the ARNs of the policies that GetPolicy was asked for so far.
func (f *IAM) PolicyReads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.reads...)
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
