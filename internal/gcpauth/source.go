package gcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// Stored returns the token source of the sign-in of the home directory home, for the Go SDKs
// of Google: it renews the access token with the refresh token and keeps the new one. It
// returns an error that ErrNotSignedIn matches when this machine holds no sign-in; it then
// does not read the keychain.
func Stored(ctx context.Context, home string) (oauth2.TokenSource, error) {
	g, err := New(home)
	if err != nil {
		return nil, err
	}
	return g.TokenSource(ctx)
}

// TokenSource returns the token source of the sign-in. A refresh that Google refuses gives
// an error that ErrSignInEnded matches.
func (g *Google) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	current, err := g.loadTokens()
	if err != nil {
		return nil, err
	}
	client, err := g.LoadClient()
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, g.HTTP)
	renewing := g.config(client, "").TokenSource(ctx, current.token())
	return &savingSource{g: g, source: renewing, last: current.Access}, nil
}

// savingSource keeps each new access token of the sign-in, so that the next program starts
// with it.
type savingSource struct {
	g      *Google
	source oauth2.TokenSource

	mu   sync.Mutex
	last string
}

// Token returns a valid access token.
func (s *savingSource) Token() (*oauth2.Token, error) {
	token, err := s.source.Token()
	var refused *oauth2.RetrieveError
	switch {
	case errors.As(err, &refused) && refused.ErrorCode == "invalid_grant":
		return nil, fmt.Errorf("%w (Google answered invalid_grant)", ErrSignInEnded)
	case err != nil:
		return nil, fmt.Errorf("renew the Google Cloud access token: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if token.AccessToken != s.last {
		if err := s.g.saveTokens(tokensOf(token)); err != nil {
			return nil, err
		}
		s.last = token.AccessToken
	}
	return token, nil
}

// Identity is what `clanker gcp whoami` shows: never a token.
type Identity struct {
	Email string
	// Expires is when the current access token ends. The sign-in renews it.
	Expires time.Time
	// Where says where the tokens are.
	Where string
}

// WhoAmI returns the person of the sign-in and the end of a valid access token. It renews
// the access token when it ended, which also checks that Google still accepts the sign-in.
func (g *Google) WhoAmI(ctx context.Context) (Identity, error) {
	account, err := g.Account()
	if err != nil {
		return Identity{}, err
	}
	source, err := g.TokenSource(ctx)
	if err != nil {
		return Identity{}, err
	}
	token, err := source.Token()
	if err != nil {
		return Identity{}, err
	}
	return Identity{Email: account.Email, Expires: token.Expiry, Where: g.Secrets.Name()}, nil
}

// Logout revokes the refresh token at Google, then removes the sign-in from this machine.
// The sign-in is removed also when Google does not answer; the error then says how to
// revoke it by hand.
func (g *Google) Logout(ctx context.Context) error {
	current, err := g.loadTokens()
	if errors.Is(err, ErrNotSignedIn) {
		if err := g.forget(); err != nil {
			return err
		}
		return ErrNotSignedIn
	}
	if err != nil {
		return err
	}
	revoked := g.revoke(ctx, current.Refresh)
	if err := g.forget(); err != nil {
		return err
	}
	if revoked != nil {
		return fmt.Errorf("the sign-in is removed from this machine, but Google did not "+
			"confirm that it revoked it (%v): remove the access of S.R.C. at "+
			"https://myaccount.google.com/permissions", revoked)
	}
	return nil
}

// revoke revokes a token at Google. A token that Google does not know any more, because it
// was revoked or ended, counts as revoked.
func (g *Google) revoke(ctx context.Context, token string) error {
	body := strings.NewReader(url.Values{"token": {token}}.Encode())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, g.Endpoints.Revoke, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := g.HTTP.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK {
		return nil
	}
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&answer)
	if response.StatusCode == http.StatusBadRequest && answer.Error == "invalid_token" {
		return nil
	}
	return fmt.Errorf("the revoke endpoint answered HTTP %d %s", response.StatusCode,
		answer.Error)
}

// Environment returns the environment of one OpenTofu process: base without any other
// Google sign-in, with GOOGLE_OAUTH_ACCESS_TOKEN set to a valid access token. The token
// ends after about an hour, so each process gets its own.
func Environment(source oauth2.TokenSource, base []string) ([]string, error) {
	token, err := source.Token()
	if err != nil {
		return nil, err
	}
	env := []string{}
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if !otherSignIn(name) {
			env = append(env, entry)
		}
	}
	return append(env, "GOOGLE_OAUTH_ACCESS_TOKEN="+token.AccessToken), nil
}

// otherSignIn reports whether a variable gives OpenTofu or the Google SDKs a sign-in other
// than the one of S.R.C., which would win over it or change who acts.
func otherSignIn(name string) bool {
	switch name {
	case "GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS",
		"GOOGLE_CLOUD_KEYFILE_JSON", "GCLOUD_KEYFILE_JSON",
		"GOOGLE_IMPERSONATE_SERVICE_ACCOUNT", "GOOGLE_BACKEND_CREDENTIALS":
		return true
	}
	return strings.HasPrefix(name, "CLOUDSDK_")
}
