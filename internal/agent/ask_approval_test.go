package agent

import (
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

func TestApprovalQuestionsRouteAfterFailureAndBeforeDuration(t *testing.T) {
	tests := map[string]string{
		"Why did this work item finish without an approval?": "approval",
		"Why did it run without a person to approve it?":     "approval",
		"Why no approval for WI-0001?":                       "approval",
		"What tier is this work item?":                       "approval",
		"Was it allowed to run alone?":                       "approval",
		"Who approved the change?":                           "changes",
		"Is anything waiting on me?":                         "waiting",
		"Why did the apply fail?":                            "failure",
		"Was the apply denied?":                              "failure",
		"Why did the approved apply fail?":                   "failure",
		"Was the approval refused?":                          "failure",
		"Why did the apply take so long?":                    "duration",
		"Why did the upgrade take longer?":                   "duration",
		"Is the backup fresh?":                               "restore",
	}
	for question, want := range tests {
		t.Run(question, func(t *testing.T) {
			got, _ := matchIntent(question)
			if got.name != want {
				t.Errorf("intent = %q, want %q", got.name, want)
			}
		})
	}
}

const insertApproval = `INSERT INTO approvals (work_item, approver, decision, comment,
	commit_sha, plan_hashes, at) VALUES ('WI-0001', 'dana', 'approve', '', '', '{}', 'then')`

func doneAgent(t *testing.T, tier, rule string) *Agent {
	t.Helper()
	a := roleAgent(t, Replay{})
	if err := a.Forge.Seed(orchestrator.RunbooksRepo, packtest.Runbooks(t),
		"Seed runbooks"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(`UPDATE work_items SET state = 'Done', title = 'Upgrade',
		tier = $1, tier_rule = $2, updated_at = '2026-03-01T12:00:00Z'
		WHERE id = 'WI-0001'`, tier, rule); err != nil {
		t.Fatal(err)
	}
	return a
}

func approvalText(t *testing.T, a *Agent, workItem string) string {
	t.Helper()
	g, err := a.gatherApproval(workItem)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(g.lines, "\n")
}

func wantParts(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, want := range parts {
		if !strings.Contains(text, want) {
			t.Errorf("the grounding lacks %q: %s", want, text)
		}
	}
}

func TestApprovalGroundingSaysATierZeroItemNeededNoApproval(t *testing.T) {
	a := doneAgent(t, "T0", "no-changes")
	wantParts(t, approvalText(t, a, "WI-0001"), "tier T0 by rule no-changes",
		"needs no approval", "No decision of a person is on record")
}

func TestApprovalGroundingNamesTheApproverAndScrubsTheComment(t *testing.T) {
	a := doneAgent(t, "T2", "some-rule")
	if _, err := a.DB.Exec(insertApproval); err != nil {
		t.Fatal(err)
	}
	appendEvent(t, a, audit.Event{Type: "approval.recorded", Actor: "dana",
		Summary: "Upgrade: approve by Dana",
		Data: map[string]any{"decision": "approve",
			"comment": "ok, password=appr-pw-5521 is rotated"}})
	text := approvalText(t, a, "WI-0001")
	wantParts(t, text, "tier T2", "needs 1 approval", "role approver or admin",
		"dana gave the decision approve", "Approvals that count now: 1, by dana")
	if strings.Contains(text, "appr-pw-5521") || !strings.Contains(text, "is rotated") {
		t.Errorf("the comment is not scrubbed in place: %s", text)
	}
}

func TestApprovalGroundingSaysARefusedDecisionAndARollback(t *testing.T) {
	a := doneAgent(t, "T2", "some-rule")
	if _, err := a.DB.Exec(`UPDATE work_items SET rollback_of = 'WI-0000'
		WHERE id = 'WI-0001'`); err != nil {
		t.Fatal(err)
	}
	appendEvent(t, a, audit.Event{Type: "approval.refused", Actor: "eve",
		Summary: "Decision refused", Data: map[string]any{"decision": "approve",
			"reason": "eve has role viewer and cannot decide"}})
	wantParts(t, approvalText(t, a, "WI-0001"), "eve tried to approve", "role viewer",
		"rollback of WI-0000")
}

func TestApprovalGroundingForAMissingWorkItemIsAnError(t *testing.T) {
	a := doneAgent(t, "T0", "no-changes")
	if _, err := a.gatherApproval("WI-9999"); err == nil {
		t.Error("a missing work item gave no error")
	}
}

func TestApprovalGroundingWithoutAWorkItemListsDoneWorkWithoutApproval(t *testing.T) {
	a := doneAgent(t, "T0", "no-changes")
	wantParts(t, approvalText(t, a, ""), "WI-0001", "ended Done", "no approval",
		"tier T0 by rule no-changes")
	if _, err := a.DB.Exec(insertApproval); err != nil {
		t.Fatal(err)
	}
	if text := approvalText(t, a, ""); strings.Contains(text, "WI-0001") {
		t.Errorf("an approved work item is in the list: %s", text)
	}
}
