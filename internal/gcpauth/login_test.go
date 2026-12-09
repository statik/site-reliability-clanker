package gcpauth_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpauth/gcpauthtest"
)

// newGoogle is a sign-in against the stand-in, with its client in a new directory and the
// tokens in a file there.
func newGoogle(t *testing.T, fake *gcpauthtest.Server) *gcpauth.Google {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "gcp")
	if err := fake.WriteClient(dir); err != nil {
		t.Fatal(err)
	}
	return &gcpauth.Google{Dir: dir, Endpoints: gcpauth.StandIn(fake.URL),
		Secrets: gcpauth.FileSecrets{Path: filepath.Join(dir, "token.json")},
		HTTP:    gcpauth.NewHTTPClient(nil), Wait: 5 * time.Second}
}

// signIn signs in as the person does in the browser.
func signIn(t *testing.T, g *gcpauth.Google) gcpauth.Account {
	t.Helper()
	login, err := g.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := gcpauthtest.Browse(login.URL); err != nil {
		t.Fatal(err)
	}
	account, err := login.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return account
}

// redirectOf returns the loopback address of a sign-in from the page of Google.
func redirectOf(t *testing.T, login *gcpauth.Login) string {
	t.Helper()
	page, err := url.Parse(login.URL)
	if err != nil {
		t.Fatal(err)
	}
	return page.Query().Get("redirect_uri")
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestASignInKeepsTheTokensWhereOnlyThisUserReadsThem(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	account := signIn(t, g)
	if account.Email != gcpauthtest.Email {
		t.Fatalf("email %q, want %q", account.Email, gcpauthtest.Email)
	}
	for _, name := range []string{"account.json", "token.json"} {
		if got := mode(t, filepath.Join(g.Dir, name)); got != 0o600 {
			t.Errorf("%s has mode %o, want 600", name, got)
		}
	}
	if got := mode(t, g.Dir); got != 0o700 {
		t.Errorf("the directory has mode %o, want 700", got)
	}
	marker, err := os.ReadFile(filepath.Join(g.Dir, "account.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(marker), gcpauthtest.TokenPrefix) {
		t.Fatalf("account.json holds a token: %s", marker)
	}
	if calls := fake.Calls(); !slices.Equal(calls, []string{"auth", "token authorization_code"}) {
		t.Fatalf("calls %v", calls)
	}
}

func TestThePageOfTheSignInAsksForPKCEWithS256AndTheScopes(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	login, err := g.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer login.Stop()
	query := mustQuery(t, login.URL)
	want := map[string]string{"code_challenge_method": "S256", "access_type": "offline",
		"scope": strings.Join(gcpauth.Scopes, " "), "login_hint": "", "hd": ""}
	for name, value := range want {
		if got := query.Get(name); got != value {
			t.Errorf("%s is %q, want %q", name, got, value)
		}
	}
	if query.Get("code_challenge") == "" || query.Get("state") == "" {
		t.Fatalf("no challenge or no state: %s", login.URL)
	}
	if !strings.HasPrefix(redirectOf(t, login), "http://127.0.0.1:") {
		t.Fatalf("redirect %q is not a loopback address", redirectOf(t, login))
	}
}

func TestTheStandInRefusesACodeWithAnotherVerifier(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	login, err := g.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer login.Stop()
	// The page approves and gives a code; take it before the loopback address does.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Get(login.URL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	back, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	verifier := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	answer, err := http.PostForm(fake.URL+"/token", url.Values{"grant_type": {"authorization_code"},
		"code": {back.Query().Get("code")}, "code_verifier": {verifier},
		"redirect_uri": {redirectOf(t, login)}, "client_id": {gcpauthtest.ClientID},
		"client_secret": {gcpauthtest.ClientSecret}})
	if err != nil {
		t.Fatal(err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusBadRequest {
		t.Fatalf("a code with another verifier gave HTTP %d", answer.StatusCode)
	}
}

func TestASignInRefusesAnAnswerWithAnotherState(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	login, err := g.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Get(redirectOf(t, login) + "/?state=forged&code=forged")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("an answer with another state gave HTTP %d", response.StatusCode)
	}
	_, err = login.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("error %v, want one about the state", err)
	}
	if slices.Contains(fake.Calls(), "token authorization_code") {
		t.Fatal("the sign-in exchanged a code with another state")
	}
	if _, err := g.Account(); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("the refused sign-in was kept: %v", err)
	}
}

