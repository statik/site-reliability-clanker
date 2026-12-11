package chatops

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// These tests run the control of the Slack app against the fake Slack of slacktest, with a
// store of the settings in memory and a webhook that records what it gets.

var carol = orchestrator.User{Name: "carol", Display: "Carol Diaz", Role: "admin"}

// memoryStore is a store of the three settings in memory. failOn makes a Put of that
// setting fail.
type memoryStore struct {
	mu     sync.Mutex
	values map[string]string
	failOn string
	clears int
}

func (s *memoryStore) Put(_ context.Context, name, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name == s.failOn {
		return errors.New("the store refused " + name)
	}
	s.values[name] = value
	return nil
}

func (s *memoryStore) Clear(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, name)
	s.clears++
	return nil
}

func (s *memoryStore) settings() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := map[string]string{}
	for name, value := range s.values {
		copied[name] = value
	}
	return copied
}

// webhook records the messages that the webhook of Slack gets.
type webhook struct {
	mu   sync.Mutex
	sent []string
}

func (*webhook) Channel() string         { return "slack" }
func (*webhook) Targets(string) []string { return []string{"webhook"} }
func (h *webhook) Send(_ context.Context, _ string, m notify.Message) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent = append(h.sent, m.Title)
	return nil
}

func (h *webhook) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sent)
}

// controlRig is a running control of the Slack app with its fake Slack.
type controlRig struct {
	t       *testing.T
	log     *audit.Log
	control *SlackControl
	server  *slacktest.Server
	base    string
	store   *memoryStore
	hook    *webhook
}

func newControlRig(t *testing.T, saved *SlackConfig) *controlRig {
	t.Helper()
	return newControlRigWith(t, saved, func(*slacktest.Server) {})
}

// newControlRigWith is newControlRig with a change of the fake Slack before the control runs.
func newControlRigWith(t *testing.T, saved *SlackConfig,
	prepare func(*slacktest.Server)) *controlRig {
	t.Helper()
	db := storetest.Open(t)
	log := audit.New(db, fixedClock{})
	service := New(db, nil, log, "https://clanker.example")
	server, base := slacktest.Start(t, slackToken, slackAppToken)
	prepare(server)
	store := &memoryStore{values: map[string]string{}}
	control, err := NewSlackControl(service, SlackSettings{Saved: saved, APIURL: base + "/api",
		Writer: store})
	if err != nil {
		t.Fatal(err)
	}
	control.tune = quick
	r := &controlRig{t: t, log: log, control: control, server: server, base: base,
		store: store, hook: &webhook{}}
	control.Webhook = r.hook
	runLoop(t, control.Run)
	r.until("Run starts", func() bool {
		control.mu.Lock()
		defer control.mu.Unlock()
		return control.ctx != nil
	})
	return r
}

func (r *controlRig) until(what string, condition func() bool) {
	r.t.Helper()
	if !waitFor(r.t, what, condition) {
		r.t.FailNow()
	}
}

func (r *controlRig) state() string { return r.control.Status().State }

func (r *controlRig) events(eventType string) []audit.Event {
	r.t.Helper()
	events, err := r.log.Query(audit.Filter{Types: []string{eventType}})
	if err != nil {
		r.t.Fatal(err)
	}
	return events
}

// check checks the two tokens of the fake and returns the draft.
func (r *controlRig) check() SlackDraft {
	r.t.Helper()
	draft, err := r.control.Check(r.t.Context(), slackToken, slackAppToken)
	if err != nil {
		r.t.Fatal(err)
	}
	return draft
}

// confirm clicks Confirm of the newest test message as alice and waits for her answer.
func (r *controlRig) confirm() string {
	r.t.Helper()
	return r.click(nil)
}

