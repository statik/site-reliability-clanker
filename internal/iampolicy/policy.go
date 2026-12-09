package iampolicy

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Policy is one IAM policy document with the name that a report shows for it.
type Policy struct {
	Name       string
	Statements []Statement
}

// Statement is one statement of an identity policy or a permission boundary.
type Statement struct {
	Sid         string
	Effect      string
	Action      []string
	NotAction   []string
	Resource    []string
	NotResource []string
	Conditions  []Condition
}

// Condition is one test of a Condition block: an operator, a context key and its values.
type Condition struct {
	Operator string
	Key      string
	Values   []string
}

// stringList is a JSON value that is one string or a list of strings. Condition values can
// also be booleans or numbers, which IAM compares as strings.
type stringList []string

func (l *stringList) UnmarshalJSON(data []byte) error {
	var one any
	if err := json.Unmarshal(data, &one); err != nil {
		return err
	}
	items, isList := one.([]any)
	if !isList {
		items = []any{one}
	}
	for _, item := range items {
		switch value := item.(type) {
		case string:
			*l = append(*l, value)
		case bool, float64:
			*l = append(*l, fmt.Sprint(value))
		default:
			return fmt.Errorf("a value must be a string, a boolean or a number, not %T", item)
		}
	}
	return nil
}

type statementJSON struct {
	Sid          string                           `json:"Sid"`
	Effect       string                           `json:"Effect"`
	Action       stringList                       `json:"Action"`
	NotAction    stringList                       `json:"NotAction"`
	Resource     stringList                       `json:"Resource"`
	NotResource  stringList                       `json:"NotResource"`
	Condition    map[string]map[string]stringList `json:"Condition"`
	Principal    json.RawMessage                  `json:"Principal"`
	NotPrincipal json.RawMessage                  `json:"NotPrincipal"`
}

// ParsePolicy reads a policy document. It refuses what the evaluator cannot judge: a
// principal (only resource policies have one) and policy variables such as ${aws:username}.
func ParsePolicy(name, text string) (Policy, error) {
	if strings.Contains(text, "${") {
		return Policy{}, fmt.Errorf("policy %s uses a policy variable; the evaluator does "+
			"not resolve them", name)
	}
	var doc struct {
		Version   string          `json:"Version"`
		Statement json.RawMessage `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return Policy{}, fmt.Errorf("policy %s is not valid JSON: %w", name, err)
	}
	raw, err := statementList(doc.Statement)
	if err != nil {
		return Policy{}, fmt.Errorf("policy %s: %w", name, err)
	}
	policy := Policy{Name: name}
	for i, item := range raw {
		statement, err := item.statement()
		if err != nil {
			return Policy{}, fmt.Errorf("policy %s, statement %d (%s): %w", name, i, item.Sid, err)
		}
		policy.Statements = append(policy.Statements, statement)
	}
	if len(policy.Statements) == 0 {
		return Policy{}, fmt.Errorf("policy %s has no statement", name)
	}
	return policy, nil
}

// statementList reads the Statement element, which is one object or a list of objects.
func statementList(data json.RawMessage) ([]statementJSON, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("the policy has no Statement element")
	}
	var list []statementJSON
	if err := json.Unmarshal(data, &list); err == nil {
		return list, nil
	}
	var one statementJSON
	if err := json.Unmarshal(data, &one); err != nil {
		return nil, fmt.Errorf("the Statement element is not an object or a list: %w", err)
	}
	return []statementJSON{one}, nil
}

func (s statementJSON) statement() (Statement, error) {
	if len(s.Principal) > 0 || len(s.NotPrincipal) > 0 {
		return Statement{}, fmt.Errorf("an identity policy has no Principal")
	}
	if s.Effect != "Allow" && s.Effect != "Deny" {
		return Statement{}, fmt.Errorf("Effect must be Allow or Deny, not %q", s.Effect)
	}
	if (len(s.Action) == 0) == (len(s.NotAction) == 0) {
		return Statement{}, fmt.Errorf("give Action or NotAction, not both or neither")
	}
	if (len(s.Resource) == 0) == (len(s.NotResource) == 0) {
		return Statement{}, fmt.Errorf("give Resource or NotResource, not both or neither")
	}
	return Statement{Sid: s.Sid, Effect: s.Effect, Action: s.Action, NotAction: s.NotAction,
		Resource: s.Resource, NotResource: s.NotResource,
		Conditions: conditionsOf(s.Condition)}, nil
}

// conditionsOf flattens a Condition block into its tests, in a fixed order.
func conditionsOf(block map[string]map[string]stringList) []Condition {
	var conditions []Condition
	for _, operator := range sortedKeys(block) {
		for _, key := range sortedKeys(block[operator]) {
			conditions = append(conditions, Condition{Operator: operator, Key: key,
				Values: slices.Clone(block[operator][key])})
		}
	}
	return conditions
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// label names a statement in a report: its Sid, or its position when it has none.
func (s Statement) label(index int) string {
	if s.Sid != "" {
		return s.Sid
	}
	return fmt.Sprintf("statement %d", index)
}
