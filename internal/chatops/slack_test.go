package chatops

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/notify"
)

// linkedSlack returns a world where alice is linked in Slack and a tier T2 change waits,
// so that a click that gets through would approve.
func linkedSlack(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.workItem("WI-0001", "T2")
	w.announce(w.slack, "WI-0001")
	w.link(w.slack, "alice", "WI-0001")
	return w
}

func TestSlackAnswersOnlyThePersonWhoClicked(t *testing.T) {
	w := newWorld(t)
	w.workItem("WI-0001", "T2")
	w.announce(w.slack, "WI-0001")
	w.click(w.slack, "alice", "WI-0001", "approve")
	answer := w.slack.server.Calls("response")[0]
	// Without these two fields the answer could take the place of the request for everybody.
	if answer.Body["response_type"] != "ephemeral" || answer.Body["replace_original"] != false {
		t.Errorf("the private answer is not ephemeral or replaces the request: %v", answer.Body)
	}
	if answer.Token != "" {
		t.Error("the response_url got a token")
	}
	if n := len(w.slack.closed()); n != 0 {
		t.Errorf("a click with no link changed the request %d times", n)
	}
}

func TestSlackIgnoresAnEnvelopeThatIsNoDecision(t *testing.T) {
	w := linkedSlack(t)
	answers := len(w.slack.answers())
	for _, envelope := range []struct {
		kind    string
		payload any
	}{
		// The link button also sends a payload.
		{"interactive", w.slack.payload("alice", "clanker_open", "WI-0001")},
		{"interactive", w.slack.payload("alice", "another_action", "WI-0001 binding")},
		// A decision with no binding is not a click on a posted request.
		{"interactive", w.slack.payload("alice", slackApprove, "WI-0001")},
		{"interactive", "not a payload"},
		// The app uses no event and no slash command yet. Their envelopes get the ack too.
		{"events_api", map[string]any{"type": "event_callback",
			"event": map[string]any{"type": "app_mention", "text": "approve WI-0001"}}},
		{"slash_commands", map[string]any{"command": "/approve", "text": "WI-0001"}},
	} {
		w.slack.deliver(envelope.kind, envelope.payload)
	}
	answer := w.click(w.slack, "alice", "WI-0001", "reject")
	if !strings.Contains(answer, "is recorded") {
		t.Fatalf("the click after the ignored envelopes: %s", answer)
	}
	// The stop waits for the work of every envelope that came.
	w.slack.halt()
	if got := strings.Join(w.decisions("WI-0001"), " "); got != "alice:reject" {
		t.Errorf("decisions = %q, want only the rejection", got)
	}
	if n := len(w.slack.answers()) - answers; n != 1 {
		t.Errorf("the ignored envelopes got %d private answers", n-1)
	}
}

func TestAClickThatSlackSendsAgainDecidesOnce(t *testing.T) {
	w := linkedSlack(t)
	payload := w.slack.clickPayload("alice", "WI-0001", "approve")
	id := w.slack.deliver("interactive", payload)
	w.eventually("the answer to the click", func() bool { return len(w.slack.answers()) == 2 })
	if err := w.slack.socket().SendID(id, "interactive", payload); err != nil {
		t.Fatal(err)
	}
	// A new envelope after the copy: when its answer comes, the copy was read before it.
	w.slack.deliver("interactive", w.slack.clickPayload("bob", "WI-0001", "approve"))
	w.eventually("the answer to the click of bob", func() bool {
		return len(w.slack.answers()) == 3
	})
	// The stop waits for the work of every envelope that came: the copy has none.
	w.slack.halt()
	if n := len(w.slack.answers()); n != 3 {
		t.Errorf("%d private answers, want 3: the copy of the click got one", n)
	}
	if got := strings.Join(w.decisions("WI-0001"), " "); got != "alice:approve" {
		t.Errorf("decisions = %q, want one approval by alice", got)
	}
	acks := 0
	for _, ack := range w.slack.server.Acks() {
		if ack.EnvelopeID == id {
			acks++
		}
	}
	if acks != 2 {
		t.Errorf("the envelope that came twice got %d acks, want 2: Slack sends it again "+
			"until it has one", acks)
	}
}

func TestSlackSaysWhatFailedWhenSlackRefusesTheToken(t *testing.T) {
	w := newWorld(t)
	w.workItem("WI-0001", "T2")
	adapter := newSlack(w.service, SlackConfig{BotToken: "xoxb-wrong",
		AppToken: slackAppToken, Channel: "#changes", APIURL: w.slack.url + "/api"}, nil)
	err := adapter.Send(t.Context(), "approvers", announcement("WI-0001"))
	if err == nil || !strings.Contains(err.Error(), "invalid_auth") ||
		strings.Contains(err.Error(), "xoxb-wrong") {
		t.Errorf("error = %v, want the reason of Slack and no token", err)
	}
}

