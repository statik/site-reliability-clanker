package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

const denied403 = "Apply stopped: Error 403: the account does not have storage.objects.create access"

func TestQuestionsRouteToTheIntentInOrder(t *testing.T) {
	tests := map[string]string{
		"Why did this apply fail, in two sentences?": "failure",
		"What error did the plan give?":              "failure",
		"Something went wrong, what?":                "failure",
		"Was the apply denied?":                      "failure",
		"Why did the apply take so long?":            "duration",
		"how long did the apply take":                "duration",
		"Why did the upgrade take longer?":           "duration",
		"Is anything waiting on me?":                 "waiting",
		"What does this change do?":                  "",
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

func failedAgent(t *testing.T, model LLM) *Agent {
	t.Helper()
	a := roleAgent(t, model)
	if _, err := a.DB.Exec(`UPDATE work_items SET state = 'Failed', title = 'Upgrade'
		WHERE id = 'WI-0001'`); err != nil {
		t.Fatal(err)
	}
	return a
}

func appendEvent(t *testing.T, a *Agent, e audit.Event) {
	t.Helper()
	e.WorkItem = "WI-0001"
	if _, err := a.Audit.Append(e); err != nil {
		t.Fatal(err)
	}
}

func askInput(t *testing.T, a *Agent, model *inputRecorder, question string) string {
	t.Helper()
	if _, err := a.Ask(context.Background(), "carol", "WI-0001", question); err != nil {
		t.Fatal(err)
	}
	if len(model.inputs) != 1 {
		t.Fatalf("the model got %d requests, want 1", len(model.inputs))
	}
	return model.inputs[0][0]
}

func TestFailureQuestionGetsTheErrorOfTheJob(t *testing.T) {
	model := &inputRecorder{}
	a := failedAgent(t, model)
	appendEvent(t, a, audit.Event{Type: "apply.error", Actor: "orchestrator", Summary: denied403})
	appendEvent(t, a, audit.Event{Type: "apply.failed", Actor: "runner", Layer: "data",
		Summary: "Apply of data failed", Data: map[string]any{"error": "exit status 1"}})
	input := askInput(t, a, model, "Why did this apply fail, in two sentences?")
	for _, want := range []string{"storage.objects.create", "apply.failed", "layer data",
		"exit status 1", "state Failed"} {
		if !strings.Contains(input, want) {
			t.Errorf("the grounding lacks %q: %s", want, input)
		}
	}
	if strings.Contains(input, "spent") {
		t.Errorf("the grounding has the time in each state: %s", input)
	}
}

func TestFailureQuestionWithoutAnErrorSaysSo(t *testing.T) {
	model := &inputRecorder{}
	a := roleAgent(t, model)
	input := askInput(t, a, model, "Did anything fail?")
	if !strings.Contains(input, "has an error on record") {
		t.Errorf("the grounding does not say that no error is on record: %s", input)
	}
}

func TestFailureGroundingScrubsSecretsOfAnError(t *testing.T) {
	model := &inputRecorder{}
	a := failedAgent(t, model)
	appendEvent(t, a, audit.Event{Type: "apply.failed", Actor: "runner", Layer: "data",
		Summary: "Apply of data failed",
		Data:    map[string]any{"error": "login failed with password=err-pw-8841 on host"}})
	input := askInput(t, a, model, "What error did the apply give?")
	if strings.Contains(input, "err-pw-8841") {
		t.Errorf("the secret reached the model: %s", input)
	}
	if !strings.Contains(input, "login failed") {
		t.Errorf("the text around the secret is lost: %s", input)
	}
}

func TestFailureGroundingKeepsTheNewestEventsInOrder(t *testing.T) {
	a := failedAgent(t, Replay{})
	for i := 0; i < maxFailureEvents+3; i++ {
		appendEvent(t, a, audit.Event{Type: "apply.error", Actor: "orchestrator",
			Summary: "Apply stopped: error number " + string(rune('A'+i))})
	}
	g, err := a.gatherFailure("WI-0001")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(g.lines, "\n")
	if strings.Contains(text, "number A") || strings.Contains(text, "number C") {
		t.Errorf("the oldest events are not cut: %s", text)
	}
	if strings.Index(text, "number D") > strings.Index(text, "number K") {
		t.Errorf("the events are not in time order: %s", text)
	}
	if len(g.citations) != maxFailureEvents+1 {
		t.Errorf("citations = %d, want %d", len(g.citations), maxFailureEvents+1)
	}
}

func TestWorkItemGroundingOfAFailedItemHasTheLatestError(t *testing.T) {
	tests := map[string]struct {
		state string
		want  bool
	}{
		"failed":      {"Failed", true},
		"needs human": {"NeedsHuman", true},
		"done":        {"Done", false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			a := failedAgent(t, Replay{})
			if _, err := a.DB.Exec(`UPDATE work_items SET state = $1`, test.state); err != nil {
				t.Fatal(err)
			}
			appendEvent(t, a, audit.Event{Type: "apply.error", Actor: "orchestrator",
				Summary: "Apply stopped: first"})
			appendEvent(t, a, audit.Event{Type: "apply.error", Actor: "orchestrator",
				Summary: denied403})
			g, err := a.gatherWorkItem("WI-0001")
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Join(g.lines, "\n")
			if got := strings.Contains(text, "Latest error: ") &&
				strings.Contains(text, "storage.objects.create"); got != test.want {
				t.Errorf("latest error in grounding = %v, want %v: %s", got, test.want, text)
			}
			if strings.Contains(text, "first") {
				t.Errorf("the grounding has an older error: %s", text)
			}
		})
	}
}

func TestReplayAnswerOfAFailureReadsAsRecords(t *testing.T) {
	a := failedAgent(t, Replay{})
	appendEvent(t, a, audit.Event{Type: "apply.error", Actor: "orchestrator", Summary: denied403})
	entry, err := a.Ask(context.Background(), "carol", "WI-0001", "Why did the apply fail?")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(entry.Body, "WI-0001 Upgrade is in state Failed") ||
		!strings.Contains(entry.Body, "storage.objects.create") {
		t.Errorf("the answer does not give the state and the error: %s", entry.Body)
	}
	if len(entry.Citations) != 2 {
		t.Errorf("citations = %v, want the work item and the event", entry.Citations)
	}
}
