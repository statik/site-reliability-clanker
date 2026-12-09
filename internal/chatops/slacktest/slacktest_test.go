package slacktest_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
)

func call(t *testing.T, base, method, token string) map[string]any {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, base+"/api/"+method, strings.NewReader("{}"))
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
