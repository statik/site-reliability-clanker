package slacktest_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
)

func call(t *testing.T, base, method, token string) map[string]any {
	t.Helper()
	return callWith(t, base, method, token, "{}")
}

func callWith(t *testing.T, base, method, token, body string) map[string]any {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, base+"/api/"+method, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer := map[string]any{}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// The fake answers each method only with the token of its kind, as Slack does.
func TestTheFakeTakesOnlyTheTokenOfEachMethod(t *testing.T) {
	_, base := slacktest.Start(t, "xoxb-bot", "xapp-app")
	cases := []struct {
		method, token, want string
	}{
		{"auth.test", "xoxb-bot", ""},
		{"auth.test", "xapp-app", "not_allowed_token_type"},
		{"chat.postMessage", "xoxb-other", "invalid_auth"},
		{"apps.connections.open", "xoxb-bot", "not_allowed_token_type"},
		{"apps.connections.open", "xapp-other", "invalid_auth"},
	}
	for _, tc := range cases {
		answer := call(t, base, tc.method, tc.token)
		got, _ := answer["error"].(string)
		if got != tc.want || (tc.want == "") != (answer["ok"] == true) {
			t.Errorf("%s with %s: %v, want the error %q", tc.method, tc.token, answer, tc.want)
		}
	}
	if answer := call(t, base, "auth.test", "xoxb-bot"); answer["team_id"] != slacktest.Team ||
		answer["user_id"] != slacktest.BotUser {
		t.Errorf("auth.test: %v", answer)
	}
	answer := call(t, base, "apps.connections.open", "xapp-app")
	if address, _ := answer["url"].(string); !strings.HasPrefix(address, "ws://") {
		t.Errorf("apps.connections.open: %v", answer)
	}
}

// views.open takes the trigger_id of an envelope that the fake sent, once, as Slack does.
func TestTheFakeOpensAViewOnceWithTheTriggerOfAnEnvelope(t *testing.T) {
	server, base := slacktest.Start(t, "xoxb-bot", "xapp-app")
	address, _ := call(t, base, "apps.connections.open", "xapp-app")["url"].(string)
	ws, _, err := websocket.Dial(t.Context(), address, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err := ws.Read(t.Context()); err != nil {
		t.Fatalf("read the hello: %v", err)
	}
	if _, err := server.Send("interactive", map[string]any{"type": "block_actions",
		"trigger_id": "1.2.sent"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ trigger, want string }{
		{"1.2.unknown", "invalid_trigger_id"},
		{"1.2.sent", ""},
		{"1.2.sent", "exchanged_trigger_id"},
	}
	for _, tc := range cases {
		answer := callWith(t, base, "views.open", "xoxb-bot",
			`{"trigger_id":"`+tc.trigger+`","view":{"type":"modal","callback_id":"form"}}`)
		got, _ := answer["error"].(string)
		if got != tc.want || (tc.want == "") != (answer["ok"] == true) {
			t.Errorf("views.open with %s: %v, want the error %q", tc.trigger, answer, tc.want)
		}
	}
	if opened := server.Calls("views.open"); len(opened) != 3 {
		t.Errorf("%d calls of views.open recorded, want 3", len(opened))
	}
}
