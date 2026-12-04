package permtable

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// Rehearsal is what the IAM simulator says about the calls that the apply of a plan makes,
// for the applier role of its layer. The core keeps it with the plan and shows it before
// the approval. It never blocks an approval: the simulator can be wrong, both ways.
type Rehearsal struct {
	// Role is the identity of the role: applier-<layer>.
	Role string `json:"role"`
	// Calls is the number of calls that the simulator got.
	Calls int `json:"calls"`
	// Refusals are the calls that the simulator refuses, and the calls that a policy that
	// the simulation leaves out denies on their own resource (leftout.go), each once.
	Refusals []Refusal `json:"refusals,omitempty"`
	// Unchecked are the AWS resource types of the plan that no entry of the table covers.
	Unchecked []string `json:"unchecked,omitempty"`
	// Guessed are the actions of the rehearsal whose ARN the table only guesses: AWS may test
	// them on another ARN than the simulator got, so a rehearsal without a refusal does not
	// show that they pass.
	Guessed []string `json:"guessed,omitempty"`
	// Error says why the rehearsal did not run or did not finish.
	Error string `json:"error,omitempty"`
}

// Refusal is one call that the rehearsal refuses.
type Refusal struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	// By names what refuses the call: a statement, the permission boundary, the service
	// control policies of the organization, or no statement that allows it.
	By string `json:"by"`
	// Text is the sentence for the approver.
	Text string `json:"text"`
}

// Rehearser rehearses the applies of the plans of one environment.
type Rehearser struct {
	Simulator Simulator
	Vars      Vars
	// RequiredTags are the tags that the organization requires on each create: the variable
	// required_tags of the layers.
	RequiredTags map[string]string
	// Context are context keys that each call has, such as aws:RequestedRegion.
	Context map[string]string
}

// Rehearse asks the simulator about the calls that the apply of the changes in the layer
// makes with the applier role of the layer.
func (r Rehearser) Rehearse(ctx context.Context, table Table, layer string,
	changes []Change) Rehearsal {
	role := "applier-" + layer
	entries, unchecked := table.ApplyEntries(layer, changes)
	rehearsal := Rehearsal{Role: role, Unchecked: unchecked}
	requests, err := entries.Requests(r.Vars, r.RequiredTags)
	if err != nil {
		rehearsal.Error = err.Error()
		return rehearsal
	}
	requests = slices.DeleteFunc(requests, func(q Request) bool { return q.Role != role })
	requests = AddContext(requests, r.Context)
	rehearsal.Calls = len(requests)
	rehearsal.Guessed = guessedActions(entries, requests)
	rehearsal.Refusals, rehearsal.Error = refusals(entries,
		r.Simulator.Run(ctx, entries, requests))
	leftOut, problem := r.leftOutRefusals(ctx, entries, requests)
	for _, refusal := range leftOut {
		rehearsal.Refusals = appendRefusal(rehearsal.Refusals, refusal)
	}
	rehearsal.Error = strings.Join(slices.DeleteFunc([]string{rehearsal.Error, problem},
		func(text string) bool { return text == "" }), "; ")
	return rehearsal
}

// appendRefusal adds a refusal whose text the list does not have yet.
func appendRefusal(found []Refusal, refusal Refusal) []Refusal {
	if slices.ContainsFunc(found, func(r Refusal) bool { return r.Text == refusal.Text }) {
		return found
	}
	return append(found, refusal)
}

// refusals returns the refusals of the verdicts, each text once, and an error text when
// IAM did not answer for some calls.
func refusals(table Table, verdicts []LiveVerdict) ([]Refusal, string) {
	found := []Refusal{}
	var failed []LiveVerdict
	for _, verdict := range verdicts {
		switch verdict.Outcome {
		case Fail, KnownGap:
			found = appendRefusal(found, refusalOf(table.Entries[verdict.Request.Entry], verdict))
		case SimulationError:
			failed = append(failed, verdict)
		}
	}
	if len(failed) == 0 {
		return found, ""
	}
	return found, fmt.Sprintf("IAM did not answer for %d of the calls: %s", len(failed),
		failed[0].Err)
}

func refusalOf(entry Entry, verdict LiveVerdict) Refusal {
	request := verdict.Request
	by := DecidedBy(verdict.Result)
	text := fmt.Sprintf("This apply would be refused: %s on %s by %s", request.Action,
		request.Resource, by)
	if missing := verdict.Result.MissingContextValues; len(missing) > 0 {
		text += fmt.Sprintf(". The simulation lacked the context keys %s, so AWS can decide "+
			"otherwise", strings.Join(missing, ", "))
	}
	if entry.Gap != "" {
		text += ". The table knows this gap: " + entry.Gap
	}
	return Refusal{Action: request.Action, Resource: request.Resource, By: by, Text: text}
}

// DecidedBy names what refuses a call in a result of the simulator: the statements that
// deny it, the service control policies of the organization, the permission boundary of
// the role, or no statement that allows it.
func DecidedBy(result types.EvaluationResult) string {
	statements := matchedStatements(result.MatchedStatements)
	if result.EvalDecision == types.PolicyEvaluationDecisionTypeExplicitDeny && statements != "" {
		return statements
	}
	if reported, allowed := OrganizationsDecision(result); reported && !allowed {
		return "a service control policy of the organization"
	}
	if reported, allowed := BoundaryDecision(result); reported && !allowed {
		return "the permission boundary of the role"
	}
	if statements != "" {
		return statements
	}
	return "no statement: no policy of the role allows it"
}

// matchedStatements names the statements, as "the statement at line 3, column 5 of the
// policy scope (role)".
func matchedStatements(statements []types.Statement) string {
	var names []string
	for _, statement := range statements {
		place := "a statement"
		if statement.StartPosition != nil {
			place = fmt.Sprintf("the statement at line %d, column %d",
				statement.StartPosition.Line, statement.StartPosition.Column)
		}
		names = append(names, fmt.Sprintf("%s of the policy %s (%s)", place,
			aws.ToString(statement.SourcePolicyId), statement.SourcePolicyType))
	}
	return strings.Join(names, " and ")
}

// guessedActions returns the actions of the requests whose entry has a guessed form, sorted
// and each once.
func guessedActions(table Table, requests []Request) []string {
	var actions []string
	for _, request := range requests {
		if table.Entries[request.Entry].Form == FormGuessed &&
			!slices.Contains(actions, request.Action) {
			actions = append(actions, request.Action)
		}
	}
	slices.Sort(actions)
	return actions
}
