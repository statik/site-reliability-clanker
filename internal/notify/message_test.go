package notify

import (
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

// The warnings of the rehearsal of the permissions reach the request for approval, both as
// the core writes the event and as it reads back from the audit log.
func TestAnApprovalRequestCarriesThePermissionWarnings(t *testing.T) {
	warning := "Layer 10-network: This apply would be refused: ec2:CreateVpc on " +
		"arn:aws:ec2:eu-west-1:111122223333:vpc/* by a service control policy of the " +
		"organization"
	n := New(nil, nil, nil, "https://src.example.com", nil, nil)
	for _, warnings := range []any{[]string{warning}, []any{warning}} {
		m := n.message(audit.Event{Type: "approval.requested", WorkItem: "WI-0001",
			Summary: "Approval needed: Deploy", Data: map[string]any{"tier": "T3",
				"permission_warnings": warnings}}, Route{Urgency: "immediate"})
		if !slices.Contains(m.Facts, [2]string{"Warning", warning}) {
			t.Errorf("facts %v, want the warning", m.Facts)
		}
		if !strings.HasSuffix(m.Body, "You cannot approve from this message.") {
			t.Errorf("body %q", m.Body)
		}
	}
	m := n.message(audit.Event{Type: "approval.requested", WorkItem: "WI-0002",
		Data: map[string]any{"tier": "T1"}}, Route{})
	for _, fact := range m.Facts {
		if fact[0] == "Warning" {
			t.Errorf("a request without warnings has the fact %v", fact)
		}
	}
}

// A request for approval of a change that a person proposed with a push names the author
// and the branch, so that the chat and the email show who proposed it.
func TestAnApprovalRequestNamesTheAuthorAndTheBranchOfAProposal(t *testing.T) {
	n := New(nil, nil, nil, "https://src.example.com", nil, nil)
	m := n.message(audit.Event{Type: "approval.requested", WorkItem: "WI-0007",
		Data: map[string]any{"tier": "T2", "author": "Carol Reyes",
			"branch": "propose/replicas", "pr": 4}}, Route{})
	for _, want := range [][2]string{{"Proposed by", "Carol Reyes"},
		{"Branch", "propose/replicas"}} {
		if !slices.Contains(m.Facts, want) {
			t.Errorf("facts %v, want %v", m.Facts, want)
		}
	}
	other := n.message(audit.Event{Type: "approval.requested", WorkItem: "WI-0008",
		Data: map[string]any{"tier": "T2"}}, Route{})
	for _, fact := range other.Facts {
		if fact[0] == "Proposed by" || fact[0] == "Branch" {
			t.Errorf("a request of the core has the fact %v", fact)
		}
	}
}
