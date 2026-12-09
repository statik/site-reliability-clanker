package gcpauth_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpauth/gcpauthtest"
)

// count returns how often the stand-in answered a call.
func count(fake *gcpauthtest.Server, call string) int {
	n := 0
	for _, got := range fake.Calls() {
		if got == call {
			n++
		}
	}
	return n
}

// token returns a token of a new token source of the sign-in.
func token(t *testing.T, g *gcpauth.Google) *oauth2.Token {
	t.Helper()
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got, err := source.Token()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestTheTokenSourceRenewsOnlyAnEndedAccessToken(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	signIn(t, g)
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first, err := source.Token()
	if err != nil {
		t.Fatal(err)
	}
	again, err := source.Token()
	if err != nil {
		t.Fatal(err)
	}
	if again.AccessToken != first.AccessToken || count(fake, "token refresh_token") != 1 ||
		time.Until(first.Expiry) < 30*time.Minute {
		t.Fatalf("calls %v, expiry %s", fake.Calls(), first.Expiry)
	}
}

func TestTheStoreKeepsOnlyTheRefreshToken(t *testing.T) {
	fake := gcpauthtest.New(t)
	fake.RotateRefresh()
	g := newGoogle(t, fake)
	signIn(t, g)
	before, err := os.ReadFile(filepath.Join(g.Dir, "token.json"))
	if err != nil {
		t.Fatal(err)
	}
	used := token(t, g)
	after, err := os.ReadFile(filepath.Join(g.Dir, "token.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), used.AccessToken) || bytes.Equal(before, after) {
		t.Fatalf("token.json holds an access token or not the new refresh token: %s", after)
	}
	if !strings.Contains(string(after), used.RefreshToken) {
		t.Fatalf("token.json does not hold the new refresh token: %s", after)
	}
	token(t, g)
}

func TestARevokedRefreshTokenAsksForANewSignIn(t *testing.T) {
	fake := gcpauthtest.New(t)
	fake.SetLifetime(time.Second)
	g := newGoogle(t, fake)
	signIn(t, g)
	fake.RevokeAll()
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Token(); !errors.Is(err, gcpauth.ErrSignInEnded) {
		t.Fatalf("error %v, want ErrSignInEnded", err)
	}
	if _, err := g.Projects(context.Background(), source); !errors.Is(err,
		gcpauth.ErrSignInEnded) {
		t.Fatalf("projects: error %v, want ErrSignInEnded", err)
	}
}

func TestAnAccessTokenThatGoogleRefusesAsksForANewSignIn(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	signIn(t, g)
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Token(); err != nil {
		t.Fatal(err)
	}
	fake.RevokeAll()
	if _, err := g.Projects(context.Background(), source); !errors.Is(err,
		gcpauth.ErrSignInEnded) || count(fake, "projects.search") != 1 {
		t.Fatalf("error %v, calls %v", err, fake.Calls())
	}
}

func TestWithoutASignInTheTokensAreNotRead(t *testing.T) {
	g := &gcpauth.Google{Dir: t.TempDir(), Endpoints: gcpauth.StandIn("http://127.0.0.1:9"),
		Secrets: refusingSecrets{t}, HTTP: gcpauth.NewHTTPClient(nil)}
	if _, err := g.TokenSource(context.Background()); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("error %v, want ErrNotSignedIn", err)
	}
	if _, err := g.WhoAmI(context.Background()); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("whoami: error %v, want ErrNotSignedIn", err)
	}
	if _, err := gcpauth.Stored(context.Background(), t.TempDir()); !errors.Is(err,
		gcpauth.ErrNotSignedIn) {
		t.Fatalf("stored: error %v, want ErrNotSignedIn", err)
	}
}

// refusingSecrets fails the test when the sign-in reads or writes its tokens.
type refusingSecrets struct{ t *testing.T }

func (r refusingSecrets) Load() ([]byte, error) {
	r.t.Fatal("the tokens were read")
	return nil, nil
}

func (r refusingSecrets) Save([]byte) error {
	r.t.Fatal("the tokens were written")
	return nil
}