// click clicks Confirm of the newest test message as alice, from the workspace team when it
// is not nil, and waits for the answer.
func (r *controlRig) click(team map[string]any) string {
	r.t.Helper()
	posts := r.server.Calls("chat.postMessage")
	value := slackButtons(posts[len(posts)-1].Body)[slackConfirm]
	before := len(r.server.Calls("response"))
	r.until("the socket of the app", func() bool { return r.server.Newest() != nil })
	payload := slackPayload(r.base, "alice", slackConfirm, value)
	if team != nil {
		payload["team"] = team
	}
	if _, err := r.server.Send("interactive", payload); err != nil {
		r.t.Fatal(err)
	}
	r.until("the answer to the click", func() bool {
		return len(r.server.Calls("response")) > before
	})
	text, _ := r.server.Calls("response")[before].Body["text"].(string)
	return text
}

// saved checks the tokens, tests the channel and saves it, as an admin does.
func (r *controlRig) saved(channel string) SlackStatus {
	r.t.Helper()
	return r.savedWith(slackToken, slackAppToken, channel)
}

// savedWith is saved with two other tokens.
func (r *controlRig) savedWith(botToken, appToken, channel string) SlackStatus {
	r.t.Helper()
	draft, err := r.control.Check(r.t.Context(), botToken, appToken)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.control.Test(r.t.Context(), carol, draft.ID, channel); err != nil {
		r.t.Fatal(err)
	}
	r.confirm()
	status, err := r.control.Save(r.t.Context(), carol, draft.ID, channel)
	if err != nil {
		r.t.Fatal(err)
	}
	r.until("the app connects", func() bool { return r.state() == SlackConnected })
	return status
}

// noToken fails when a text holds one of the tokens.
func noToken(t *testing.T, what string, value any) {
	t.Helper()
	raw, _ := json.Marshal(value)
	for _, token := range []string{slackToken, slackAppToken} {
		if strings.Contains(string(raw), token) {
			t.Errorf("%s holds a token: %s", what, raw)
		}
	}
}

func TestACheckNamesTheWorkspaceAndTheAppAndWritesNothing(t *testing.T) {
	r := newControlRig(t, nil)
	draft := r.check()
	got := [...]any{draft.Workspace, draft.WorkspaceID, draft.App, draft.BotUser,
		draft.Connections, draft.Warning, draft.ID != ""}
	want := [...]any{"Acme", slacktest.Team, slacktest.App, slacktest.BotUser, 1, "", true}
	check(t, got == want, "the draft: %+v, want %v", draft, want)
	noToken(t, "the draft", draft)
	check(t, len(r.store.settings()) == 0, "a check wrote %v", r.store.settings())
	check(t, r.state() == SlackNotConfigured, "after a check the state is %s", r.state())
	check(t, len(r.server.Calls("apps.connections.open")) == 1,
		"the check did not open a Socket Mode connection with the app-level token")
	r.until("the check closes its connection", func() bool { return len(r.server.Sockets()) == 0 })
}

func TestACheckRefusesWrongTokensAndAnInstallAcrossAnOrganization(t *testing.T) {
	r := newControlRig(t, nil)
	cases := []struct{ name, bot, app, want string }{
		{"swapped tokens", slackAppToken, slackToken, "must start with xoxb-"},
		{"a bot token that Slack refuses", "xoxb-wrong", slackAppToken, "invalid_auth"},
		{"an app-level token that Slack refuses", slackToken, "xapp-wrong", "invalid_auth"},
	}
	for _, tc := range cases {
		_, err := r.control.Check(t.Context(), tc.bot, tc.app)
		if !errors.Is(err, ErrSlackInput) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a refusal with %q", tc.name, err, tc.want)
		}
		noToken(t, tc.name, err.Error())
	}
	r.server.OrgWide(true)
	if _, err := r.control.Check(t.Context(), slackToken, slackAppToken); !errors.Is(err,
		ErrSlackInput) || !strings.Contains(err.Error(), "across an organization") {
		t.Errorf("an install across an organization: %v", err)
	}
}

