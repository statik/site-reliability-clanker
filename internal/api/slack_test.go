package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/chatops"
	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// These tests drive the Slack settings through the API against the fake Slack of slacktest,
// with secrets.env in a directory of the test.

const (
	slackBot = "xoxb-api-test"
	slackApp = "xapp-api-test"
)

// slackSite is a control plane where people sign in, with the control of the Slack app.
type slackSite struct {
	handler http.Handler
	fake    *slacktest.Server
	log     *audit.Log
	dir     string
}

// slackPeople are the people of the site by the header X-Test-User.
var slackPeople = map[string]orchestrator.User{
	"carol": {Name: "carol", Display: "Carol Diaz", Role: "admin"},
	"alice": {Name: "alice", Display: "Alice Ng", Role: "approver"},
	"dave":  {Name: "dave", Display: "Dave Lindqvist", Role: "viewer"},
}

func newSlackSite(t *testing.T, withSlack bool) *slackSite {
	t.Helper()
	db := storetest.Open(t)
	site := &slackSite{log: audit.New(db, fixedClock{runbooksNow}), dir: t.TempDir()}
	server := &Server{Forge: forge.New(db), SignIn: http.NotFoundHandler(),
		Identify: func(r *http.Request) (orchestrator.User, error) {
			if user, ok := slackPeople[r.Header.Get("X-Test-User")]; ok {
				return user, nil
			}
			return orchestrator.User{}, ErrNotSignedIn
		}}
	if withSlack {
		fake, base := slacktest.Start(t, slackBot, slackApp)
		service := chatops.New(db, &orchestrator.Orchestrator{DB: db}, site.log,
			"https://clanker.example")
		control, err := chatops.NewSlackControl(service, chatops.SlackSettings{
			APIURL: base + "/api", Writer: ownsettings.NewFile(site.dir), Env: "prod"})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			control.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		server.Slack, site.fake = control, fake
	}
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	site.handler = handler
	return site
}

// call sends a request as a person and returns the status and the decoded answer.
func (s *slackSite) call(t *testing.T, person, method, path string, body any) (int,
	map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	request := httptest.NewRequest(method, "/api/v1/settings/slack"+path,
		strings.NewReader(string(raw)))
	request.Header.Set("X-Test-User", person)
	request.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	s.handler.ServeHTTP(answer, request)
	decoded := map[string]any{}
	_ = json.Unmarshal(answer.Body.Bytes(), &decoded) // a list or an error stays empty
	return answer.Code, decoded
}

// slackChanges are the routes that change Slack, with a body for each.
var slackChanges = []struct {
	path string
	body any
}{
	{"/check", map[string]string{"bot_token": slackBot, "app_token": slackApp}},
	{"/channels", map[string]string{"draft": ""}},
	{"/join", map[string]string{"channel": slacktest.General}},
	{"/test", map[string]string{"channel": slacktest.Channel}},
	{"/save", map[string]string{"draft": "x", "channel": slacktest.Channel}},
	{"/channel", map[string]string{"channel": slacktest.Channel}},
	{"/disconnect", map[string]string{}},
}

