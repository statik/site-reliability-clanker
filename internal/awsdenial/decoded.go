package awsdenial

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// decodedMessage is the part of a message of sts:DecodeAuthorizationMessage that a reason
// shows.
type decodedMessage struct {
	Allowed           bool `json:"allowed"`
	ExplicitDeny      bool `json:"explicitDeny"`
	MatchedStatements struct {
		Items []struct {
			StatementID string     `json:"statementId"`
			Effect      string     `json:"effect"`
			Conditions  conditions `json:"conditions"`
		} `json:"items"`
	} `json:"matchedStatements"`
	Context struct {
		Action     string     `json:"action"`
		Resource   string     `json:"resource"`
		Conditions conditions `json:"conditions"`
	} `json:"context"`
}

// conditions are the condition keys of a statement or of the context of a request, each
// with its values.
type conditions struct {
	Items []struct {
		Key    string `json:"key"`
		Values struct {
			Items []struct {
				Value string `json:"value"`
			} `json:"items"`
		} `json:"values"`
	} `json:"items"`
}

// maxRaw is the length of a decoded message that is not JSON that a reason shows.
const maxRaw = 500

// ExplainDecoded writes a decoded authorization failure message: the action and the
// resource, the result, the statements that matched with the keys of their conditions, and
// the context keys that matter.
func ExplainDecoded(decoded string) string {
	var message decodedMessage
	if err := json.Unmarshal([]byte(decoded), &message); err != nil {
		if len(decoded) > maxRaw {
			decoded = decoded[:maxRaw] + "..."
		}
		return "STS decoded the message, and it is not JSON: " + decoded
	}
	action := cmp.Or(message.Context.Action, "the call")
	lines := []string{fmt.Sprintf("AWS refused %s (encoded message, decoded by STS):", action),
		fmt.Sprintf("  %s: %s on %s", message.effect(), action,
			cmp.Or(message.Context.Resource, "no resource"))}
	for _, statement := range message.MatchedStatements.Items {
		line := fmt.Sprintf("    statement %s (%s)",
			cmp.Or(statement.StatementID, "without a Sid"), strings.ToLower(statement.Effect))
		if keys := statement.Conditions.keys(); len(keys) > 0 {
			line += ", with conditions on " + strings.Join(keys, ", ")
		}
		lines = append(lines, line)
	}
	if message.effect() == "implicit deny" && len(message.MatchedStatements.Items) == 0 {
		lines = append(lines, "    no statement allows it")
	}
	lines = append(lines, contextLines(message.Context.Conditions.relevant())...)
	return strings.Join(lines, "\n")
}

// effect is the result of the decoded message in plain words.
func (m decodedMessage) effect() string {
	switch {
	case m.Allowed:
		return "allowed"
	case m.ExplicitDeny:
		return "explicit deny"
	default:
		return "implicit deny"
	}
}

// relevant returns the condition keys that a reason shows, each with its values.
func (c conditions) relevant() map[string]string {
	context := map[string]string{}
	for _, item := range c.Items {
		if !relevantRequestKey(item.Key) {
			continue
		}
		values := []string{}
		for _, value := range item.Values.Items {
			values = append(values, value.Value)
		}
		context[item.Key] = strings.Join(values, ", ")
	}
	return context
}

func (c conditions) keys() []string {
	keys := []string{}
	for _, item := range c.Items {
		keys = append(keys, item.Key)
	}
	return slices.Compact(slices.Sorted(slices.Values(keys)))
}