func TestTheChannelsOfADraftAreListedWithTheSharedOnesMarked(t *testing.T) {
	r := newControlRig(t, nil)
	channels, more, err := r.control.Channels(t.Context(), r.check().ID)
	if err != nil {
		t.Fatal(err)
	}
	names, shared := []string{}, []string{}
	for _, c := range channels {
		names = append(names, c.Name)
		if c.Shared {
			shared = append(shared, c.ID)
		}
	}
	check(t, strings.Join(names, " ") == "changes general ops-private partners" && !more,
		"the channels: %v (more %v), want the visible ones by name", names, more)
	check(t, slices.Equal(shared, []string{slacktest.Shared}),
		"the shared channels: %v, want the Slack Connect channel", shared)
	_, _, err = r.control.Channels(t.Context(), "made-up")
	check(t, errors.Is(err, ErrSlackDraft), "an unknown draft: %v", err)
	_, _, err = r.control.Channels(t.Context(), "")
	check(t, errors.Is(err, ErrSlackState), "no draft and no saved app: %v", err)
}

func TestTheChannelsAreReadPageByPage(t *testing.T) {
	r := newControlRig(t, nil)
	r.server.AddChannels(450)
	channels, more, err := r.control.Channels(t.Context(), r.check().ID)
	pages := len(r.server.Calls("conversations.list"))
	check(t, err == nil && !more && len(channels) == 454 && pages == 3,
		"Channels = %d channels, more %v, %d pages, %v", len(channels), more, pages, err)
	r.server.AddChannels(2000)
	_, more, err = r.control.Channels(t.Context(), r.check().ID)
	check(t, err == nil && more, "a workspace with more than %d pages: more %v, %v",
		slackChannelPages, more, err)
}

func TestJoinTakesAPublicChannelAndRefusesThePrivateAndTheSharedOnes(t *testing.T) {
	r := newControlRig(t, nil)
	draft := r.check()
	channel, err := r.control.Join(t.Context(), draft.ID, slacktest.General)
	if err != nil || !channel.Member || len(r.server.Calls("conversations.join")) != 1 {
		t.Errorf("Join of a public channel = %+v, %v", channel, err)
	}
	cases := []struct{ id, want string }{
		{slacktest.Shared, "Slack Connect"},
		{slacktest.Hidden, "invite the app first"},
		{"#general", "not the ID of a Slack channel"},
	}
	for _, tc := range cases {
		if _, err := r.control.Join(t.Context(), draft.ID, tc.id); !errors.Is(err,
			ErrSlackInput) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Join of %s: %v, want %q", tc.id, err, tc.want)
		}
	}
	if len(r.server.Calls("conversations.join")) != 1 {
		t.Error("a refused channel was joined")
	}
}

func TestATestMessageShowsWhoClickedConfirm(t *testing.T) {
	r := newControlRig(t, nil)
	draft := r.check()
	_, err := r.control.Test(t.Context(), carol, draft.ID, slacktest.General)
	check(t, err != nil && strings.Contains(err.Error(), "join the channel first"),
		"a test where the app is not a member: %v", err)
	status, err := r.control.Test(t.Context(), carol, draft.ID, slacktest.Channel)
	if err != nil || status.Test == nil {
		t.Fatalf("Test = %+v, %v", status, err)
	}
	check(t, strings.Contains(status.Test.Text, "Waiting"), "before the click: %+v", status.Test)
	text := r.click(map[string]any{"id": "T0OTHER", "domain": "other"})
	check(t, strings.Contains(text, "another workspace") &&
		r.control.Status().Test.ClickedBy == "", "a click from another workspace: %q", text)
	text = r.confirm()
	check(t, strings.Contains(text, "got your click"), "the answer to the click: %q", text)
	test := r.control.Status().Test
	check(t, test.Text == "Click received from alice in acme" && test.SentBy == carol.Display,
		"the test after the click: %+v", test)
	r.confirm()
	events := r.events("chat.slack_tested")
	check(t, len(events) == 1, "%d events chat.slack_tested for two clicks, want 1", len(events))
	got := [...]any{events[0].Actor, events[0].Data["clicked_by"], events[0].Data["app"]}
	check(t, got == [...]any{"carol", "UALICE", slacktest.App}, "chat.slack_tested: %v", got)
	check(t, len(r.store.settings()) == 0, "a test wrote the settings")
}

