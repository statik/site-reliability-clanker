package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// Outcome is the verdict of the check for one request.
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
	// Unmodeled: the decision depends on a context key that the entry does not give.
	Unmodeled Outcome = "MODEL"
)

// Verdict is the outcome of one request, with the evaluation behind it.
type Verdict struct {
	Request Request
	Result  Result
	Outcome Outcome
	// DirectCall is the decision of a call that an AWS service makes for the role
	// (aws:ViaAWSService true) when it is made as a direct call. It is empty for direct calls
	// and when both decisions agree.
	DirectCall string
	// Simulation says why the form of the call that the simulation gets (simulate of the
	// entry) does not stand for the call. It is empty when the form stands for the call,
	// and for an entry without simulate.
	Simulation string
}

// passes tells whether a result meets the expectation of the entry.
func passes(entry Entry, result Result) bool {
	if entry.Expect == ExpectResourcePolicy {
		return result.Decision != ExplicitDeny && result.BoundaryAllows
	}
	return result.Decision == Allowed
}

// CheckOffline evaluates each request against the rendered policies of its role.
func CheckOffline(table Table, requests []Request, roles RenderedRoles) ([]Verdict, error) {
	verdicts := make([]Verdict, 0, len(requests))
	for _, request := range requests {
		policies, found := roles[request.Role]
		if !found {
			return nil, fmt.Errorf("the rendered policies have no role %s, or it has an AWS "+
				"managed policy that the check cannot read", request.Role)
		}
		result, err := Evaluate(policies, NewCall(request.Action, request.Resource,
			request.Context, request.Absent))
		if err != nil {
			return nil, fmt.Errorf("%s %s on %s: %w", request.Role, request.Action,
				request.Resource, err)
		}
		verdict := Verdict{Request: request, Result: result,
			Outcome: outcome(table.Entries[request.Entry], result)}
		if request.ViaService() {
			verdict.DirectCall, err = directCall(policies, request, result)
			if err != nil {
				return nil, err
			}
		}
		if err := checkSimulated(policies, &verdict); err != nil {
			return nil, err
		}
		verdicts = append(verdicts, verdict)
	}
	return verdicts, nil
}

func outcome(entry Entry, result Result) Outcome {
	ok := passes(entry, result)
	switch {
	case len(result.Unmodeled) > 0:
		return Unmodeled
	case entry.Gap != "" && ok:
		return StaleGap
	case entry.Gap != "":
		return KnownGap
	case ok:
		return Pass
	}
	return Fail
}

// directCall evaluates a call of a service again as a direct call of the role, and describes
// the decision when it differs: the call then works only as long as the service makes it.
func directCall(policies RolePolicies, request Request, viaService Result) (string, error) {
	context := map[string][]string{}
	for key, values := range request.Context {
		context[key] = values
	}
	context["aws:ViaAWSService"] = []string{"false"}
	result, err := Evaluate(policies, NewCall(request.Action, request.Resource, context,
		request.Absent))
	if err != nil {
		return "", err
	}
	if result.Decision == viaService.Decision {
		return "", nil
	}
	return describe(result), nil
}

// checkSimulated fails a verdict whose entry gives the simulation a form of the call that
// does not stand for the call.
func checkSimulated(policies RolePolicies, verdict *Verdict) error {
	if verdict.Request.Simulated == nil {
		return nil
	}
	problem, err := simulationProblem(policies, verdict.Request, verdict.Result)
	if err != nil {
		return err
	}
	verdict.Simulation = problem
	if problem != "" && verdict.Outcome == Pass {
		verdict.Outcome = Fail
	}
	return nil
}

// simulationProblem checks the form of the call that the simulation gets: on the resource
// of the simulation, the left-out policies must refuse the call (or the simulation would
// need no change), and the other policies must decide as they decide the call itself.
func simulationProblem(policies RolePolicies, request Request, real Result) (string, error) {
	call := NewCall(request.Action, request.Simulated.Resource, request.Context,
		request.Absent)
	withAll, err := Evaluate(policies, call)
	if err != nil {
		return "", err
	}
	kept, left := withoutPolicies(policies, request.Simulated.Without)
	reduced, err := Evaluate(kept, call)
	if err != nil {
		return "", err
	}
	switch {
	case len(left) != len(request.Simulated.Without):
		return fmt.Sprintf("the role has no policy of %s",
			strings.Join(request.Simulated.Without, ", ")), nil
	case len(left) > 0 && !deniedOnlyBy(withAll, left):
		return fmt.Sprintf("on %s the left-out policies %s are not what alone refuses the "+
			"call (%s)", request.Simulated.Resource, strings.Join(left, ", "),
			describe(withAll)), nil
	case reduced.Decision != real.Decision:
		return fmt.Sprintf("the simulated form gives %s, the call gives %s",
			describe(reduced), describe(real)), nil
	}
	return "", nil
}

