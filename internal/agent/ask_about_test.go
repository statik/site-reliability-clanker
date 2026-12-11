package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

// otherWaiting adds a second work item that waits for approval, which a question about
// WI-0001 must not show.
func otherWaiting(t *testing.T, a *Agent) {
	t.Helper()
	if _, err := a.DB.Exec(`INSERT INTO work_items (id, title, kind, env, state, trigger,
		created_at, updated_at) VALUES ('WI-0002', 'Secret rotation of billing', 'change',
		'local', 'AwaitingApproval', 'test', 'then', 'then')`); err != nil {
		t.Fatal(err)
	}
}

func TestAQuestionAboutAWorkItemShowsNoOtherWork(t *testing.T) {
	model := &inputRecorder{}
	a := failedAgent(t, model)
	otherWaiting(t, a)
	if _, err := a.Ask(context.Background(), "carol", "WI-0001",
		"Is anything waiting on me?"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(model.inputs[0][0], "WI-0002") {
		t.Fatalf("the Ask of the dashboard does not show the waiting work: %s", model.inputs[0][0])
	}
	model.inputs = nil
	if _, err := a.AskAbout(context.Background(), "carol", "WI-0001",
		"Is anything waiting on me?"); err != nil {
		t.Fatal(err)
	}
	input := model.inputs[0][0]
	if strings.Contains(input, "WI-0002") || strings.Contains(input, "billing") {
		t.Errorf("a question about WI-0001 shows another work item: %s", input)
	}
	if !strings.Contains(input, "WI-0001 Upgrade is in state Failed") {
		t.Errorf("a question about WI-0001 lacks its records: %s", input)
	}
}

func TestAQuestionAboutAWorkItemKeepsItsOwnIntents(t *testing.T) {
	model := &inputRecorder{}
	a := failedAgent(t, model)
	appendEvent(t, a, audit.Event{Type: "apply.error", Actor: "orchestrator",
		Summary: denied403})
	if _, err := a.AskAbout(context.Background(), "carol", "WI-0001",
		"Why did this apply fail?"); err != nil {
		t.Fatal(err)
	}
	if input := model.inputs[0][0]; !strings.Contains(input, "storage.objects.create") {
		t.Errorf("the failure question lacks the error of the job: %s", input)
	}
}

func TestAQuestionAboutAWorkItemNeedsOne(t *testing.T) {
	a := failedAgent(t, &inputRecorder{})
	if _, err := a.AskAbout(context.Background(), "carol", "", "What does it do?"); err == nil {
		t.Error("a question about no work item got an answer")
	}
}

func TestAQuestionAboutAWorkItemStopsAtTheDailyCap(t *testing.T) {
	model := &inputRecorder{}
	a := failedAgent(t, model)
	a.DailyBudgetUSD = 1
	if _, err := a.DB.Exec(`INSERT INTO agent_calls (role, work_item, model, mode,
		prompt_tokens, completion_tokens, cost_usd, transcript, at)
		VALUES ('explainer', 'WI-0001', 'm', 'test', 1, 1, 1.5, '{}', $1)`, a.now()); err != nil {
		t.Fatal(err)
	}
	_, err := a.AskAbout(context.Background(), "carol", "WI-0001", "What does it do?")
	var budget *BudgetError
	if !errors.As(err, &budget) || !strings.Contains(err.Error(), "1.00 USD") {
		t.Errorf("error = %v, want the daily cap", err)
	}
	if len(model.inputs) != 0 {
		t.Errorf("the model got %d requests over the cap", len(model.inputs))
	}
}

func TestAQuestionAboutAWorkItemInReplayModeGivesTheRecords(t *testing.T) {
	a := failedAgent(t, Replay{})
	otherWaiting(t, a)
	entry, err := a.AskAbout(context.Background(), "carol", "WI-0001", "What is waiting?")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(entry.Body, "WI-0001 Upgrade is in state Failed") ||
		strings.Contains(entry.Body, "WI-0002") {
		t.Errorf("answer = %q, want the records of WI-0001 only", entry.Body)
	}
	history, err := a.History("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Body != "What is waiting?" || history[0].User != "carol" {
		t.Errorf("the conversation of WI-0001 = %+v, want the question and the answer", history)
	}
}