func TestSaveWritesTheSettingsAndKeepsTheConnectionOfTheTest(t *testing.T) {
	r := newControlRig(t, nil)
	if err := r.control.Send(t.Context(), "approvers", failure); err != nil {
		t.Fatal(err)
	}
	status := r.saved(slacktest.Channel)
	got := [...]string{status.Channel, status.ChannelName, status.Workspace, status.BotName}
	check(t, got == [...]string{slacktest.Channel, "changes", "Acme", "src"}, "after Save: %v",
		got)
	want := map[string]string{ownsettings.SlackBotToken: slackToken,
		ownsettings.SlackAppToken: slackAppToken, ownsettings.SlackChannel: slacktest.Channel}
	check(t, maps.Equal(r.store.settings(), want), "the settings: %v", r.store.settings())
	check(t, r.server.Opened() == 2, "%d connections opened, want 2: the check and the test, "+
		"which Save keeps", r.server.Opened())
	if err := r.control.Send(t.Context(), "approvers", failure); err != nil {
		t.Fatal(err)
	}
	posts := r.server.Calls("chat.postMessage")
	check(t, posts[len(posts)-1].Body["channel"] == slacktest.Channel && r.hook.count() == 1,
		"after Save the app posts (%v), and the webhook got %d", posts[len(posts)-1].Body,
		r.hook.count())
	events := r.events("chat.slack_configured")
	check(t, len(events) == 1, "%d events chat.slack_configured", len(events))
	data := [...]any{events[0].Data["channel"], events[0].Data["replaced"]}
	check(t, data == [...]any{slacktest.Channel, false}, "chat.slack_configured: %v", data)
	noToken(t, "the events", events)
}

func TestReplaceTokensRevokesTheBotTokenOfTheAppBefore(t *testing.T) {
	const nextToken, nextAppToken = "xoxb-next-token", "xapp-next-token"
	r := newControlRig(t, nil)
	r.saved(slacktest.Channel)
	r.saved(slacktest.Channel)
	check(t, len(r.server.Calls("auth.revoke")) == 0, "a save of the same tokens revoked one")
	r.server.AddApp(nextToken, nextAppToken)
	status := r.savedWith(nextToken, nextAppToken, slacktest.Channel)
	check(t, status.App == slacktest.NextApp && r.state() == SlackConnected,
		"after the replace: %+v", status)
	revokes := r.server.Calls("auth.revoke")
	check(t, len(revokes) == 1 && revokes[0].Token == slackToken, "auth.revoke: %+v", revokes)
	check(t, r.store.settings()[ownsettings.SlackBotToken] == nextToken,
		"the store does not hold the new bot token")
	if err := r.control.Send(t.Context(), "approvers", failure); err != nil {
		t.Fatal(err)
	}
	posts := r.server.Calls("chat.postMessage")
	check(t, posts[len(posts)-1].Token == nextToken, "after the replace the app does not post "+
		"with the new bot token")
	old := []any{}
	for _, e := range r.events("chat.slack_configured") {
		old = append(old, e.Data["old_bot_token"])
	}
	want := []any{nil, "kept: the new app has the same bot token", "revoked"}
	check(t, slices.Equal(old, want), "old_bot_token of chat.slack_configured: %v", old)
	revoked := r.events("chat.slack_revoked")
	check(t, len(revoked) == 1 && revoked[0].Data["app"] == slacktest.App,
		"chat.slack_revoked: %+v", revoked)
	noToken(t, "the events", r.events("chat.slack_configured"))
}

