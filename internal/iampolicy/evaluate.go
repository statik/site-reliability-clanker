// Package iampolicy evaluates IAM identity policies and permission boundaries offline, as
// IAM decides a call of a principal of the account. The check of the permission table
// (scripts/verify/permaudit) and the rehearsal of a plan (package permtable) use it.
package iampolicy

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// RolePolicies are the policies that decide a call of a role: its identity policies (inline
// and attached) and its permission boundary.
type RolePolicies struct {
	Identity []Policy
	Boundary *Policy
}

// Decision is the result of an evaluation, with the names that SimulatePrincipalPolicy uses.
type Decision string

const (
	Allowed      Decision = "allowed"
	ExplicitDeny Decision = "explicitDeny"
	ImplicitDeny Decision = "implicitDeny"
)

// StatementRef names a statement of a policy.
type StatementRef struct {
	Policy    string
	Statement string
}

func (r StatementRef) String() string {
	return r.Policy + " / " + r.Statement
}

// Result is the decision for one call, with the statements that made it.
type Result struct {
	Decision Decision
	// DeniedBy are the Deny statements that match the call, in the identity policies and the
	// boundary.
	DeniedBy []StatementRef
	// AllowedBy are the Allow statements of the identity policies that match the call.
	AllowedBy []StatementRef
	// BoundaryAllows is true when an Allow statement of the boundary matches the call, or
	// when the role has no boundary.
	BoundaryAllows bool
	// Unmodeled names each statement that matches the action and the resource, and whose
	// conditions were decided by a context key that the call neither sets nor lists as absent.
	Unmodeled []string
}

// Call is one action on one resource, with the request context. The keys of Context and
// Absent are in lower case: IAM compares the names of context keys without case.
type Call struct {
	Action   string
	Resource string
	Context  map[string][]string
	Absent   map[string]bool
}

// NewCall builds a call from a request context with keys in any case.
func NewCall(action, resource string, context map[string][]string, absent []string) Call {
	call := Call{Action: action, Resource: resource, Context: map[string][]string{},
		Absent: map[string]bool{}}
	for key, values := range context {
		call.Context[strings.ToLower(key)] = values
	}
	for _, key := range absent {
		call.Absent[strings.ToLower(key)] = true
	}
	return call
}

// Evaluate decides a call as IAM does for a principal of the account: an explicit Deny in
// any policy refuses it, and otherwise it needs an Allow in an identity policy and in the
// boundary. Resource policies, session policies and service control policies are not part
// of the evaluation.
func Evaluate(policies RolePolicies, call Call) (Result, error) {
	result := Result{BoundaryAllows: policies.Boundary == nil}
	for _, policy := range policies.Identity {
		if err := result.add(policy, call, false); err != nil {
			return Result{}, err
		}
	}
	if policies.Boundary != nil {
		if err := result.add(*policies.Boundary, call, true); err != nil {
			return Result{}, err
		}
	}
	switch {
	case len(result.DeniedBy) > 0:
		result.Decision = ExplicitDeny
	case len(result.AllowedBy) > 0 && result.BoundaryAllows:
		result.Decision = Allowed
	default:
		result.Decision = ImplicitDeny
	}
	return result, nil
}

// add records the statements of one policy that apply to the call.
func (r *Result) add(policy Policy, call Call, boundary bool) error {
	for i, statement := range policy.Statements {
		if !statement.matches(call.Action, call.Resource) {
			continue
		}
		ref := StatementRef{Policy: policy.Name, Statement: statement.label(i)}
		applies, missing, err := statement.conditionsHold(call)
		if err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		if missing != "" {
			r.Unmodeled = append(r.Unmodeled, fmt.Sprintf("%s tests %s", ref, missing))
		}
		switch {
		case !applies:
		case statement.Effect == "Deny":
			r.DeniedBy = append(r.DeniedBy, ref)
		case boundary:
			r.BoundaryAllows = true
		default:
			r.AllowedBy = append(r.AllowedBy, ref)
		}
	}
	return nil
}

