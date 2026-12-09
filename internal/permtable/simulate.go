package permtable

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// IAM is the calls of the IAM client that a simulation and a rehearsal make: the simulation,
// and the reads of the managed policies that a simulation leaves out (leftout.go).
type IAM interface {
	SimulatePrincipalPolicy(ctx context.Context, input *iam.SimulatePrincipalPolicyInput,
		optFns ...func(*iam.Options)) (*iam.SimulatePrincipalPolicyOutput, error)
	GetPolicy(ctx context.Context, input *iam.GetPolicyInput,
		optFns ...func(*iam.Options)) (*iam.GetPolicyOutput, error)
	GetPolicyVersion(ctx context.Context, input *iam.GetPolicyVersionInput,
		optFns ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error)
}

// RoleARN is the ARN of an agent role of an environment, as the module agent-identities
// names it: /clanker/clanker-<env>-<key>.
func RoleARN(vars Vars, role string) string {
	return fmt.Sprintf("arn:%s:iam::%s:role/clanker/clanker-%s-%s", vars.Partition,
		vars.Account, vars.Env, role)
}

// batch is a set of requests that one simulation can answer: the same role, resource,
// request context and left-out policies. ContextEntries apply to the whole call, so requests
// with another context go into another batch.
type batch struct {
	role     string
	resource string
	without  []string
	context  map[string][]string
	requests []Request
}

// simulatedForm returns the resource and the left-out policies that the simulator gets for
// a request.
func simulatedForm(request Request) (string, []string) {
	if request.Simulated == nil {
		return request.Resource, nil
	}
	return request.Simulated.Resource, request.Simulated.Without
}

func batchesOf(requests []Request) []*batch {
	var batches []*batch
	byKey := map[string]*batch{}
	for _, request := range requests {
		resource, without := simulatedForm(request)
		key := strings.Join([]string{request.Role, resource, strings.Join(without, ","),
			contextKey(request.Context)}, "\n")
		found, exists := byKey[key]
		if !exists {
			found = &batch{role: request.Role, resource: resource, without: without,
				context: request.Context}
			byKey[key] = found
			batches = append(batches, found)
		}
		found.requests = append(found.requests, request)
	}
	return batches
}

// exclusions names the policies that a simulation leaves out.
func exclusions(arns []string) []types.PolicyIdentifier {
	if len(arns) == 0 {
		return nil
	}
	identifiers := make([]types.PolicyIdentifier, 0, len(arns))
	for _, arn := range arns {
		identifiers = append(identifiers, &types.PolicyIdentifierMemberPolicyArn{Value: arn})
	}
	return identifiers
}

func contextKey(context map[string][]string) string {
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(context)) {
		parts = append(parts, key+"="+strings.Join(context[key], ","))
	}
	return strings.Join(parts, ";")
}

// listKeys and boolKeys are the context keys that are not single strings.
var (
	listKeys = []string{"aws:tagkeys", "aws:calledvia"}
	boolKeys = []string{"aws:viaawsservice", "aws:securetransport",
		"rds:managemasteruserpassword", "elasticfilesystem:encrypted",
		"kms:grantisforawsresource"}
)

func contextEntries(context map[string][]string) []types.ContextEntry {
	entries := make([]types.ContextEntry, 0, len(context))
	for _, key := range slices.Sorted(maps.Keys(context)) {
		values := context[key]
		kind := types.ContextKeyTypeEnumString
		switch lower := strings.ToLower(key); {
		case slices.Contains(listKeys, lower) || len(values) > 1:
			kind = types.ContextKeyTypeEnumStringList
		case slices.Contains(boolKeys, lower):
			kind = types.ContextKeyTypeEnumBoolean
		}
		entries = append(entries, types.ContextEntry{ContextKeyName: aws.String(key),
			ContextKeyType: kind, ContextKeyValues: values})
	}
	return entries
}

// Outcome is the verdict of a check for one request.
type Outcome string

const (
	// Pass: the call is allowed as the table expects.
	Pass Outcome = "pass"
	// Fail: the policies refuse a call that the table needs.
	Fail Outcome = "FAIL"
	// KnownGap: the policies refuse the call, and the entry names the gap.
	KnownGap Outcome = "GAP"
	// StaleGap: the entry names a gap, but the policies allow the call now.
	StaleGap Outcome = "STALE"
	// SimulationError is the outcome of a request whose simulation failed.
	SimulationError Outcome = "ERROR"
)

// LiveVerdict is the answer of the simulator for one request. Err is set when the simulation
// of its batch failed.
type LiveVerdict struct {
	Request Request
	Result  types.EvaluationResult
	Outcome Outcome
	Err     string
}

// Simulator asks the IAM simulator about requests, a batch at a time.
type Simulator struct {
	IAM IAM
	// RoleARN returns the ARN of the role of a request: planner, applier-<layer>, debugger
	// or runbook.
	RoleARN func(role string) string
	// Pause waits before the next attempt of a call that IAM throttled. Nil is Sleep.
	Pause Pause
}