func TestAReplaceKeepsTheBotTokenOfTheSameBotUser(t *testing.T) {
	r := newControlRig(t, nil)
	identity := slackIdentity{Team: "Acme", TeamID: slacktest.Team, BotUser: slacktest.BotUser,
		App: slacktest.App}
	config := SlackConfig{BotToken: slackToken, AppToken: slackAppToken, APIURL: r.base + "/api"}
	previous := &savedApp{config: config, identity: identity}
	next := &savedApp{config: SlackConfig{BotToken: "xoxb-rotated"}, identity: identity}
	got := r.control.retire(t.Context(), carol, previous, next)
	check(t, strings.Contains(got, "same bot user"), "with a known bot user: %q", got)
	previous.identity = slackIdentity{}
	got = r.control.retire(t.Context(), carol, previous, next)
	check(t, strings.Contains(got, "same bot user") && len(r.server.Calls("auth.test")) == 1,
		"with the bot user from auth.test: %q", got)
	r.server.RevokeBot()
	got = r.control.retire(t.Context(), carol, previous, next)
	check(t, got == "Slack had ended it already", "with a token that Slack ended: %q", got)
	check(t, len(r.server.Calls("auth.revoke")) == 0 && len(r.events("chat.slack_revoked")) == 0,
		"a token of the same bot user was revoked")
}

func TestAFailedWriteLeavesNoPartOfAnApp(t *testing.T) {
	r := newControlRig(t, nil)
	r.store.failOn = ownsettings.SlackChannel
	draft := r.check()
	_, err := r.control.Save(t.Context(), carol, draft.ID, slacktest.Channel)
	if err == nil || !strings.Contains(err.Error(), "the store refused") {
		t.Fatalf("Save = %v", err)
	}
	noToken(t, "the error", err.Error())
	if got := r.store.settings(); len(got) != 0 || r.state() != SlackNotConfigured {
		t.Errorf("after the failed write: %v, %s", got, r.state())
	}
}

func TestChangeChannelMovesTheApp(t *testing.T) {
	r := newControlRig(t, nil)
	r.saved(slacktest.Channel)
	status, err := r.control.ChangeChannel(t.Context(), carol, slacktest.Private)
	if err != nil {
		t.Fatal(err)
	}
	check(t, status.Channel == slacktest.Private, "the status: %+v", status)
	got := r.store.settings()[ownsettings.SlackChannel]
	check(t, got == slacktest.Private, "the channel setting is %q", got)
	r.until("the app connects", func() bool { return r.state() == SlackConnected })
	if err := r.control.Send(t.Context(), "approvers", failure); err != nil {
		t.Fatal(err)
	}
	posts := r.server.Calls("chat.postMessage")
	check(t, posts[len(posts)-1].Body["channel"] == slacktest.Private, "the app posts to %v",
		posts[len(posts)-1].Body["channel"])
	events := r.events("chat.slack_channel_changed")
	check(t, len(events) == 1, "%d events chat.slack_channel_changed", len(events))
	moved := [...]any{events[0].Data["from_channel"], events[0].Data["channel"]}
	check(t, moved == [...]any{slacktest.Channel, slacktest.Private}, "the move: %v", moved)
}

func TestDisconnectRevokesTheBotTokenAndClearsTheSettings(t *testing.T) {
	r := newControlRig(t, nil)
	r.saved(slacktest.Channel)
	answer, err := r.control.Disconnect(t.Context(), carol)
	if err != nil {
		t.Fatal(err)
	}
	check(t, answer.Revoked == "revoked" && answer.Status.State == SlackNotConfigured,
		"Disconnect = %+v", answer)
	check(t, strings.Contains(answer.AppToken, "app-level token"), "no advice for the "+
		"app-level token: %q", answer.AppToken)
	revokes := r.server.Calls("auth.revoke")
	check(t, len(revokes) == 1 && revokes[0].Token == slackToken, "auth.revoke: %+v", revokes)
	check(t, len(r.store.settings()) == 0 && r.store.clears == 3,
		"the settings after Disconnect: %v, %d clears", r.store.settings(), r.store.clears)
	r.until("the app closes its connection", func() bool { return len(r.server.Sockets()) == 0 })
	err = r.control.Send(t.Context(), "approvers", failure)
	check(t, err == nil && r.hook.count() == 1, "after Disconnect the webhook got %d, %v",
		r.hook.count(), err)
	check(t, len(r.events("chat.slack_revoked")) == 1, "no chat.slack_revoked")
	check(t, len(r.events("chat.slack_disconnected")) == 1, "no chat.slack_disconnected")
	_, err = r.control.Disconnect(t.Context(), carol)
	check(t, errors.Is(err, ErrSlackState), "a second Disconnect: %v", err)
}

