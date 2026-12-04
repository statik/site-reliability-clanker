package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// SimulationLimits is the header of a live report: what the simulation sees and what it
// cannot see.
const SimulationLimits = `What the simulation evaluates: the identity policies of each role
(inline and attached), its permission boundary, and the service control policies of the
organization with their conditions, for the resource ARN and the context keys of each
table entry.

What it does not evaluate:
- Resource policies: IAM cannot simulate them for a role. Key policies of KMS keys and
  bucket policies are left out. Entries with "expect: resource-policy" pass when nothing
  denies them explicitly, the simulator reports that the boundary allows them, and the
  organization does not refuse them.
- Resource control policies of the organization.
- Session policies (the broker passes none) and session tags (no policy tests them).
- Rights in Kubernetes: EKS access entries and the RBAC of the cluster.
- What an AWS service does with its own service-linked role, and calls that the table does
  not list.
- The simulator takes only the resource types that the Service Authorization Reference
  gives for an action: it refuses another ARN with no matched statement. Where AWS tests
  another resource, the entry has "simulate", and the row says what the simulator got.
- The required tags of -required-tag join each call that carries the default tags of the
  provider (a create or a tag call); without -required-tag the simulation has none.
- ec2:RunInstances is simulated one resource at a time, not as one launch with all its
  resources (the EC2 scenarios of the simulator). When each RunInstances row is refused
  with no matched statement, suspect the simulation before the policies.
- A context key that a policy tests and that the table does not give is "missing" (see the
  list below); the decision of such a call can differ in a real request. Give a global key
  with -context KEY=VALUE.
- The simulator may differ from the live evaluation. A refusal here is a strong signal; a
  pass is not a proof.
`

// WriteLiveReport writes the missing context keys by role, then the verdicts by layer and
// role. It returns the number of verdicts that fail: FAIL, STALE and ERROR.
func WriteLiveReport(w io.Writer, table permtable.Table,
	verdicts []permtable.LiveVerdict) int {
	writeMissingKeys(w, verdicts)
	failures := 0
	for _, layer := range permtable.Layers {
		for _, role := range permtable.RolesOfLayer(layer) {
			failures += writeLiveGroup(w, table, layer, role, verdicts)
		}
	}
	return failures
}

// writeMissingKeys lists, for each role, the context keys that the simulator reported as
// missing in any of its results.
func writeMissingKeys(w io.Writer, verdicts []permtable.LiveVerdict) {
	missing := map[string][]string{}
	for _, verdict := range verdicts {
		for _, key := range verdict.Result.MissingContextValues {
			if !slices.Contains(missing[verdict.Request.Role], key) {
				missing[verdict.Request.Role] = append(missing[verdict.Request.Role], key)
			}
		}
	}
	fmt.Fprintln(w, "\nContext keys that the policies test and the simulation did not have:")
	if len(missing) == 0 {
		fmt.Fprintln(w, "none")
	}
	for _, role := range slices.Sorted(maps.Keys(missing)) {
		slices.Sort(missing[role])
		fmt.Fprintf(w, "%s: %s\n", role, strings.Join(missing[role], ", "))
	}
}

func writeLiveGroup(w io.Writer, table permtable.Table, layer, role string,
	verdicts []permtable.LiveVerdict) int {
	var group []permtable.LiveVerdict
	counts := map[permtable.Outcome]int{}
	for _, verdict := range verdicts {
		if table.Entries[verdict.Request.Entry].Layer == layer && verdict.Request.Role == role {
			group = append(group, verdict)
			counts[verdict.Outcome]++
		}
	}
	if len(group) == 0 {
		return 0
	}
	failures := counts[permtable.Fail] + counts[permtable.StaleGap] +
		counts[permtable.SimulationError]
	fmt.Fprintf(w, "\n== %s, %s: %d allowed, %d known gaps, %d failures\n", layer, role,
		counts[permtable.Pass], counts[permtable.KnownGap], failures)
	for _, verdict := range group {
		writeLiveVerdict(w, table.Entries[verdict.Request.Entry], verdict)
	}
	return failures
}

func writeLiveVerdict(w io.Writer, entry permtable.Entry, verdict permtable.LiveVerdict) {
	request, result := verdict.Request, verdict.Result
	if verdict.Outcome == permtable.Pass {
		if len(result.MissingContextValues) > 0 {
			fmt.Fprintf(w, "note  %s on %s: allowed, with missing context values: %s\n",
				request.Action, request.Resource, strings.Join(result.MissingContextValues, ", "))
		}
		if request.Simulated != nil {
			fmt.Fprintf(w, "note  %s on %s: allowed; %s\n", request.Action, request.Resource,
				simulatedNote(request))
		}
		return
	}
	if verdict.Outcome == permtable.SimulationError {
		fmt.Fprintf(w, "ERROR %s on %s: %s\n", request.Action, request.Resource, verdict.Err)
		fmt.Fprintf(w, "      entry: %s\n", entry.Title())
		writeSimulated(w, request)
		return
	}
	fmt.Fprintf(w, "%-5s %s on %s: %s\n", verdict.Outcome, request.Action, request.Resource,
		result.EvalDecision)
	fmt.Fprintf(w, "      entry: %s (%s)\n", entry.Title(), strings.Join(entry.Source, "; "))
	if entry.Gap != "" {
		fmt.Fprintf(w, "      gap: %s\n", entry.Gap)
	}
	fmt.Fprintf(w, "      permission boundary allows it: %s; organization allows it: %s\n",
		yesNo(permtable.BoundaryDecision(result)),
		yesNo(permtable.OrganizationsDecision(result)))
	writeSimulated(w, request)
	writeMatched(w, result)
}

// simulatedNote says what the simulator got instead of the call itself.
func simulatedNote(request permtable.Request) string {
	note := "the simulator got the resource " + request.Simulated.Resource
	if len(request.Simulated.Without) > 0 {
		note += " without the policies " + strings.Join(request.Simulated.Without, ", ")
	}
	return note + " (simulate of the entry)"
}

func writeSimulated(w io.Writer, request permtable.Request) {
	if request.Simulated != nil {
		fmt.Fprintf(w, "      %s\n", simulatedNote(request))
	}
}

func writeMatched(w io.Writer, result types.EvaluationResult) {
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

func yesNo(reported, allowed bool) string {
	switch {
	case !reported:
		return "not reported"
	case allowed:
		return "yes"
	}
	return "no"
}

func positions(statement types.Statement) string {
	if statement.StartPosition == nil || statement.EndPosition == nil {
		return ""
	}
	return fmt.Sprintf("line %d column %d to line %d column %d",
		statement.StartPosition.Line, statement.StartPosition.Column,
		statement.EndPosition.Line, statement.EndPosition.Column)
}