func TestASavedSlackAppWithAMissingOrWrongTokenIsRefused(t *testing.T) {
	service := New(nil, nil, nil, "https://clanker.example")
	missing := "the Slack app needs the"
	cases := []struct {
		name   string
		config SlackConfig
		want   string
	}{
		{"no app-level token", SlackConfig{BotToken: slackToken, Channel: "#c"}, missing},
		{"no bot token", SlackConfig{AppToken: slackAppToken, Channel: "#c"}, missing},
		{"no channel", SlackConfig{BotToken: slackToken, AppToken: slackAppToken}, missing},
		{"the two tokens swapped", SlackConfig{BotToken: slackAppToken, AppToken: slackToken,
			Channel: "#c"}, "must start with xoxb-"},
		{"a user token as the app-level token", SlackConfig{BotToken: slackToken,
			AppToken: "xoxp-user-token", Channel: "#c"}, "must start with xapp-"},
	}
	for _, tc := range cases {
		_, err := NewSlackControl(service, SlackSettings{Saved: &tc.config})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want one with %q", tc.name, err, tc.want)
			continue
		}
		for _, token := range []string{slackToken, slackAppToken, "xoxp-user-token"} {
			if strings.Contains(err.Error(), token) {
				t.Errorf("%s: the error shows a token: %v", tc.name, err)
			}
		}
	}
}

// failure is a notification that asks for no decision. Its delivery needs only the Web API.
var failure = notify.Message{Event: "apply.failed", WorkItem: "WI-0001",
	Title: "Apply of 50-app failed", Facts: [][2]string{{"Work item", "WI-0001"}}}

func TestANotificationInSlackHasTheFactsAndTheLinkAndNoDecision(t *testing.T) {
	adapter, server, _ := newSlackApp(t, New(nil, nil, nil, "https://clanker.example"))
	m := notify.Message{Event: "apply.failed", WorkItem: "WI-0001",
		Title: "Apply of 50-app failed", Body: "The plan of 50-app & 40-platform <changed>.",
		Link:  "https://clanker.example/work/WI-0001",
		Facts: [][2]string{{"Work item", "WI-0001"}, {"Layer", "50-app"}}}
	if err := adapter.Send(t.Context(), "approvers", m); err != nil {
		t.Fatal(err)
	}
	calls := server.Calls("chat.postMessage")
	if len(calls) != 1 {
		t.Fatalf("%d calls of chat.postMessage, want 1", len(calls))
	}
	text := fmt.Sprint(calls[0].Body["blocks"])
	for _, want := range []string{"Apply of 50-app failed", "*Layer*\n50-app",
		"&amp; 40-platform &lt;changed&gt;", "url:" + m.Link} {
		check(t, strings.Contains(text, want), "the message lacks %q: %s", want, text)
	}
	decision := regexp.MustCompile(slackApprove + "|" + slackReject + "|" + slackAsk)
	check(t, !decision.MatchString(text), "a notification has a decision: %s", text)
	check(t, fmt.Sprint(calls[0].Body["channel"], " ", calls[0].Body["text"]) ==
		"#changes "+m.Title, "the message: %v", calls[0].Body)
}

func TestSlackWaitsAsRetryAfterAsksAndSendsAgain(t *testing.T) {
	adapter, server, _ := newSlackApp(t, New(nil, nil, nil, "https://clanker.example"))
	server.RateLimit("chat.postMessage", 1, "1")
	if err := adapter.Send(t.Context(), "approvers", failure); err != nil {
		t.Fatalf("a call after one answer 429: %v", err)
	}
	calls := server.Calls("chat.postMessage")
	if len(calls) != 2 {
		t.Fatalf("%d calls of chat.postMessage, want the limited one and one more", len(calls))
	}
	if waited := calls[1].At.Sub(calls[0].At); waited < time.Second {
		t.Errorf("the second call came %s after the first, before the second of Retry-After",
			waited)
	}
}

func TestSlackGivesUpOnARateLimitThatItCannotWaitFor(t *testing.T) {
	adapter, server, _ := newSlackApp(t, New(nil, nil, nil, "https://clanker.example"))
	short, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cases := []struct {
		name, retryAfter string
		times, calls     int
		ctx              context.Context
		want             string
	}{
		{"a limit that lasts", "0", 3, 3, t.Context(), "after 3 tries"},
		{"a wait above the cap", "120", 1, 1, t.Context(), "longer than the 30s that the app"},
		{"a wait that would overflow", "99999999999", 1, 1, t.Context(), "asks to wait 24h0m0s"},
		{"a wait beyond the deadline of the call", "5", 1, 1, short, "longer than the time left"},
	}
	for _, tc := range cases {
		server.RateLimit("chat.postMessage", tc.times, tc.retryAfter)
		before := len(server.Calls("chat.postMessage"))
		start := time.Now()
		err := adapter.Send(tc.ctx, "approvers", failure)
		if err == nil || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), "Slack limits the rate of chat.postMessage") {
			t.Errorf("%s: error = %v, want one with %q", tc.name, err, tc.want)
		}
		if n := len(server.Calls("chat.postMessage")) - before; n != tc.calls {
			t.Errorf("%s: %d calls, want %d", tc.name, n, tc.calls)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s: the call took %s, want a failure at once", tc.name, took)
		}
	}
	if err := adapter.Send(t.Context(), "approvers", failure); err != nil {
		t.Errorf("a call after the limits: %v", err)
	}
}
