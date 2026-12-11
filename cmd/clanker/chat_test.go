package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/api"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/awsparams"
	"github.com/statik/site-reliability-clanker/internal/chatops"
	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/signin"
	"github.com/statik/site-reliability-clanker/internal/signin/fakeidp"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// clearChat removes every setting that buildChat reads, so that the environment of the
// person who runs the tests changes nothing.
func clearChat(t *testing.T) {
	t.Helper()
	for _, name := range []string{slackBotTokenEnv, slackAppTokenEnv, slackChannelEnv,
		slackAPIURLEnv, teamsAppIDEnv, teamsAppSecretEnv, teamsTenantIDEnv, issuerEnv, clientIDEnv,
		clientSecretEnv, publicURLEnv, adminEmailEnv, approverEmailsEnv} {
		t.Setenv(name, "")
	}
}

func TestWithNoChatSettingsNoChatAppIsBuilt(t *testing.T) {
	clearChat(t)
	apps, err := buildChat(&components{}, options{cloud: "local"})
	if apps != nil || err != nil {
		t.Fatalf("buildChat = %v, %v; want no app and no error", apps, err)
	}
}

func TestAChatAppWithSomeSettingsStopsTheStart(t *testing.T) {
	clearChat(t)
	t.Setenv(slackBotTokenEnv, "xoxb-test")
	_, err := buildChat(&components{}, options{cloud: "local"})
	if err == nil || !strings.Contains(err.Error(), slackAppTokenEnv) ||
		!strings.Contains(err.Error(), slackChannelEnv) || strings.Contains(err.Error(), "xoxb") {
		t.Fatalf("error = %v, want the names of the missing settings and no secret", err)
	}
	clearChat(t)
	t.Setenv(teamsAppIDEnv, "app")
	t.Setenv(teamsTenantIDEnv, "tenant")
	if _, err := buildChat(&components{}, options{cloud: "local"}); err == nil ||
		!strings.Contains(err.Error(), teamsAppSecretEnv) {
		t.Fatalf("error = %v, want the name of the missing setting", err)
	}
}

func TestWithTheSignInAnAdminCanSetUpSlackWithNoSlackSettings(t *testing.T) {
	clearChat(t)
	setSignIn(t, "")
	apps, err := buildChat(&components{}, options{cloud: "local", dataDir: t.TempDir(),
		env: "staging"})
	if err != nil || apps == nil || apps.slack == nil {
		t.Fatalf("buildChat = %v, %v; want the control of the Slack app", apps, err)
	}
	status := apps.slack.Status()
	if status.State != chatops.SlackNotConfigured || !status.Writable {
		t.Errorf("the status = %+v, want not configured and writable", status)
	}
	manifest, err := apps.slack.Manifest()
	if err != nil || manifest.Manifest.Display.Name != "S.R.C. staging" {
		t.Errorf("the manifest is for %q (%v), want the environment staging",
			manifest.Manifest.Display.Name, err)
	}
}

func TestEachTargetWritesTheSlackSettingsIntoItsOwnStore(t *testing.T) {
	t.Setenv(parameterPathEnv, "/src/prod")
	t.Setenv(regionEnv, "us-test-1")
	written := ownsettings.Secrets{Project: "p", Env: "prod"}
	aws := awsAPIs{writer: func(string) awsparams.Writer { return nil }}
	unsetOwnSettings(t)
	local, _ := ownSettingsWriter(options{cloud: "local", dataDir: t.TempDir()})
	if _, ok := local.(*ownsettings.File); !ok {
		t.Errorf("local: %T, want secrets.env of the data directory", local)
	}
	onAWS, _ := ownSettingsWriter(options{cloud: "aws", env: "prod", aws: aws})
	want := ownsettings.Parameters{Path: "/src/prod", KeyID: "alias/clanker-prod-settings"}
	if got, ok := onAWS.(ownsettings.Parameters); !ok || got != want {
		t.Errorf("aws: %+v, want the path and the key of the settings", onAWS)
	}
	onGoogle, _ := ownSettingsWriter(options{cloud: "gcp", gcp: gcpAPIs{settings: written}})
	if onGoogle != written {
		t.Errorf("gcp: %+v, want the writer of Secret Manager", onGoogle)
	}
	t.Setenv(parameterPathEnv, "")
	for _, o := range []options{{cloud: "local"}, {cloud: "aws", aws: aws}, {cloud: "gcp"}} {
		if got, err := ownSettingsWriter(o); got != nil || err != nil {
			t.Errorf("%s with no store: %T, %v, want none", o.cloud, got, err)
		}
	}
}

