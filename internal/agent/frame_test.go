package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// leakyText has the two forms of issue #51: a named secret at the end of a line, before
// the next line, and a secret in quotes. In the JSON of a frame the line end is the two
// characters \n and the quote has a backslash, so a scrubber that reads the JSON took the
// start of the next line and missed the quoted value.
const leakyText = "+ADMIN_KEY=frame-key-4410\n+replicas = 3\n+login --password \"frame-pw-5521\""

// scrubbedLeakyText is leakyText as the model must read it.
const scrubbedLeakyText = "+ADMIN_KEY=[REDACTED]\n+replicas = 3\n+login --password \"[REDACTED]\""

var leakySecrets = []string{"frame-key-4410", "frame-pw-5521", "frame-q-7731"}

// inputRecorder is a model that keeps the user messages of each request. Its first answer
// is first, and each other answer is "{}".
type inputRecorder struct {
	inputs [][]string
	first  ChatMessage
}

func (*inputRecorder) Mode() string { return "test" }

func (r *inputRecorder) Complete(_ context.Context, req Request) (Response, error) {
	var inputs []string
	for _, message := range req.Messages {
		if message.Role == "user" {
			inputs = append(inputs, message.Content)
		}
	}
	r.inputs = append(r.inputs, inputs)
	answer := ChatMessage{Role: "assistant", Content: "{}"}
	if len(r.inputs) == 1 && r.first.Role != "" {
		answer = r.first
	}
	return Response{Model: "test-model", Message: answer}, nil
}

// roleAgent is an agent for each role with the model, an audit log and the work item WI-0001
// of the local environment, whose title is leakyText.
func roleAgent(t *testing.T, model LLM) *Agent {
	t.Helper()
	a := agentWithDataLayer(t)
	a.Clock, a.LLM = fixedClock{}, model
	a.Audit = audit.New(a.DB, a.Clock)
	a.Orch.Audit, a.Orch.Clock = a.Audit, a.Clock
	if _, err := a.DB.Exec(`INSERT INTO work_items (id, title, kind, env, state, trigger,
		created_at, updated_at) VALUES ('WI-0001', $1, 'change', 'local', 'Drafting', 'test',
		'then', 'then')`, leakyText); err != nil {
		t.Fatal(err)
	}
	return a
}

// frameStrings returns each string of the frame of a user message, or false when the
// frame is not one JSON value.
func frameStrings(input string) ([]string, bool) {
	_, data, opened := strings.Cut(input, "<data>")
	data, closed := strings.CutSuffix(data, "</data>")
	var value any
	if !opened || !closed || json.Unmarshal([]byte(data), &value) != nil {
		return nil, false
	}
	return appendStrings(nil, value), true
}

// appendStrings appends each string of a decoded JSON value.
func appendStrings(found []string, value any) []string {
	switch v := value.(type) {
	case string:
		return append(found, v)
	case []any:
		for _, item := range v {
			found = appendStrings(found, item)
		}
	case map[string]any:
		for _, item := range v {
			found = appendStrings(found, item)
		}
	}
	return found
}

// checkModelInput fails the test when the input of a role has a secret of leakyText, lost
// the line after the named secret, or has no frame with the scrubbed text in one string.
func checkModelInput(t *testing.T, role, input string) {
	t.Helper()
	for _, secret := range leakySecrets {
		if strings.Contains(input, secret) {
			t.Errorf("%s: the secret %s reached the model: %s", role, secret, input)
		}
	}
	if !strings.Contains(input, `+ADMIN_KEY=[REDACTED]\n+replicas = 3`) {
		t.Errorf("%s: the input lost the line after the secret: %s", role, input)
	}
	found, valid := frameStrings(input)
	if !valid {
		t.Errorf("%s: the frame is not one JSON value: %s", role, input)
		return
	}
	if !slices.ContainsFunc(found, func(s string) bool {
		return strings.Contains(s, scrubbedLeakyText)
	}) {
		t.Errorf("%s: no string of the frame has %q: %s", role, scrubbedLeakyText, input)
	}
}

// Each role scrubs each string of its input before the input is JSON. The model reads the
// line after a named secret, no secret in quotes, and a frame that is one JSON value.
func TestEachRoleGetsEachStringOfItsInputScrubbed(t *testing.T) {
	model := &inputRecorder{}
	a := roleAgent(t, model)
	ctx := context.Background()
	wi := orchestrator.WorkItem{ID: "WI-0001", Title: leakyText, Kind: "change", Env: "local"}
	finding := detect.Finding{Detector: "release", Env: "local", Key: "release:local:9.9.9",
		Title: leakyText}
	// Each role must reach the model. What it does with the answer "{}" does not matter.
	runs := map[string]func(){
		RoleExplainer:    func() { _, _ = a.Explain(ctx, wi, nil) },
		RoleReviewer:     func() { _, _ = a.Review(ctx, wi, nil, "T2") },
		RoleInvestigator: func() { _, _, _ = a.diagnose(ctx, wi, finding, leakyText) },
		RoleAuthor:       func() { _, _ = a.Draft(ctx, finding) },
		"ask": func() {
			_, _ = a.Ask(ctx, "carol", "WI-0001", "Tell me about it, password=frame-q-7731.")
		},
	}
	for role, run := range runs {
		model.inputs = nil
		run()
		if len(model.inputs) != 1 || len(model.inputs[0]) != 1 {
			t.Errorf("%s: the model got the user messages %q, want one request with one",
				role, model.inputs)
			continue
		}
		checkModelInput(t, role, model.inputs[0][0])
	}
}

// The loop of the Author sends its first message again with each request. The scrubber
// reads it once, so the second request has the same text as the first.
func TestTheAuthorLoopScrubsItsFirstMessageOnce(t *testing.T) {
	var call ToolCall
	call.ID, call.Type, call.Function.Name = "call-1", "function", "read_file"
	call.Function.Arguments = `{"repo":"platform-live","path":"missing.tf"}`
	model := &inputRecorder{first: ChatMessage{Role: "assistant", ToolCalls: []ToolCall{call}}}
	a := roleAgent(t, model)
	_, _ = a.Draft(context.Background(), detect.Finding{Env: "local", Key: "k", Title: leakyText})
	if len(model.inputs) != 2 {
		t.Fatalf("the model got %d requests, want two", len(model.inputs))
	}
	first, second := model.inputs[0][0], model.inputs[1][0]
	if second != first {
		t.Errorf("the first message changed between the requests:\n%s\n%s", first, second)
	}
	if !strings.Contains(first, `+ADMIN_KEY=[REDACTED]\n+replicas = 3`) {
		t.Errorf("the first message lost the line after the secret: %s", first)
	}
}