func TestSlackRevokingTheAppMovesItToDisconnected(t *testing.T) {
	cases := []struct {
		name string
		stop func(r *controlRig)
		want string
	}{
		{"tokens_revoked", func(r *controlRig) {
			_, _ = r.server.Send("events_api", slacktest.Event("tokens_revoked"))
		}, "tokens_revoked"},
		{"app_uninstalled", func(r *controlRig) {
			_, _ = r.server.Send("events_api", slacktest.Event("app_uninstalled"))
		}, "app_uninstalled"},
		{"link_disabled", func(r *controlRig) {
			_ = r.server.Newest().Disconnect("link_disabled")
		}, "link_disabled"},
		{"invalid_auth", func(r *controlRig) {
			r.server.Revoke("invalid_auth")
			r.server.Newest().Drop()
		}, "invalid_auth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newControlRig(t, nil)
			r.saved(slacktest.Channel)
			tc.stop(r)
			r.until("Disconnected", func() bool { return r.state() == SlackDisconnected })
			if status := r.control.Status(); !strings.Contains(status.LastError, tc.want) {
				t.Errorf("the status: %+v", status)
			}
			events := r.events("chat.slack_disconnected")
			if len(events) != 1 || events[0].Actor != "chatops" {
				t.Errorf("chat.slack_disconnected: %+v", events)
			}
			if err := r.control.Send(t.Context(), "approvers", failure); err != nil ||
				r.hook.count() != 1 {
				t.Errorf("the webhook got %d messages, %v", r.hook.count(), err)
			}
		})
	}
}

func TestABotTokenThatSlackRevokedStopsTheApp(t *testing.T) {
	r := newControlRig(t, nil)
	r.saved(slacktest.Channel)
	r.server.RevokeBot()
	if err := r.control.Send(t.Context(), "approvers", failure); err == nil {
		t.Fatal("a post with a revoked bot token worked")
	}
	r.until("Disconnected", func() bool { return r.state() == SlackDisconnected })
	answer, err := r.control.Disconnect(t.Context(), carol)
	if err != nil || answer.Revoked != "Slack had ended it already" {
		t.Errorf("Disconnect after the revocation = %+v, %v", answer, err)
	}
	if len(r.events("chat.slack_revoked")) != 0 {
		t.Error("chat.slack_revoked was recorded for a token that Slack had revoked")
	}
}

func TestALongLossOfTheConnectionIsRecordedOnce(t *testing.T) {
	r := newControlRig(t, nil)
	r.control.tune = func(k *socket) {
		quick(k)
		k.downLimit = 50 * time.Millisecond
	}
	r.saved(slacktest.Channel)
	r.server.Answer("ws://127.0.0.1:1/socket")
	r.server.Newest().Drop()
	r.until("chat.slack_connection_failed", func() bool {
		return len(r.events("chat.slack_connection_failed")) == 1
	})
	time.Sleep(200 * time.Millisecond)
	if n := len(r.events("chat.slack_connection_failed")); n != 1 {
		t.Errorf("%d events chat.slack_connection_failed for one loss, want 1", n)
	}
	r.server.Answer("")
	r.until("the app connects again", func() bool { return r.state() == SlackConnected })
	if status := r.control.Status(); status.Reconnects != 1 {
		t.Errorf("the reconnects in 24 hours: %d", status.Reconnects)
	}
}

