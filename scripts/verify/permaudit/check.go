package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/iampolicy"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// Unmodeled: the decision depends on a context key that the entry does not give.
const Unmodeled permtable.Outcome = "MODEL"

// Verdict is the outcome of one request, with the evaluation behind it.
type Verdict struct {
	Request permtable.Request
	Result  iampolicy.Result
	Outcome permtable.Outcome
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
func passes(entry permtable.Entry, result iampolicy.Result) bool {
	if entry.Expect == permtable.ExpectResourcePolicy {
		return result.Decision != iampolicy.ExplicitDeny && result.BoundaryAllows
	}
	return result.Decision == iampolicy.Allowed
}

// CheckOffline evaluates each request against the rendered policies of its role.
func CheckOffline(table permtable.Table, requests []permtable.Request,
	roles RenderedRoles) ([]Verdict, error) {
	verdicts := make([]Verdict, 0, len(requests))
	for _, request := range requests {
		policies, found := roles[request.Role]
		if !found {
			return nil, fmt.Errorf("the rendered policies have no role %s, or it has an AWS "+
				"managed policy that the check cannot read", request.Role)
		}
		result, err := iampolicy.Evaluate(policies, iampolicy.NewCall(request.Action, request.Resource,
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

func outcome(entry permtable.Entry, result iampolicy.Result) permtable.Outcome {
	ok := passes(entry, result)
	switch {
	case len(result.Unmodeled) > 0:
		return Unmodeled
	case entry.Gap != "" && ok:
		return permtable.StaleGap
	case entry.Gap != "":
		return permtable.KnownGap
	case ok:
		return permtable.Pass
	}
	return permtable.Fail
}

// directCall evaluates a call of a service again as a direct call of the role, and describes
// the decision when it differs: the call then works only as long as the service makes it.
func directCall(policies iampolicy.RolePolicies, request permtable.Request, viaService iampolicy.Result) (string,
	error) {
	context := map[string][]string{}
	for key, values := range request.Context {
		context[key] = values
	}
	context["aws:ViaAWSService"] = []string{"false"}
	result, err := iampolicy.Evaluate(policies, iampolicy.NewCall(request.Action, request.Resource, context,
		request.Absent))
	if err != nil {
		return "", err
	}
	if result.Decision == viaService.Decision {
		return "", nil
	}
	return result.Describe(), nil
}

// checkSimulated fails a verdict whose entry gives the simulation a form of the call that
// does not stand for the call.
func checkSimulated(policies iampolicy.RolePolicies, verdict *Verdict) error {
	if verdict.Request.Simulated == nil {
		return nil
	}
	problem, err := simulationProblem(policies, verdict.Request, verdict.Result)
	if err != nil {
		return err
	}
	verdict.Simulation = problem
	if problem != "" && verdict.Outcome == permtable.Pass {
		verdict.Outcome = permtable.Fail
	}
	return nil
}

// simulationProblem checks the form of the call that the simulation gets: on the resource
// of the simulation, the left-out policies must refuse the call (or the simulation would
// need no change), and the other policies must decide as they decide the call itself.
func simulationProblem(policies iampolicy.RolePolicies, request permtable.Request, real iampolicy.Result) (string,
	error) {
	call := iampolicy.NewCall(request.Action, request.Simulated.Resource, request.Context,
		request.Absent)
	withAll, err := iampolicy.Evaluate(policies, call)
	if err != nil {
		return "", err
	}
	kept, left := withoutPolicies(policies, request.Simulated.Without)
	reduced, err := iampolicy.Evaluate(kept, call)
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
			withAll.Describe()), nil
	case reduced.Decision != real.Decision:
		return fmt.Sprintf("the simulated form gives %s, the call gives %s",
			reduced.Describe(), real.Describe()), nil
	}
	return "", nil
}

// withoutPolicies returns the policies of a role without the identity policies that the
// ARNs name, and the names of the policies that it left out.
func withoutPolicies(policies iampolicy.RolePolicies, arns []string) (iampolicy.RolePolicies, []string) {
	names := make([]string, 0, len(arns))
	for _, arn := range arns {
		names = append(names, arn[strings.LastIndex(arn, "/")+1:])
	}
	kept := iampolicy.RolePolicies{Boundary: policies.Boundary}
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
func deniedOnlyBy(result iampolicy.Result, names []string) bool {
	if result.Decision != iampolicy.ExplicitDeny {
		return false
	}
	for _, ref := range result.DeniedBy {
		if !slices.Contains(names, ref.Policy) {
			return false
		}
	}
	return true
}

// WriteOfflineReport writes the verdicts by layer and role. It returns the number of
// verdicts that fail the check: FAIL, STALE and MODEL.
func WriteOfflineReport(w io.Writer, table permtable.Table, verdicts []Verdict) int {
	failures := 0
	for _, group := range groupVerdicts(table, verdicts) {
		counts := map[permtable.Outcome]int{}
		for _, verdict := range group.verdicts {
			counts[verdict.Outcome]++
		}
		fmt.Fprintf(w, "\n== %s, %s: %d allowed, %d known gaps, %d failures\n", group.layer,
			group.role, counts[permtable.Pass], counts[permtable.KnownGap],
			counts[permtable.Fail]+counts[permtable.StaleGap]+counts[Unmodeled])
		for _, verdict := range group.verdicts {
			failures += writeVerdict(w, table.Entries[verdict.Request.Entry], verdict)
		}
	}
	return failures
}

func writeVerdict(w io.Writer, entry permtable.Entry, verdict Verdict) int {
	request := verdict.Request
	if verdict.Outcome == permtable.Pass && verdict.DirectCall == "" {
		return 0
	}
	if verdict.Outcome == permtable.Pass {
		fmt.Fprintf(w, "note  %s on %s: allowed only through the service; as a direct "+
			"call: %s\n", request.Action, request.Resource, verdict.DirectCall)
		return 0
	}
	fmt.Fprintf(w, "%-5s %s on %s\n", verdict.Outcome, request.Action, request.Resource)
	fmt.Fprintf(w, "      entry: %s (%s)\n", entry.Title(), strings.Join(entry.Source, "; "))
	fmt.Fprintf(w, "      %s\n", reason(entry, verdict))
	if verdict.Outcome == permtable.KnownGap {
		return 0
	}
	return 1
}

func reason(entry permtable.Entry, verdict Verdict) string {
	if verdict.Simulation != "" {
		return "simulate of the entry does not stand for the call: " + verdict.Simulation
	}
	switch verdict.Outcome {
	case Unmodeled:
		return "the decision depends on a key that the entry neither sets nor lists in " +
			"absent: " + strings.Join(verdict.Result.Unmodeled, "; ")
	case permtable.StaleGap:
		return fmt.Sprintf("the policies allow it now: remove gap %q from the entry", entry.Gap)
	case permtable.KnownGap:
		return fmt.Sprintf("known gap (%s): %s", entry.Gap, verdict.Result.Describe())
	}
	return verdict.Result.Describe()
}

// CheckWorkload evaluates each call of a role of 20-cluster against the policies of
// 00-bootstrap that the role has. Its AWS managed policies give the Allow and are not in the
// plan, so a call passes when no Deny refuses it and the boundary allows it.
func CheckWorkload(requests []permtable.Request, roles RenderedRoles) ([]Verdict, error) {
	verdicts := make([]Verdict, 0, len(requests))
	for _, request := range requests {
		policies, found := roles[request.Role]
		if !found {
			return nil, fmt.Errorf("the rendered policies have no role of 20-cluster %s",
				request.Role)
		}
		result, err := iampolicy.Evaluate(policies, iampolicy.NewCall(request.Action,
			request.Resource, request.Context, request.Absent))
		if err != nil {
			return nil, fmt.Errorf("%s %s on %s: %w", request.Role, request.Action,
				request.Resource, err)
		}
		verdict := Verdict{Request: request, Result: result, Outcome: permtable.Fail}
		switch {
		case len(result.Unmodeled) > 0:
			verdict.Outcome = Unmodeled
		case result.Decision != iampolicy.ExplicitDeny && result.BoundaryAllows:
			verdict.Outcome = permtable.Pass
		}
		verdicts = append(verdicts, verdict)
	}
	return verdicts, nil
}

// WriteWorkloadReport writes the verdicts of the roles of 20-cluster by role. It returns the
// number of verdicts that fail the check.
func WriteWorkloadReport(w io.Writer, table permtable.WorkloadTable, verdicts []Verdict) int {
	failures := 0
	for _, role := range permtable.WorkloadRoles {
		passed, failed := 0, 0
		var lines []string
		for _, verdict := range verdicts {
			if verdict.Request.Role != role {
				continue
			}
			if verdict.Outcome == permtable.Pass {
				passed++
				continue
			}
			failed++
			entry := table.Entries[verdict.Request.Entry]
			lines = append(lines, fmt.Sprintf("%-5s %s on %s\n      entry: %s (%s)\n      %s\n",
				verdict.Outcome, verdict.Request.Action, verdict.Request.Resource, entry.Title(),
				strings.Join(entry.Source, "; "), workloadReason(verdict)))
		}
		if passed+failed == 0 {
			continue
		}
		fmt.Fprintf(w, "\n== 20-cluster, role %s: %d not refused, %d failures\n", role, passed,
			failed)
		fmt.Fprint(w, strings.Join(lines, ""))
		failures += failed
	}
	return failures
}

func workloadReason(verdict Verdict) string {
	if verdict.Outcome == Unmodeled {
		return "the decision depends on a key that the entry neither sets nor lists in " +
			"absent: " + strings.Join(verdict.Result.Unmodeled, "; ")
	}
	if verdict.Result.Decision == iampolicy.ExplicitDeny {
		return verdict.Result.Describe()
	}
	return "the boundary does not allow it: " + verdict.Result.Describe()
}

type verdictGroup struct {
	layer    string
	role     string
	verdicts []Verdict
}

// groupVerdicts orders the verdicts by layer, then by the roles of RolesOfLayer.
func groupVerdicts(table permtable.Table, verdicts []Verdict) []verdictGroup {
	var groups []verdictGroup
	for _, layer := range permtable.Layers {
		for _, role := range permtable.RolesOfLayer(layer) {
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
