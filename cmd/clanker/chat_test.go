package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/api"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/chatops"
	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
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
	apps, err := newChatApps(service, map[string]string{slackBotTokenEnv: "xoxb-test",
		slackAppTokenEnv: "xapp-test", slackChannelEnv: "#changes"}, nil)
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
	apps, err := newChatApps(service, map[string]string{slackBotTokenEnv: "xoxb-test",
		slackAppTokenEnv: "xapp-test", slackChannelEnv: "#changes",
		slackAPIURLEnv: base + "/api"}, nil)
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
	if status := apps.slack.Status(); status.State != chatops.SocketConnected {
		t.Errorf("the status of the connection: %+v", status)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("run did not end after its context")
	}
}
