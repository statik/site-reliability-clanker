package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/api"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/signin"
	"github.com/statik/site-reliability-clanker/internal/signin/fakeidp"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// tokenSite is a control plane with the sign-in and the tokens, wired as `up` wires them.
type tokenSite struct {
	url      string
	provider *fakeidp.Provider
	log      *audit.Log
}

func newTokenSite(t *testing.T) tokenSite {
	t.Helper()
	idpMux := http.NewServeMux()
	idp := httptest.NewServer(idpMux)
	t.Cleanup(idp.Close)
	provider, err := fakeidp.New(idp.URL)
	if err != nil {
		t.Fatal(err)
	}
	idpMux.Handle("/", provider.Handler())
	var handler http.Handler = http.NotFoundHandler()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(site.Close)
	db := storetest.Open(t)
	for email, role := range map[string]string{"alice@example.com": "admin",
		"bob@example.com": "approver"} {
		if err := ensureUser(db, email, role); err != nil {
			t.Fatal(err)
		}
	}
	files := fstest.MapFS{"README.md": {Data: []byte("platform\n")}}
	f := forge.New(db)
	if err := f.Seed(orchestrator.PlatformRepo, map[string]fs.FS{"docs": files}, "First"); err != nil {
		t.Fatal(err)
	}
	sessions, err := signin.New(context.Background(), db, signin.Config{Issuer: idp.URL,
		ClientID: "clanker", ClientSecret: "secret", PublicURL: site.URL})
	if err != nil {
		t.Fatal(err)
	}
	orch := &orchestrator.Orchestrator{DB: db}
	clock, err := sim.NewClock(db)
	if err != nil {
		t.Fatal(err)
	}
	log := audit.New(db, clock)
	server := &api.Server{Orch: orch, Forge: f, Audit: log, Identify: identify(sessions, orch),
		SignIn: sessions.Handler(), Tokens: sessions}
	if handler, err = server.Handler(); err != nil {
		t.Fatal(err)
	}
	return tokenSite{url: site.URL, provider: provider, log: log}
}

// browser signs a browser in as the person with this email.
func (s tokenSite) browser(t *testing.T, email string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	s.provider.SignInAs(fakeidp.Person{Email: email, Verified: true})
	response, err := client.Get(s.url + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	return client
}

// call sends a request and returns the status and the body. secret, when set, goes as the
// password of basic authentication, as git sends it.
func (s tokenSite) call(t *testing.T, client *http.Client, method, path, body,
	secret string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, s.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if secret != "" {
		request.SetBasicAuth("git", secret)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(raw)
}

// expect sends a request and fails the test unless the answer has the status and holds the
// text.
func (s tokenSite) expect(t *testing.T, client *http.Client, request string, secret string,
	status int, text string) string {
	t.Helper()
	method, rest, _ := strings.Cut(request, " ")
	path, body, _ := strings.Cut(rest, " ")
	got, answer := s.call(t, client, method, path, body, secret)
	if got != status || !strings.Contains(answer, text) {
		t.Fatalf("%s %s: %d %s; want %d with %q", method, path, got, answer, status, text)
	}
	return answer
}

// madeToken is the answer to a new token.
type madeToken struct {
	Token  signin.Token `json:"token"`
	Secret string       `json:"secret"`
}

// makeToken makes a personal access token of a scope in the browser of a person.
func (s tokenSite) makeToken(t *testing.T, browser *http.Client, name, scope string) madeToken {
	t.Helper()
	answer := s.expect(t, browser, `POST /api/v1/tokens {"name":"`+name+`","scope":"`+scope+
		`","days":30}`, "", http.StatusOK, `"kind":"personal","scope":"`+scope+`"`)
	var made madeToken
	if err := json.Unmarshal([]byte(answer), &made); err != nil || made.Secret == "" {
		t.Fatalf("the answer to a new token: %s, %v", answer, err)
	}
	return made
}

// checkTokenEvents checks that the audit log names alice for each event of the token and
// never holds its secret.
func checkTokenEvents(t *testing.T, log *audit.Log, secret string) {
	t.Helper()
	events, err := log.Query(audit.Filter{Types: []string{"token.made", "token.revoked"}})
	if err != nil || len(events) != 2 {
		t.Fatalf("the audit events of the token: %+v, %v", events, err)
	}
	for _, event := range events {
		if event.Actor != "alice@example.com" || strings.Contains(fmt.Sprint(event), secret) {
			t.Fatalf("an audit event of the token: %+v", event)
		}
	}
}

func TestATokenFromTheDashboardWorksForGitUntilItsPersonRevokesIt(t *testing.T) {
	s := newTokenSite(t)
	alice := s.browser(t, "alice@example.com")
	made := s.makeToken(t, alice, "laptop", signin.ScopeAPI)
	program := &http.Client{}
	refs := "GET /git/" + orchestrator.PlatformRepo + ".git/info/refs?service=git-upload-pack"
	s.expect(t, program, refs, made.Secret, http.StatusOK, "")
	s.expect(t, program, "GET /api/v1/me", made.Secret, http.StatusOK, "alice@example.com")
	// A program with the token cannot make a token with a longer life.
	s.expect(t, program, `POST /api/v1/tokens {"name":"more","scope":"api","days":90}`,
		made.Secret, http.StatusForbidden, "browser")
	s.expect(t, alice, `POST /api/v1/tokens {"name":"","scope":"api","days":30}`, "",
		http.StatusBadRequest, "name")
	s.expect(t, alice, `POST /api/v1/tokens {"name":"laptop","days":30}`, "",
		http.StatusBadRequest, `its scope is \"\"`)

	// bob sees only his own tokens and cannot revoke the token of alice.
	bob := s.browser(t, "bob@example.com")
	if answer := s.expect(t, bob, "GET /api/v1/tokens", "", http.StatusOK, ""); strings.TrimSpace(
		answer) != "[]" {
		t.Fatalf("the tokens of bob: %s", answer)
	}
	revoke := fmt.Sprintf("DELETE /api/v1/tokens/%d", made.Token.Number)
	s.expect(t, bob, revoke, "", http.StatusNotFound, "no such token")
	s.expect(t, alice, "GET /api/v1/tokens", "", http.StatusOK, `"name":"laptop"`)
	s.expect(t, alice, revoke, "", http.StatusOK, `"name":"laptop"`)
	s.expect(t, program, refs, made.Secret, http.StatusUnauthorized, "not signed in")
	checkTokenEvents(t, s.log, made.Secret)
}

func TestAnAdminRevokesTheTokenOfAnotherPerson(t *testing.T) {
	s := newTokenSite(t)
	made := s.makeToken(t, s.browser(t, "bob@example.com"), "ci", signin.ScopeAPI)
	alice := s.browser(t, "alice@example.com")
	s.expect(t, alice, fmt.Sprintf("DELETE /api/v1/tokens/%d", made.Token.Number), "",
		http.StatusOK, "bob@example.com")
	s.expect(t, &http.Client{}, "GET /api/v1/me", made.Secret, http.StatusUnauthorized,
		"not signed in")
}

func TestTheDemoHasNoTokens(t *testing.T) {
	server := &api.Server{Forge: forge.New(storetest.Open(t))}
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequest("GET", "/api/v1/tokens", nil))
	if answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), "no sign-in") {
		t.Fatalf("the tokens of the demo: %d %s", answer.Code, answer.Body)
	}
}