// wantLocalWriter checks whether the local core gets a writer of its Slack settings.
func wantLocalWriter(t *testing.T, o options, want bool, what string) {
	t.Helper()
	got, err := ownSettingsWriter(o)
	if err != nil || (got != nil) != want {
		t.Errorf("%s: %T, %v; want a writer: %v", what, got, err, want)
	}
}

// A Slack setting of the environment wins over secrets.env at each start, so the local core
// does not write the settings then: Disconnect would not hold.
func TestASlackSettingOfTheEnvironmentKeepsTheLocalCoreFromWritingIt(t *testing.T) {
	dir := t.TempDir()
	unsetOwnSettings(t)
	writeSettings(t, ownsettings.NewFile(dir), map[string]string{slackChannelEnv: "C0FILE"})
	if err := loadEnvFiles(options{dataDir: dir}); err != nil {
		t.Fatal(err)
	}
	o := options{cloud: "local", dataDir: dir}
	wantLocalWriter(t, o, true, "with the channel of secrets.env")
	t.Setenv(slackBotTokenEnv, "xoxb-from-the-environment")
	wantLocalWriter(t, o, false, "with a bot token of the environment")
	unsetOwnSettings(t)
	t.Setenv(slackChannelEnv, "C0ENV")
	wantLocalWriter(t, o, false, "with another channel in the environment")
	broken := t.TempDir()
	if err := os.Mkdir(filepath.Join(broken, ownsettings.FileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ownSettingsWriter(options{cloud: "local", dataDir: broken}); err == nil {
		t.Error("a secrets.env that cannot be read gave a writer")
	}
}

func TestAChatAppWithNoSignInStopsTheStart(t *testing.T) {
	clearChat(t)
	t.Setenv(slackBotTokenEnv, "xoxb-test")
	t.Setenv(slackAppTokenEnv, "xapp-test")
	t.Setenv(slackChannelEnv, "#changes")
	_, err := buildChat(&components{}, options{cloud: "local"})
	if err == nil || !strings.Contains(err.Error(), "the sign-in is not") ||
		!strings.Contains(err.Error(), issuerEnv) {
		t.Fatalf("error = %v, want one that asks for the sign-in", err)
	}
}

// served returns the handler of a control plane with the sign-in and a Slack app, wired as
// `up` wires them.
func served(t *testing.T) http.Handler {
	t.Helper()
	idpMux := http.NewServeMux()
	idp := httptest.NewServer(idpMux)
	t.Cleanup(idp.Close)
	provider, err := fakeidp.New(idp.URL)
	if err != nil {
		t.Fatal(err)
	}
	idpMux.Handle("/", provider.Handler())
	db := storetest.Open(t)
	orch := &orchestrator.Orchestrator{DB: db}
	sessions, err := signin.New(context.Background(), db, signin.Config{Issuer: idp.URL,
		ClientID: "clanker", ClientSecret: "secret", PublicURL: "https://clanker.example"})
	if err != nil {
		t.Fatal(err)
	}
	service := chatops.New(db, orch, audit.New(db, nil), "https://clanker.example")
	apps, err := newChatApps(service, chatops.SlackSettings{Saved: &chatops.SlackConfig{
		BotToken: "xoxb-test", AppToken: "xapp-test", Channel: "#changes"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := &api.Server{Orch: orch, Forge: forge.New(db), Identify: identify(sessions, orch),
		SignIn: sessions.Handler()}
	apps.serve(server, sessions)
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestTheWiringServesTheLinkPageTheSignInAndTheConfiguredApp(t *testing.T) {
	handler := served(t)
	cases := []struct {
		method, path string
		status       int
		// want is a part of the Location header or of the body.
		want string
	}{
		// The link page asks for a browser session itself.
		{"GET", "/auth/chat-link?code=abc", http.StatusFound,
			"/auth/login?return=%2Fauth%2Fchat-link"},
		{"POST", "/auth/chat-link", http.StatusUnauthorized, "Sign in to the dashboard first"},
		// The sign-in still answers below /auth/.
		{"GET", "/auth/login", http.StatusFound, "/authorize"},
		// Slack sends its clicks over Socket Mode. The old endpoint is closed.
		{"POST", "/chat/slack/interactions", http.StatusUnauthorized, "not signed in"},
		// The Teams bot is not configured, so nothing answers on its path.
		{"POST", chatops.TeamsPath, http.StatusNotFound, "not found"},
	}
	for _, tc := range cases {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(tc.method, tc.path, nil))
		text := answer.Header().Get("Location") + answer.Body.String()
		if answer.Code != tc.status || !strings.Contains(text, tc.want) {
			t.Errorf("%s %s: %d %s; want %d with %q", tc.method, tc.path, answer.Code, text,
				tc.status, tc.want)
		}
	}
}

// connected reports whether the Slack app is connected within 10 seconds.
func connected(slack *chatops.SlackControl) bool {
	deadline := time.Now().Add(10 * time.Second)
	for slack.Status().State != chatops.SlackConnected && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return slack.Status().State == chatops.SlackConnected
}

// opens reports whether the app opens a socket to the fake Slack within 10 seconds.
func opens(fake *slacktest.Server) bool {
	deadline := time.Now().Add(10 * time.Second)
	for fake.Newest() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return fake.Newest() != nil
}

func TestTheChatAppsKeepTheSocketModeConnectionOfSlack(t *testing.T) {
	fake, base := slacktest.Start(t, "xoxb-test", "xapp-test")
	db := storetest.Open(t)
	service := chatops.New(db, &orchestrator.Orchestrator{DB: db}, audit.New(db, nil),
		"https://clanker.example")
	apps, err := newChatApps(service, chatops.SlackSettings{Saved: &chatops.SlackConfig{
		BotToken: "xoxb-test", AppToken: "xapp-test", Channel: "#changes"},
		APIURL: base + "/api"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		apps.run(ctx)
	}()
	if !opens(fake) {
		t.Fatal("the Slack app opened no Socket Mode connection")
	}
	if open := fake.Calls("apps.connections.open"); open[0].Token != "xapp-test" {
		t.Errorf("apps.connections.open got the token %q, want the app-level token", open[0].Token)
	}
	if !connected(apps.slack) {
		t.Errorf("the status of the connection: %+v", apps.slack.Status())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("run did not end after its context")
	}
}

func TestTheLowerLimitOfQuestionsIsForAStandInForSlackOnly(t *testing.T) {
	stand := "http://127.0.0.1:7191/api"
	cases := []struct {
		settings map[string]string
		want     int
		err      string
	}{
		{map[string]string{}, 0, ""},
		{map[string]string{slackTestAsksEnv: "2", slackAPIURLEnv: stand}, 2, ""},
		{map[string]string{slackTestAsksEnv: "2"}, 0, "needs CLANKER_SLACK_API_URL"},
		{map[string]string{slackTestAsksEnv: "2", slackAPIURLEnv: "https://slack.com/api"}, 0,
			"is not on the loopback interface"},
		{map[string]string{slackTestAsksEnv: "0", slackAPIURLEnv: stand}, 0, "from 1 to 10"},
		{map[string]string{slackTestAsksEnv: "11", slackAPIURLEnv: stand}, 0, "from 1 to 10"},
		{map[string]string{slackTestAsksEnv: "two", slackAPIURLEnv: stand}, 0, "from 1 to 10"},
	}
	for _, tc := range cases {
		got, err := testAsksPerHour(environment(tc.settings))
		if got != tc.want || (err == nil) != (tc.err == "") ||
			(err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%v: %d, %v; want %d and an error with %q", tc.settings, got, err, tc.want,
				tc.err)
		}
	}
}

func TestOnlyTheSlackAppSendsToSlack(t *testing.T) {
	where := channelTargets("local", "127.0.0.1:7071", environment(nil))
	names := func(channels []notify.Adapter) []string {
		got := []string{}
		for _, channel := range channels {
			got = append(got, channel.Channel())
		}
		return got
	}
	if got := names(channelAdapters(&components{}, where)); !slices.Equal(got,
		[]string{"email", "teams", "discord"}) {
		t.Errorf("the channels with no chat app: %v, want no Slack", got)
	}
	apps, err := newChatApps(chatops.New(nil, nil, nil, ""), chatops.SlackSettings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	channels := channelAdapters(&components{chat: apps}, where)
	if got := names(channels); !slices.Equal(got, []string{"email", "slack", "teams", "discord"}) {
		t.Fatalf("the channels with the chat apps: %v", got)
	}
	err = channels[1].Send(t.Context(), "approvers", notify.Message{Title: "t"})
	if !errors.Is(err, notify.ErrNotConfigured) {
		t.Errorf("Slack with no app: %v, want notify.ErrNotConfigured", err)
	}
}