// Run asks IAM to simulate each request for its role, a batch at a time. A batch that IAM
// refuses, or still throttles after the last attempt, gives an error verdict for each of
// its requests, and the simulation goes on. Once ctx ends, each request left gets an error
// verdict.
func (s Simulator) Run(ctx context.Context, table Table, requests []Request) []LiveVerdict {
	var verdicts []LiveVerdict
	for _, b := range batchesOf(requests) {
		results, err := s.batch(ctx, b)
		for _, request := range b.requests {
			verdicts = append(verdicts, verdictFor(table, request, results, err))
		}
	}
	return verdicts
}

func verdictFor(table Table, request Request, results []types.EvaluationResult,
	err error) LiveVerdict {
	if err != nil {
		return LiveVerdict{Request: request, Outcome: SimulationError, Err: err.Error()}
	}
	result, found := resultFor(results, request.Action)
	if !found {
		return LiveVerdict{Request: request, Outcome: SimulationError,
			Err: "the simulation gave no result for this action"}
	}
	return LiveVerdict{Request: request, Result: result,
		Outcome: liveOutcome(table.Entries[request.Entry], result)}
}

// actionsOf returns the actions of the requests, each once, in their order.
func actionsOf(requests []Request) []string {
	var actions []string
	for _, request := range requests {
		if !slices.Contains(actions, request.Action) {
			actions = append(actions, request.Action)
		}
	}
	return actions
}

func (s Simulator) batch(ctx context.Context, b *batch) ([]types.EvaluationResult, error) {
	actions := actionsOf(b.requests)
	role := s.RoleARN(b.role)
	input := &iam.SimulatePrincipalPolicyInput{PolicySourceArn: aws.String(role),
		ActionNames: actions, ResourceArns: []string{b.resource},
		PolicyExclusionList: exclusions(b.without), ContextEntries: contextEntries(b.context)}
	var results []types.EvaluationResult
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("simulate %s on %s for %s: the simulation stopped: %w",
				strings.Join(actions, ", "), b.resource, role, err)
		}
		output, err := retryThrottled(ctx, s.Pause,
			func() (*iam.SimulatePrincipalPolicyOutput, error) {
				return s.IAM.SimulatePrincipalPolicy(ctx, input)
			})
		if err != nil {
			return nil, fmt.Errorf("simulate %s on %s for %s: %w", strings.Join(actions, ", "),
				b.resource, role, err)
		}
		results = append(results, output.EvaluationResults...)
		if !output.IsTruncated || output.Marker == nil {
			return results, nil
		}
		input.Marker = output.Marker
	}
}

func resultFor(results []types.EvaluationResult, action string) (types.EvaluationResult, bool) {
	for _, result := range results {
		if strings.EqualFold(aws.ToString(result.EvalActionName), action) {
			return result, true
		}
	}
	return types.EvaluationResult{}, false
}

// BoundaryDecision tells whether the simulator reported a decision of the permission
// boundary, and whether the boundary allows the call.
func BoundaryDecision(result types.EvaluationResult) (reported, allowed bool) {
	detail := result.PermissionsBoundaryDecisionDetail
	if detail == nil {
		return false, false
	}
	return true, detail.AllowedByPermissionsBoundary
}

// OrganizationsDecision tells whether the simulator reported a decision of the service
// control policies, and whether they allow the call.
func OrganizationsDecision(result types.EvaluationResult) (reported, allowed bool) {
	detail := result.OrganizationsDecisionDetail
	if detail == nil {
		return false, false
	}
	return true, detail.AllowedByOrganizations
}

// passesLive tells whether a result meets the expectation of the entry. An entry that a
// resource policy grants needs a boundary that is reported and allows the call, no explicit
// deny, and no refusal of the organization.
func passesLive(entry Entry, result types.EvaluationResult) bool {
	if entry.Expect != ExpectResourcePolicy {
		return result.EvalDecision == types.PolicyEvaluationDecisionTypeAllowed
	}
	boundaryReported, boundaryAllows := BoundaryDecision(result)
	orgReported, orgAllows := OrganizationsDecision(result)
	return result.EvalDecision != types.PolicyEvaluationDecisionTypeExplicitDeny &&
		boundaryReported && boundaryAllows && (!orgReported || orgAllows)
}

func liveOutcome(entry Entry, result types.EvaluationResult) Outcome {
	ok := passesLive(entry, result)
	switch {
	case entry.Gap != "" && ok:
		return StaleGap
	case entry.Gap != "":
		return KnownGap
	case ok:
		return Pass
	}
	return Fail
}

// AddContext gives each request the context keys that it does not have yet, for example a
// global key that every request carries and a service control policy tests, such as
// aws:RequestedRegion.
func AddContext(requests []Request, extra map[string]string) []Request {
	if len(extra) == 0 {
		return requests
	}
	for i, request := range requests {
		context := map[string][]string{}
		for key, values := range request.Context {
			context[key] = values
		}
		for key, value := range extra {
			if _, set := context[key]; !set && !slices.Contains(request.Absent, key) {
				context[key] = []string{value}
			}
		}
		requests[i].Context = context
	}
	return requests
}
