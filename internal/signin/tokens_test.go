package signin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/store"
)

// browserRequest returns a request that carries the cookies of the browser of the site.
func (s *site) browserRequest(t *testing.T) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, s.url+"/api/v1/tokens", nil)
	if err != nil {
		t.Fatal(err)
	}
	address, err := url.Parse(s.url)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range s.browser.Jar.Cookies(address) {
		request.AddCookie(cookie)
	}
	return request
}

// mustMake makes a personal access token in the browser of the site.
func (s *site) mustMake(t *testing.T, name string, days int) (Token, string) {
	t.Helper()
	token, secret, err := s.service.MakeToken(s.browserRequest(t), name, days)
	if err != nil || secret == "" {
		t.Fatalf("make the token %q: %+v, %v", name, token, err)
	}
	return token, secret
}

// expectWho fails the test unless a request with the token as a bearer token gets status.
func (p program) expectWho(secret string, status int) {
	p.t.Helper()
	if got, text := p.who("Bearer " + secret); got != status {
		p.t.Fatalf("a request with the token answered %d %q, want %d", got, text, status)
	}
}

// expectList fails the test unless the tokens of email are want.
func (s *site) expectList(t *testing.T, email string, want ...Token) {
	t.Helper()
	listed, err := s.service.Tokens(context.Background(), email)
	if err != nil || len(listed) != len(want) {
		t.Fatalf("the tokens of %q: %+v, %v; want %+v", email, listed, err, want)
	}
	for i := range want {
		if listed[i] != want[i] {
			t.Fatalf("token %d of %q is %+v, want %+v", i, email, listed[i], want[i])
		}
	}
}

// expectRefused fails the test unless the request makes no token and gets ErrNeedsBrowser.
func (s *site) expectRefused(t *testing.T, request *http.Request, what string) {
	t.Helper()
	if _, _, err := s.service.MakeToken(request, "more", 90); !errors.Is(err, ErrNeedsBrowser) {
		t.Errorf("%s made a token: %v", what, err)
	}
}

func TestAPersonMakesATokenThatGitCanUseAndTheDatabaseKeepsOnlyItsHash(t *testing.T) {
	s, p := signedIn(t)
	token, secret := s.mustMake(t, "  laptop  ", 30)
	want := Token{Number: token.Number, Name: "laptop", Kind: KindPersonal,
		Email: "alice@example.com", Created: token.Created,
		Expires: store.FormatTime(store.ParseTime(token.Created).Add(30 * 24 * time.Hour))}
	if token != want {
		t.Fatalf("the new token: %+v, want %+v", token, want)
	}
	p.expectWho(secret, http.StatusOK)
	var stored string
	if err := s.service.db.QueryRow(`SELECT id FROM tokens WHERE number = $1`,
		token.Number).Scan(&stored); err != nil || stored != hash(secret) {
		t.Fatalf("the database holds %q for the token (%v), want only its hash", stored, err)
	}
	s.expectList(t, "ALICE@example.com", token)
}