// expect reports a failure when ok is false.
func expect(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func TestEverySignedInPersonReadsTheSlackStatusAndOnlyAnAdminChangesIt(t *testing.T) {
	site := newSlackSite(t, true)
	for person := range slackPeople {
		status, answer := site.call(t, person, http.MethodGet, "", nil)
		expect(t, status == http.StatusOK && answer["state"] == chatops.SlackNotConfigured,
			"GET as %s: %d %v", person, status, answer)
	}
	status, _ := site.call(t, "", http.MethodGet, "", nil)
	expect(t, status == http.StatusUnauthorized, "GET signed out: %d, want 401", status)
	for _, person := range []string{"alice", "dave"} {
		for _, change := range slackChanges {
			status, answer := site.call(t, person, http.MethodPost, change.path, change.body)
			text, _ := answer["error"].(string)
			expect(t, status == http.StatusForbidden && strings.Contains(text,
				"needs one of: admin"), "POST %s as %s: %d %v, want 403", change.path, person,
				status, answer)
		}
	}
	expect(t, len(site.fake.Calls("")) == 0, "a refused request called Slack: %+v",
		site.fake.Calls(""))
}

func TestOnlyAnAdminGetsTheManifestOfTheSlackApp(t *testing.T) {
	site := newSlackSite(t, true)
	status, answer := site.call(t, "carol", http.MethodGet, "/manifest", nil)
	manifest, _ := answer["manifest"].(map[string]any)
	display, _ := manifest["display_information"].(map[string]any)
	link, _ := answer["create_url"].(string)
	expect(t, status == http.StatusOK && display["name"] == "S.R.C. prod" &&
		strings.HasPrefix(link, "https://api.slack.com/apps?new_app=1&manifest_json="),
		"GET /manifest as the admin: %d %v", status, answer)
	for _, person := range []string{"alice", "dave"} {
		status, _ := site.call(t, person, http.MethodGet, "/manifest", nil)
		expect(t, status == http.StatusForbidden, "GET /manifest as %s: %d, want 403", person,
			status)
	}
	status, _ = site.call(t, "", http.MethodGet, "/manifest", nil)
	expect(t, status == http.StatusUnauthorized, "GET /manifest signed out: %d, want 401", status)
	status, _ = newSlackSite(t, false).call(t, "carol", http.MethodGet, "/manifest", nil)
	expect(t, status == http.StatusNotFound, "GET /manifest with no sign-in: %d, want 404", status)
}

func TestAnAdminSetsUpSlackAndDisconnectsItThroughTheAPI(t *testing.T) {
	site := newSlackSite(t, true)
	status, answer := site.call(t, "carol", http.MethodPost, "/check",
		map[string]string{"bot_token": slackApp, "app_token": slackBot})
	text, _ := answer["error"].(string)
	expect(t, status == http.StatusBadRequest && !strings.Contains(text, "api-test"),
		"a check of swapped tokens: %d %v", status, answer)
	status, answer = site.call(t, "carol", http.MethodPost, "/check",
		map[string]string{"bot_token": slackBot, "app_token": slackApp})
	draft, _ := answer["draft"].(string)
	if status != http.StatusOK || draft == "" {
		t.Fatalf("the check: %d %v", status, answer)
	}
	for _, step := range adminSteps(draft) {
		status, answer := site.call(t, "carol", http.MethodPost, step.path, step.body)
		expect(t, status == step.status, "POST %s %v: %d %v, want %d", step.path, step.body,
			status, answer, step.status)
		if step.path == "/save" {
			site.wantSettings(t, 3)
		}
	}
	site.wantSettings(t, 0)
	events, err := site.log.Query(audit.Filter{Types: []string{"chat.slack_configured",
		"chat.slack_channel_changed", "chat.slack_revoked", "chat.slack_disconnected"}})
	expect(t, err == nil && len(events) == 4, "the events of the admin: %+v, %v", events, err)
	for _, e := range events {
		expect(t, e.Actor == "carol", "%s by %s, want carol", e.Type, e.Actor)
	}
}

// adminStep is a request of the admin and the status of its answer.
type adminStep struct {
	path   string
	body   map[string]string
	status int
}

// adminSteps are the requests of an admin who sets up Slack with a draft and then
// disconnects it.
func adminSteps(draft string) []adminStep {
	return []adminStep{
		{"/channels", map[string]string{"draft": draft}, http.StatusOK},
		{"/join", map[string]string{"draft": draft, "channel": slacktest.Shared},
			http.StatusBadRequest},
		{"/test", map[string]string{"draft": "made-up", "channel": slacktest.Channel},
			http.StatusNotFound},
		{"/save", map[string]string{"draft": draft, "channel": slacktest.Channel}, http.StatusOK},
		{"/channel", map[string]string{"draft": draft, "channel": slacktest.Private},
			http.StatusBadRequest},
		{"/channel", map[string]string{"channel": slacktest.Private}, http.StatusOK},
		{"/disconnect", map[string]string{}, http.StatusOK},
		{"/disconnect", map[string]string{}, http.StatusConflict},
	}
}

// wantSettings checks the number of Slack settings in secrets.env.
func (s *slackSite) wantSettings(t *testing.T, n int) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.dir, ownsettings.FileName))
	if err != nil && n > 0 {
		t.Fatal(err)
	}
	found := 0
	for _, name := range ownsettings.Names() {
		if strings.Contains(string(raw), name+"=") {
			found++
		}
	}
	if found != n {
		t.Errorf("secrets.env holds %d Slack settings, want %d", found, n)
	}
}

func TestWithNoSignInThereIsNoSlackApp(t *testing.T) {
	site := newSlackSite(t, false)
	status, answer := site.call(t, "carol", http.MethodGet, "", nil)
	text, _ := answer["error"].(string)
	expect(t, status == http.StatusNotFound && strings.Contains(text, "no sign-in"),
		"GET with no Slack app: %d %v", status, answer)
	status, _ = site.call(t, "carol", http.MethodPost, "/check", nil)
	expect(t, status == http.StatusNotFound, "POST /check with no Slack app: %d", status)
}
