package iampolicy

import (
	"fmt"
	"strings"
)

// operator is a parsed condition operator, such as ForAnyValue:StringNotLikeIfExists.
type operator struct {
	// set is "", "anyvalue" or "allvalues": the qualifier for keys with many values.
	set      string
	null     bool
	negated  bool
	ifExists bool
	match    func(pattern, value string) bool
}

// operatorMatches are the operators that the evaluator implements, without the Not, the
// IfExists and the set qualifier. Others (numeric, date and IP operators) are refused, so
// that a policy that uses them cannot pass the check by accident.
var operatorMatches = map[string]func(pattern, value string) bool{
	"StringEquals":           func(p, v string) bool { return p == v },
	"StringEqualsIgnoreCase": strings.EqualFold,
	"StringLike":             func(p, v string) bool { return wildcardMatch(p, v, false) },
	"ArnEquals":              func(p, v string) bool { return wildcardMatch(p, v, false) },
	"ArnLike":                func(p, v string) bool { return wildcardMatch(p, v, false) },
	"Bool":                   strings.EqualFold,
}

func parseOperator(name string) (operator, error) {
	op := operator{}
	base := name
	for prefix, set := range map[string]string{"ForAnyValue:": "anyvalue",
		"ForAllValues:": "allvalues"} {
		if strings.HasPrefix(base, prefix) {
			op.set, base = set, strings.TrimPrefix(base, prefix)
		}
	}
	if trimmed, found := strings.CutSuffix(base, "IfExists"); found {
		op.ifExists, base = true, trimmed
	}
	if base == "Null" {
		op.null = true
		return op, nil
	}
	if positive, found := negatedForm(base); found {
		op.negated, base = true, positive
	}
	match, found := operatorMatches[base]
	if !found {
		return operator{}, fmt.Errorf("the condition operator %s is not implemented", name)
	}
	op.match = match
	return op, nil
}

// negatedForm returns the positive operator of a negated one: StringNotEquals gives
// StringEquals, ArnNotLike gives ArnLike.
func negatedForm(base string) (string, bool) {
	for _, family := range []string{"String", "Arn"} {
		if rest, found := strings.CutPrefix(base, family+"Not"); found {
			return family + rest, true
		}
	}
	return base, false
}

// holds evaluates the condition against a request context with keys in lower case. It also
// tells whether the context has the key.
func (c Condition) holds(context map[string][]string) (bool, bool, error) {
	op, err := parseOperator(c.Operator)
	if err != nil {
		return false, false, err
	}
	values, present := context[strings.ToLower(c.Key)]
	if op.null {
		if len(c.Values) != 1 {
			return false, present, fmt.Errorf("Null on %s needs one value", c.Key)
		}
		return present != strings.EqualFold(c.Values[0], "true"), present, nil
	}
	if !present {
		return op.whenAbsent(), false, nil
	}
	if op.set == "" && len(values) != 1 {
		return false, true, fmt.Errorf("%s tests %s, which has %d values in the request; "+
			"use ForAnyValue or ForAllValues", c.Operator, c.Key, len(values))
	}
	return op.holds(c.Values, values), true, nil
}

// whenAbsent is the result of the operator for a key that the request does not have.
func (op operator) whenAbsent() bool {
	switch {
	case op.ifExists, op.set == "allvalues":
		return true
	case op.set == "anyvalue":
		return false
	}
	return op.negated
}

// holds compares the values of the request with the values of the policy.
func (op operator) holds(policyValues, requestValues []string) bool {
	matchesPolicy := func(value string) bool {
		for _, pattern := range policyValues {
			if op.match(pattern, value) {
				return true
			}
		}
		return false
	}
	// A negated operator holds for a value that matches no policy value.
	passes := func(value string) bool { return matchesPolicy(value) != op.negated }
	if op.set == "allvalues" {
		for _, value := range requestValues {
			if !passes(value) {
				return false
			}
		}
		return true
	}
	for _, value := range requestValues {
		if passes(value) {
			return true
		}
	}
	return false
}