func TestOnlyABrowserSessionMakesAToken(t *testing.T) {
	s, _ := signedIn(t)
	token, secret := s.mustMake(t, "laptop", 1)
	// A program with a token must not make its own successor.
	request, err := http.NewRequest(http.MethodPost, s.url+"/api/v1/tokens", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	s.expectRefused(t, request, "a token as a bearer token")
	request.Header.Del("Authorization")
	request.SetBasicAuth("git", secret)
	s.expectRefused(t, request, "a token as a password")
	request.Header.Del("Authorization")
	s.expectRefused(t, request, "a request with no sign-in")
	s.expectList(t, "", token)
}

func TestATokenNeedsAGoodNameAndALifeOfOneToNinetyDays(t *testing.T) {
	s, _ := signedIn(t)
	for _, tc := range []struct {
		name string
		days int
	}{{"", 30}, {"   ", 30}, {strings.Repeat("x", maxTokenName+1), 30}, {"tab\there", 30},
		{"laptop", 0}, {"laptop", -1}, {"laptop", MaxTokenDays + 1}} {
		_, _, err := s.service.MakeToken(s.browserRequest(t), tc.name, tc.days)
		if !errors.Is(err, ErrTokenNotValid) {
			t.Errorf("name %q, %d days: error = %v, want ErrTokenNotValid", tc.name, tc.days, err)
		}
	}
	s.mustMake(t, strings.Repeat("é", maxTokenName), 1)
	s.mustMake(t, "longest", MaxTokenDays)
}

func TestARevokedTokenGivesNoAccessAndOnlyItsPersonOrAnAdminRevokesIt(t *testing.T) {
	s, p := signedIn(t)
	token, secret := s.mustMake(t, "laptop", 7)
	ctx := context.Background()
	if _, err := s.service.RevokeToken(ctx, token.Number, "bob@example.com"); !errors.Is(err,
		ErrNoToken) {
		t.Fatalf("bob revoked the token of alice: %v", err)
	}
	p.expectWho(secret, http.StatusOK)
	if revoked, err := s.service.RevokeToken(ctx, token.Number, "Alice@Example.com"); err != nil ||
		revoked != token {
		t.Fatalf("alice revoked %+v, %v; want %+v", revoked, err, token)
	}
	p.expectWho(secret, http.StatusUnauthorized)
	if _, err := s.service.RevokeToken(ctx, token.Number, ""); !errors.Is(err, ErrNoToken) {
		t.Fatalf("a second revocation: %v", err)
	}
	// An admin revokes the token of any person: the email is empty.
	other, _ := s.mustMake(t, "desktop", 7)
	if _, err := s.service.RevokeToken(ctx, other.Number, ""); err != nil {
		t.Fatalf("the revocation of any token: %v", err)
	}
	s.expectList(t, "")
}

func TestTheListHasTheTokensOfTheDeviceFlowAndNoTokenThatEnded(t *testing.T) {
	s, p := signedIn(t)
	device, code := p.start()
	if status, _ := s.decide(t, code, "approve"); status != http.StatusOK {
		t.Fatalf("the approval answered %d", status)
	}
	if status, _ := p.token(device); status != http.StatusOK {
		t.Fatalf("the token answered %d", status)
	}
	short, _ := s.mustMake(t, "short", 1)
	listed, err := s.service.Tokens(context.Background(), "alice@example.com")
	if err != nil || len(listed) != 2 || listed[1].Kind != KindDevice ||
		listed[1].Name != deviceTokenName {
		t.Fatalf("the list: %+v, %v", listed, err)
	}
	s.expectList(t, "alice@example.com", short, listed[1])
	// Two days later the token of the device flow and the token of one day have ended.
	s.service.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	s.expectList(t, "")
}

// expectNoToken fails the test unless TokenOf finds no token for the secret.
func (s *site) expectNoToken(t *testing.T, secret, what string) {
	t.Helper()
	if got, err := s.service.TokenOf(context.Background(), secret); !errors.Is(err,
		ErrNoSession) {
		t.Errorf("%s: %+v, %v; want ErrNoSession", what, got, err)
	}
}

func TestTokenOfNamesTheTokenOfASecretUntilItEndsOrIsRevoked(t *testing.T) {
	s, _ := signedIn(t)
	token, secret := s.mustMake(t, "assistant", 1)
	if got, err := s.service.TokenOf(context.Background(), secret); err != nil || got != token {
		t.Fatalf("TokenOf: %+v, %v; want %+v", got, err, token)
	}
	s.expectNoToken(t, secret+"x", "another secret")
	s.expectNoToken(t, "", "no secret")
	// The cookie of a browser session is not a token.
	for _, cookie := range s.browserRequest(t).Cookies() {
		s.expectNoToken(t, cookie.Value, "the cookie "+cookie.Name)
	}
	s.service.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	s.expectNoToken(t, secret, "a token that ended")
	s.service.now = time.Now
	if _, err := s.service.RevokeToken(context.Background(), token.Number, ""); err != nil {
		t.Fatal(err)
	}
	s.expectNoToken(t, secret, "a revoked token")
}