// matches tells whether the statement names the action and the resource.
func (s Statement) matches(action, resource string) bool {
	actionMatch := matchAny(s.Action, action, true)
	if len(s.NotAction) > 0 {
		actionMatch = !matchAny(s.NotAction, action, true)
	}
	resourceMatch := matchAny(s.Resource, resource, false)
	if len(s.NotResource) > 0 {
		resourceMatch = !matchAny(s.NotResource, resource, false)
	}
	return actionMatch && resourceMatch
}

// conditionOutcome is the result of one condition: whether it holds, and whether the call
// left its key unset without listing it as absent.
type conditionOutcome struct {
	key       string
	ok        bool
	unmodeled bool
}

// conditionsHold tells whether all conditions of the statement are true. When the outcome
// depends on a key that the call does not set and does not list as absent, missing names
// that key.
func (s Statement) conditionsHold(call Call) (bool, string, error) {
	outcomes := make([]conditionOutcome, 0, len(s.Conditions))
	for _, condition := range s.Conditions {
		ok, present, err := condition.holds(call.Context)
		if err != nil {
			return false, "", err
		}
		unmodeled := !present && !call.Absent[strings.ToLower(condition.Key)]
		outcomes = append(outcomes, conditionOutcome{key: condition.Key, ok: ok,
			unmodeled: unmodeled})
	}
	holds := true
	for _, outcome := range outcomes {
		holds = holds && outcome.ok
	}
	return holds, decidingMissing(outcomes, holds), nil
}

// decidingMissing names the unset keys that decided the outcome of the conditions. When the
// conditions hold, those are the unset keys whose test held. When they fail, those are the
// unset keys whose test failed, unless a test of a key that the call sets failed as well.
func decidingMissing(outcomes []conditionOutcome, holds bool) string {
	var keys []string
	for _, outcome := range outcomes {
		if !holds && !outcome.ok && !outcome.unmodeled {
			return ""
		}
		if outcome.ok == holds && outcome.unmodeled {
			keys = append(keys, outcome.key)
		}
	}
	return strings.Join(keys, ", ")
}

func matchAny(patterns []string, value string, foldCase bool) bool {
	for _, pattern := range patterns {
		if wildcardMatch(pattern, value, foldCase) {
			return true
		}
	}
	return false
}

// patterns holds the compiled form of each IAM pattern that an evaluation used. The core
// rehearses the plans of several work items at once.
var patterns sync.Map

// wildcardMatch matches a value against an IAM pattern, where * matches any run of
// characters and ? matches one character.
func wildcardMatch(pattern, value string, foldCase bool) bool {
	flags := "(?s)"
	if foldCase {
		flags = "(?is)"
	}
	expr := flags + "^" + wildcards.Replace(regexp.QuoteMeta(pattern)) + "$"
	compiled, found := patterns.Load(expr)
	if !found {
		compiled, _ = patterns.LoadOrStore(expr, regexp.MustCompile(expr))
	}
	return compiled.(*regexp.Regexp).MatchString(value)
}

// wildcards turns the quoted wildcards of an IAM pattern into their regular expressions.
var wildcards = strings.NewReplacer(`\*`, ".*", `\?`, ".")

// Describe says why a call has its decision.
func (r Result) Describe() string {
	switch r.Decision {
	case ExplicitDeny:
		refs := make([]string, 0, len(r.DeniedBy))
		for _, ref := range r.DeniedBy {
			refs = append(refs, ref.String())
		}
		return "explicit deny by " + strings.Join(refs, "; ")
	case ImplicitDeny:
		if len(r.AllowedBy) > 0 {
			return "implicit deny: the permission boundary allows it nowhere"
		}
		if r.BoundaryAllows {
			return "implicit deny: no identity policy allows it (the boundary does)"
		}
		return "implicit deny: no identity policy and not the boundary allow it"
	}
	return "allowed"
}