func (r refusingSecrets) Delete() error { return nil }
func (r refusingSecrets) Name() string  { return "nowhere" }

func TestWhoAmIShowsTheEmailAndTheEndOfTheAccessToken(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	signIn(t, g)
	identity, err := g.WhoAmI(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if identity.Email != gcpauthtest.Email || time.Until(identity.Expires) < 30*time.Minute ||
		identity.Where != g.Secrets.Name() {
		t.Fatalf("identity %+v", identity)
	}
}

// writeFiles writes files into dir with mode 0600.
func writeFiles(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLogoutRevokesTheSignInAndRemovesIt(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	signIn(t, g)
	data, err := os.ReadFile(filepath.Join(g.Dir, "token.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Logout(context.Background()); err != nil || count(fake, "revoke") != 1 {
		t.Fatalf("logout: %v, calls %v", err, fake.Calls())
	}
	for _, name := range []string{"account.json", "token.json"} {
		if _, err := os.Stat(filepath.Join(g.Dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is still there: %v", name, err)
		}
	}
	// The revoked refresh token does not work any more.
	writeFiles(t, g.Dir, map[string][]byte{"token.json": data, "account.json": []byte(`{}`)})
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Token(); !errors.Is(err, gcpauth.ErrSignInEnded) {
		t.Fatalf("the revoked token gave %v", err)
	}
}

func TestLogoutOfARevokedSignInRemovesIt(t *testing.T) {
	fake := gcpauthtest.New(t)
	g := newGoogle(t, fake)
	signIn(t, g)
	fake.RevokeAll()
	if err := g.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Account(); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("error %v", err)
	}
	if err := g.Logout(context.Background()); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("a second logout gave %v", err)
	}
}

func TestLogoutRemovesTheSignInWhenGoogleDoesNotAnswer(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	signIn(t, g)
	g.Endpoints.Revoke = "http://127.0.0.1:9/revoke"
	err := g.Logout(context.Background())
	if err == nil || !strings.Contains(err.Error(), "myaccount.google.com/permissions") {
		t.Fatalf("error %v", err)
	}
	if _, err := g.Account(); !errors.Is(err, gcpauth.ErrNotSignedIn) {
		t.Fatalf("the sign-in is still there: %v", err)
	}
}

func TestOpenTofuGetsOnlyTheSignInOfSRC(t *testing.T) {
	g := newGoogle(t, gcpauthtest.New(t))
	signIn(t, g)
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"PATH=/usr/bin", "GOOGLE_APPLICATION_CREDENTIALS=/tmp/key.json",
		"CLOUDSDK_CONFIG=/tmp/gcloud", "GOOGLE_OAUTH_ACCESS_TOKEN=old", "TF_IN_AUTOMATION=1"}
	env, err := gcpauth.Environment(source, base)
	if err != nil {
		t.Fatal(err)
	}
	token, err := source.Token()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=/usr/bin", "TF_IN_AUTOMATION=1",
		"GOOGLE_OAUTH_ACCESS_TOKEN=" + token.AccessToken}
	if !slices.Equal(env, want) {
		t.Fatalf("environment %v", env)
	}
	if _, set := os.LookupEnv("GOOGLE_OAUTH_ACCESS_TOKEN"); set {
		t.Fatal("the token went into the environment of this program")
	}
}

func TestProjectsListsEveryPageByID(t *testing.T) {
	fake := gcpauthtest.New(t)
	fake.Projects = []gcpauth.Project{{ID: "zulu", Name: "Z"}, {ID: "alpha", Name: "A"},
		{ID: "mike", Name: "M"}}
	g := newGoogle(t, fake)
	signIn(t, g)
	source, err := g.TokenSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	projects, err := g.Projects(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	want := []gcpauth.Project{{ID: "alpha", Name: "A"}, {ID: "mike", Name: "M"},
		{ID: "zulu", Name: "Z"}}
	if !slices.Equal(projects, want) || count(fake, "projects.search") != 2 {
		t.Fatalf("projects %v, calls %v", projects, fake.Calls())
	}
}
