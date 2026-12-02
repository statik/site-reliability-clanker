package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// Simulator is the part of the IAM client that the audit calls.
type Simulator interface {
	SimulatePrincipalPolicy(ctx context.Context, input *iam.SimulatePrincipalPolicyInput,
		optFns ...func(*iam.Options)) (*iam.SimulatePrincipalPolicyOutput, error)
}

// RoleARN is the ARN of an agent role of an environment, as the module agent-identities
// names it: /clanker/clanker-<env>-<key>.
func RoleARN(vars Vars, role string) string {
	return fmt.Sprintf("arn:%s:iam::%s:role/clanker/clanker-%s-%s", vars.Partition,
		vars.Account, vars.Env, role)
}

// batch is a set of requests that one simulation can answer: the same role, resource and
// request context. ContextEntries apply to the whole call, so requests with another context
// go into another batch.
type batch struct {
	role     string
	resource string
	context  map[string][]string
	requests []Request
}

func batchesOf(requests []Request) []*batch {
	var batches []*batch
	byKey := map[string]*batch{}
	for _, request := range requests {
		key := request.Role + "\n" + request.Resource + "\n" + contextKey(request.Context)
		found, exists := byKey[key]
		if !exists {
			found = &batch{role: request.Role, resource: request.Resource,
				context: request.Context}
			byKey[key] = found
			batches = append(batches, found)
		}
		found.requests = append(found.requests, request)
	}
	return batches
}

func contextKey(context map[string][]string) string {
	var parts []string
	for _, key := range sortedKeys(context) {
		parts = append(parts, key+"="+strings.Join(context[key], ","))
	}
	return strings.Join(parts, ";")
}

// listKeys and boolKeys are the context keys that are not single strings.
var (
	listKeys = []string{"aws:tagkeys", "aws:calledvia"}
	boolKeys = []string{"aws:viaawsservice", "aws:securetransport",
		"rds:managemasteruserpassword", "elasticfilesystem:encrypted"}
)