// withoutPolicies returns the policies of a role without the identity policies that the
// ARNs name, and the names of the policies that it left out.
func withoutPolicies(policies RolePolicies, arns []string) (RolePolicies, []string) {
	names := make([]string, 0, len(arns))
	for _, arn := range arns {
		names = append(names, arn[strings.LastIndex(arn, "/")+1:])
	}
	kept := RolePolicies{Boundary: policies.Boundary}
	var left []string
	for _, policy := range policies.Identity {
		if slices.Contains(names, policy.Name) {
			left = append(left, policy.Name)
			continue
		}
		kept.Identity = append(kept.Identity, policy)
	}
	return kept, left
}

// deniedOnlyBy tells whether an explicit deny of the named policies, and of no other,
// refuses the call.
func deniedOnlyBy(result Result, names []string) bool {
	if result.Decision != ExplicitDeny {
		return false
	}
	for _, ref := range result.DeniedBy {
		if !slices.Contains(names, ref.Policy) {
			return false
		}
	}
	return true
}

// describe says why a call has its decision.
func describe(result Result) string {
	switch result.Decision {
	case ExplicitDeny:
		refs := make([]string, 0, len(result.DeniedBy))
		for _, ref := range result.DeniedBy {
			refs = append(refs, ref.String())
		}
		return "explicit deny by " + strings.Join(refs, "; ")
	case ImplicitDeny:
		if len(result.AllowedBy) > 0 {
			return "implicit deny: the permission boundary allows it nowhere"
		}
		if result.BoundaryAllows {
			return "implicit deny: no identity policy allows it (the boundary does)"
		}
		return "implicit deny: no identity policy and not the boundary allow it"
	}
	return "allowed"
}

// WriteOfflineReport writes the verdicts by layer and role. It returns the number of
// verdicts that fail the check: FAIL, STALE and MODEL.
func WriteOfflineReport(w io.Writer, table Table, verdicts []Verdict) int {
	failures := 0
	for _, group := range groupVerdicts(table, verdicts) {
		counts := map[Outcome]int{}
		for _, verdict := range group.verdicts {
			counts[verdict.Outcome]++
		}
		fmt.Fprintf(w, "\n== %s, %s: %d allowed, %d known gaps, %d failures\n", group.layer,
			group.role, counts[Pass], counts[KnownGap],
			counts[Fail]+counts[StaleGap]+counts[Unmodeled])
		for _, verdict := range group.verdicts {
			failures += writeVerdict(w, table.Entries[verdict.Request.Entry], verdict)
		}
	}
	return failures
}

func writeVerdict(w io.Writer, entry Entry, verdict Verdict) int {
	request := verdict.Request
	if verdict.Outcome == Pass && verdict.DirectCall == "" {
		return 0
	}
	if verdict.Outcome == Pass {
		fmt.Fprintf(w, "note  %s on %s: allowed only through the service; as a direct "+
			"call: %s\n", request.Action, request.Resource, verdict.DirectCall)
		return 0
	}
	fmt.Fprintf(w, "%-5s %s on %s\n", verdict.Outcome, request.Action, request.Resource)
	fmt.Fprintf(w, "      entry: %s (%s)\n", entry.Title(), strings.Join(entry.Source, "; "))
	fmt.Fprintf(w, "      %s\n", reason(entry, verdict))
	if verdict.Outcome == KnownGap {
		return 0
	}
	return 1
}

func reason(entry Entry, verdict Verdict) string {
	if verdict.Simulation != "" {
		return "simulate of the entry does not stand for the call: " + verdict.Simulation
	}
	switch verdict.Outcome {
	case Unmodeled:
		return "the decision depends on a key that the entry neither sets nor lists in " +
			"absent: " + strings.Join(verdict.Result.Unmodeled, "; ")
	case StaleGap:
		return fmt.Sprintf("the policies allow it now: remove gap %q from the entry", entry.Gap)
	case KnownGap:
		return fmt.Sprintf("known gap (%s): %s", entry.Gap, describe(verdict.Result))
	}
	return describe(verdict.Result)
}

type verdictGroup struct {
	layer    string
	role     string
	verdicts []Verdict
}

// groupVerdicts orders the verdicts by layer, then the planner before the applier.
func groupVerdicts(table Table, verdicts []Verdict) []verdictGroup {
	var groups []verdictGroup
	for _, layer := range Layers {
		for _, role := range []string{"planner", "applier-" + layer} {
			group := verdictGroup{layer: layer, role: role}
			for _, verdict := range verdicts {
				if table.Entries[verdict.Request.Entry].Layer == layer &&
					verdict.Request.Role == role {
					group.verdicts = append(group.verdicts, verdict)
				}
			}
			if len(group.verdicts) > 0 {
				groups = append(groups, group)
			}
		}
	}
	return groups
}