func TestASignInThatThePersonRefusesEnds(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	login, err := g.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state := mustQuery(t, login.URL).Get("state")
	response, err := http.Get(redirectOf(t, login) + "/?error=access_denied&state=" +
		url.QueryEscape(state))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if _, err := login.Wait(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "did not allow") {
		t.Fatalf("error %v", err)
	}
}

func mustQuery(t *testing.T, address string) url.Values {
	t.Helper()
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query()
}

func TestASignInWaitsForThePersonOnlyAShortTime(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	g.Wait = 50 * time.Millisecond
	login, err := g.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := login.Wait(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "nobody signed in") {
		t.Fatalf("error %v", err)
	}
	if response, err := http.Get(redirectOf(t, login) + "/?state=x&code=y"); err == nil {
		response.Body.Close()
		t.Fatal("the loopback address still answers after the sign-in ended")
	}
}

func TestASignInWithoutCloudPlatformIsRefused(t *testing.T) {
	fake := gcpauthtest.New(t)
	fake.Withhold(gcpauth.ScopeCloudPlatform)
	g := newGoogle(t, fake)
	login, err := g.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := gcpauthtest.Browse(login.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := login.Wait(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "Google Cloud") {
		t.Fatalf("error %v", err)
	}
	if _, err := g.Account(); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("a sign-in without Google Cloud was kept: %v", err)
	}
}

func TestASignInNeedsTheClientOfSRC(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	path := g.ClientPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := g.StartLogin(context.Background()); !errors.Is(err, gcpauth.ErrNoClient) ||
		!strings.Contains(err.Error(), path) {
		t.Fatalf("error %v, want ErrNoClient that names %s", err, path)
	}
}

func TestTheClientMustBeADesktopAppClient(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	if err := os.WriteFile(g.ClientPath(), []byte(`{"web":{"client_id":"x"}}`),
		0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := g.LoadClient(); err == nil || !strings.Contains(err.Error(), "Desktop app") {
		t.Fatalf("a web client gave %v", err)
	}
}

func TestOnlyThisUserMayReadTheClient(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	if err := os.Chmod(g.ClientPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := g.LoadClient(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("a client that others can read gave %v", err)
	}
}

func TestEveryCallOfTheProgramNamesOnlyClanker(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	signIn(t, g)
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Projects(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	if err := g.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	agents := fake.Agents()
	if len(agents) < 3 {
		t.Fatalf("agents %v", agents)
	}
	for _, agent := range agents {
		if agent != "clanker" {
			t.Fatalf("a request named %q", agent)
		}
	}
}

func TestNewUsesTheStandInOfTheChecksOnlyOnThisMachine(t *testing.T) {
	home := t.TempDir()
	t.Setenv(gcpauth.TestEndpointEnv, "https://oauth2.example.com")
	if _, err := gcpauth.New(home); err == nil {
		t.Fatal("a stand-in that is not on this machine was accepted")
	}
	t.Setenv(gcpauth.TestEndpointEnv, "http://127.0.0.1:9")
	g, err := gcpauth.New(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, file := g.Secrets.(gcpauth.FileSecrets); !file {
		t.Fatalf("the checks keep the tokens in %s, not in a file", g.Secrets.Name())
	}
	if g.Endpoints.Token != "http://127.0.0.1:9/token" {
		t.Fatalf("token endpoint %q", g.Endpoints.Token)
	}
}