func TestAnotherConnectionOfTheAppGivesAWarning(t *testing.T) {
	r := newControlRig(t, nil)
	r.saved(slacktest.Channel)
	if warning := r.control.Status().Warning; warning != "" {
		t.Fatalf("a warning with one connection: %s", warning)
	}
	other := newSlack(New(nil, nil, nil, ""), SlackConfig{BotToken: slackToken,
		AppToken: slackAppToken, APIURL: r.base + "/api"}, nil)
	ws, _, err := other.dial(t.Context(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	r.server.Sockets()[0].Drop()
	r.until("the warning", func() bool {
		return strings.Contains(r.control.Status().Warning, "counts 2 Socket Mode connections")
	})
}

func TestTheSavedAppOfTheSettingsStartsWithTheControlPlane(t *testing.T) {
	r := newControlRig(t, &SlackConfig{BotToken: slackToken, AppToken: slackAppToken,
		Channel: slacktest.Channel})
	r.until("the saved app connects", func() bool { return r.state() == SlackConnected })
	r.until("the workspace", func() bool { return r.control.Status().ChannelName == "changes" })
	if status := r.control.Status(); status.Workspace != "Acme" || status.App != slacktest.App {
		t.Errorf("the status: %+v", status)
	}
}

func TestASavedBotTokenThatSlackRefusesAtStartIsDisconnected(t *testing.T) {
	// The app-level token still opens the connection: only auth.test sees the revocation.
	r := newControlRigWith(t, &SlackConfig{BotToken: slackToken, AppToken: slackAppToken,
		Channel: slacktest.Channel}, func(s *slacktest.Server) { s.RevokeBot() })
	r.until("Disconnected", func() bool { return r.state() == SlackDisconnected })
	status := r.control.Status()
	if !strings.Contains(status.LastError, "auth.test: token_revoked") {
		t.Errorf("the status: %+v", status)
	}
	events := r.events("chat.slack_disconnected")
	if len(events) != 1 || events[0].Actor != "chatops" ||
		!strings.Contains(events[0].Summary, "token_revoked") {
		t.Errorf("chat.slack_disconnected: %+v", events)
	}
	r.until("no connection", func() bool { return len(r.server.Sockets()) == 0 })
	if err := r.control.Send(t.Context(), "approvers", failure); err != nil ||
		r.hook.count() != 1 {
		t.Errorf("the webhook got %d messages, %v", r.hook.count(), err)
	}
}

func TestWithNoStoreTheSettingsCannotChange(t *testing.T) {
	service := New(nil, nil, nil, "")
	control, err := NewSlackControl(service, SlackSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if control.Status().Writable {
		t.Error("a control with no store says that it can write")
	}
	if _, err := control.Save(t.Context(), carol, "draft", slacktest.Channel); !errors.Is(err,
		ErrSlackState) {
		t.Errorf("Save with no store: %v", err)
	}
	if err := control.Send(t.Context(), "approvers", failure); !errors.Is(err,
		notify.ErrNotConfigured) {
		t.Errorf("Send with no app and no webhook: %v", err)
	}
}

func TestADraftThatEndedCannotBeSaved(t *testing.T) {
	r := newControlRig(t, nil)
	draft := r.check()
	if _, err := r.control.Test(t.Context(), carol, draft.ID, slacktest.Channel); err != nil {
		t.Fatal(err)
	}
	r.until("the trial connects", func() bool { return len(r.server.Sockets()) == 1 })
	r.control.mu.Lock()
	ended := r.control.draft
	r.control.mu.Unlock()
	r.control.expire(ended)
	if _, err := r.control.Save(t.Context(), carol, draft.ID, slacktest.Channel); !errors.Is(err,
		ErrSlackDraft) {
		t.Errorf("Save of a draft that ended: %v", err)
	}
	r.until("the trial closes", func() bool { return len(r.server.Sockets()) == 0 })
}