func contextEntries(context map[string][]string) []types.ContextEntry {
	entries := make([]types.ContextEntry, 0, len(context))
	for _, key := range sortedKeys(context) {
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

// LiveVerdict is the answer of the simulator for one request.
type LiveVerdict struct {
	Request Request
	Result  types.EvaluationResult
	Outcome Outcome
}

// Simulate asks IAM to simulate each request for its role, a batch at a time.
func Simulate(ctx context.Context, client Simulator, vars Vars, table Table,
	requests []Request) ([]LiveVerdict, error) {
	var verdicts []LiveVerdict
	for _, b := range batchesOf(requests) {
		results, err := simulateBatch(ctx, client, vars, b)
		if err != nil {
			return nil, err
		}
		for _, request := range b.requests {
			result, found := resultFor(results, request.Action)
			if !found {
				return nil, fmt.Errorf("the simulation of %s on %s for %s has no result for %s",
					b.role, b.resource, RoleARN(vars, b.role), request.Action)
			}
			verdicts = append(verdicts, LiveVerdict{Request: request, Result: result,
				Outcome: liveOutcome(table.Entries[request.Entry], result)})
		}
	}
	return verdicts, nil
}

func simulateBatch(ctx context.Context, client Simulator, vars Vars, b *batch) (
	[]types.EvaluationResult, error) {
	var actions []string
	for _, request := range b.requests {
		if !slices.Contains(actions, request.Action) {
			actions = append(actions, request.Action)
		}
	}
	input := &iam.SimulatePrincipalPolicyInput{PolicySourceArn: aws.String(RoleARN(vars, b.role)),
		ActionNames: actions, ResourceArns: []string{b.resource},
		ContextEntries: contextEntries(b.context)}
	var results []types.EvaluationResult
	for {
		output, err := client.SimulatePrincipalPolicy(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("simulate %s on %s for %s: %w", strings.Join(actions, ", "),
				b.resource, RoleARN(vars, b.role), err)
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

func boundaryAllows(result types.EvaluationResult) bool {
	detail := result.PermissionsBoundaryDecisionDetail
	return detail == nil || detail.AllowedByPermissionsBoundary
}

func organizationsAllow(result types.EvaluationResult) bool {
	detail := result.OrganizationsDecisionDetail
	return detail == nil || detail.AllowedByOrganizations
}

func liveOutcome(entry Entry, result types.EvaluationResult) Outcome {
	ok := result.EvalDecision == types.PolicyEvaluationDecisionTypeAllowed
	if entry.Expect == ExpectResourcePolicy {
		ok = result.EvalDecision != types.PolicyEvaluationDecisionTypeExplicitDeny &&
			boundaryAllows(result) && organizationsAllow(result)
	}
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

// SimulationLimits is the header of a live report: what the simulation sees and what it
// cannot see.
const SimulationLimits = `What the simulation evaluates: the identity policies of each role
(inline and attached), its permission boundary, and the service control policies of the
organization with their conditions, for the resource ARN and the context keys of each
table entry.

What it does not evaluate:
- Resource policies: IAM cannot simulate them for a role. Key policies of KMS keys and
  bucket policies are left out. Entries with "expect: resource-policy" pass when nothing
  denies them explicitly, the boundary allows them and the organization allows them.
- Resource control policies of the organization.
- Session policies (the broker passes none) and session tags (no policy tests them).
- Rights in Kubernetes: EKS access entries and the RBAC of the cluster.
- What an AWS service does with its own service-linked role, and calls that the table does
  not list. The simulator does not check that an action uses the resource type of the
  entry; a wrong ARN in the table gives a wrong answer.
- The simulator may differ from the live evaluation. A refusal here is a strong signal; a
  pass is not a proof.
`

// WriteLiveReport writes the verdicts by layer and role, and returns the number of
// verdicts that fail: FAIL and STALE.
func WriteLiveReport(w io.Writer, table Table, verdicts []LiveVerdict) int {
	failures := 0
	for _, layer := range Layers {
		for _, role := range []string{"planner", "applier-" + layer} {
			failures += writeLiveGroup(w, table, layer, role, verdicts)
		}
	}
	return failures
}

func writeLiveGroup(w io.Writer, table Table, layer, role string, verdicts []LiveVerdict) int {
	var group []LiveVerdict
	counts := map[Outcome]int{}
	for _, verdict := range verdicts {
		if table.Entries[verdict.Request.Entry].Layer == layer && verdict.Request.Role == role {
			group = append(group, verdict)
			counts[verdict.Outcome]++
		}
	}
	if len(group) == 0 {
		return 0
	}
	fmt.Fprintf(w, "\n== %s, %s: %d allowed, %d known gaps, %d failures\n", layer, role,
		counts[Pass], counts[KnownGap], counts[Fail]+counts[StaleGap])
	failures := 0
	for _, verdict := range group {
		if verdict.Outcome == Pass {
			continue
		}
		writeLiveVerdict(w, table.Entries[verdict.Request.Entry], verdict)
		if verdict.Outcome != KnownGap {
			failures++
		}
	}
	return failures
}

func writeLiveVerdict(w io.Writer, entry Entry, verdict LiveVerdict) {
	result := verdict.Result
	fmt.Fprintf(w, "%-5s %s on %s: %s\n", verdict.Outcome, verdict.Request.Action,
		verdict.Request.Resource, result.EvalDecision)
	fmt.Fprintf(w, "      entry: %s (%s)\n", entry.Title(), strings.Join(entry.Source, "; "))
	if entry.Gap != "" {
		fmt.Fprintf(w, "      gap: %s\n", entry.Gap)
	}
	fmt.Fprintf(w, "      permission boundary allows it: %t; organization allows it: %t\n",
		boundaryAllows(result), organizationsAllow(result))
	for _, statement := range result.MatchedStatements {
		fmt.Fprintf(w, "      matched: %s (%s) %s\n", aws.ToString(statement.SourcePolicyId),
			statement.SourcePolicyType, positions(statement))
	}
	if len(result.MatchedStatements) == 0 {
		fmt.Fprintf(w, "      matched: no statement\n")
	}
	if len(result.MissingContextValues) > 0 {
		fmt.Fprintf(w, "      missing context values: %s\n",
			strings.Join(result.MissingContextValues, ", "))
	}
}

func positions(statement types.Statement) string {
	if statement.StartPosition == nil || statement.EndPosition == nil {
		return ""
	}
	return fmt.Sprintf("line %d column %d to line %d column %d",
		statement.StartPosition.Line, statement.StartPosition.Column,
		statement.EndPosition.Line, statement.EndPosition.Column)
}
