package gcpauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
)

// Login is a sign-in that waits for the person in the browser.
type Login struct {
	// URL is the page of Google where the person signs in.
	URL  string
	done chan loginResult
	stop context.CancelFunc
}

type loginResult struct {
	account Account
	err     error
}

// answer is what the browser brought back to the loopback address.
type answer struct {
	code string
	err  error
}

// StartLogin starts a sign-in: it listens on a random port of 127.0.0.1 for the answer of
// Google and returns the page where the person signs in. The caller opens it in the browser
// and calls Wait. The sign-in ends after the wait of g, or when ctx ends.
func (g *Google) StartLogin(ctx context.Context) (*Login, error) {
	client, err := g.LoadClient()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on the loopback address for the Google sign-in: %w", err)
	}
	config := g.config(client, "http://"+listener.Addr().String())
	state, err := randomText()
	if err != nil {
		listener.Close()
		return nil, err
	}
	verifier := oauth2.GenerateVerifier()
	ctx, stop := context.WithTimeout(ctx, g.wait())
	login := &Login{URL: config.AuthCodeURL(state, oauth2.AccessTypeOffline,
		oauth2.S256ChallengeOption(verifier)), done: make(chan loginResult, 1), stop: stop}
	go func() {
		defer stop()
		code, err := g.awaitCode(ctx, listener, state)
		if err != nil {
			login.done <- loginResult{err: err}
			return
		}
		account, err := g.finish(ctx, config, client, code, verifier)
		login.done <- loginResult{account: account, err: err}
	}()
	return login, nil
}

// Wait returns the account of the sign-in when the person signed in, or why the sign-in
// failed.
func (l *Login) Wait(ctx context.Context) (Account, error) {
	select {
	case result := <-l.done:
		return result.account, result.err
	case <-ctx.Done():
		l.stop()
		return Account{}, ctx.Err()
	}
}

// Stop ends a sign-in that still waits.
func (l *Login) Stop() { l.stop() }

func (g *Google) config(client Client, redirect string) *oauth2.Config {
	return &oauth2.Config{ClientID: client.ID, ClientSecret: client.Secret,
		RedirectURL: redirect, Scopes: Scopes,
		Endpoint: oauth2.Endpoint{AuthURL: g.Endpoints.Auth, TokenURL: g.Endpoints.Token,
			AuthStyle: oauth2.AuthStyleInParams}}
}

// awaitCode serves the loopback address until the browser brings the answer of Google, and
// returns its code.
func (g *Google) awaitCode(ctx context.Context, listener net.Listener, state string) (string,
	error) {
	answers := make(chan answer, 1)
	server := &http.Server{Handler: callback(listener.Addr().String(), state, answers),
		ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	// The page of the answer reaches the browser before the server stops.
	defer func() {
		stopping, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(stopping)
	}()
	select {
	case got := <-answers:
		return got.code, got.err
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("nobody signed in to Google in the browser in %s: start "+
				"the sign-in again", g.wait())
		}
		return "", fmt.Errorf("the Google sign-in stopped: %w", ctx.Err())
	}
}

// callback answers the browser at the loopback address. The first answer that carries a
// state decides the sign-in; a state that is not the one of this sign-in ends it.
func callback(host, state string, answers chan<- answer) http.Handler {
	var decided atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Host != host || r.URL.Path != "/" || !query.Has("state") {
			http.NotFound(w, r)
			return
		}
		if decided.Swap(true) {
			page(w, http.StatusConflict, "This sign-in has already ended. Go back to S.R.C.")
			return
		}
		got := answerOf(query.Get("state"), state, query.Get("code"), query.Get("error"))
		if got.err != nil {
			page(w, http.StatusBadRequest, "The sign-in failed: "+got.err.Error()+
				". Go back to S.R.C. and sign in again.")
		} else {
			page(w, http.StatusOK, "You are signed in to Google Cloud. Close this tab and "+
				"go back to S.R.C.")
		}
		answers <- got
	})
}

// answerOf checks an answer of Google: its state, then its error or its code.
func answerOf(gotState, wantState, code, refused string) answer {
	switch {
	case subtle.ConstantTimeCompare([]byte(gotState), []byte(wantState)) != 1:
		return answer{err: errors.New("the answer to the loopback address does not carry " +
			"the state of this sign-in, so S.R.C. refused it")}
	case refused == "access_denied":
		return answer{err: errors.New("you did not allow S.R.C. to use your Google account")}
	case refused != "":
		return answer{err: fmt.Errorf("Google refused the sign-in: %s", refused)}
	case code == "":
		return answer{err: errors.New("Google gave no authorization code")}
	}
	return answer{code: code}
}

// page writes a short page for the browser at the loopback address.
func page(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html><meta charset=utf-8><title>S.R.C.</title>"+
		"<p style=\"font-family:sans-serif\">%s</p>", html.EscapeString(text))
}

// finish exchanges the code for the tokens with the PKCE verifier, checks what Google
// granted and keeps the sign-in.
func (g *Google) finish(ctx context.Context, config *oauth2.Config, client Client, code,
	verifier string) (Account, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, g.HTTP)
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Account{}, fmt.Errorf("get the tokens of the Google sign-in: %w", err)
	}
	if token.RefreshToken == "" {
		return Account{}, errors.New("Google gave no refresh token: sign in again")
	}
	if granted := strings.Fields(fmt.Sprint(token.Extra("scope"))); !slices.Contains(granted,
		ScopeCloudPlatform) {
		return Account{}, errors.New("you did not allow S.R.C. to use Google Cloud: sign in " +
			"again and allow access to your Google Cloud data")
	}
	email, err := g.emailOf(token, client)
	if err != nil {
		return Account{}, err
	}
	account := Account{Email: email, SignedIn: time.Now().UTC()}
	if err := g.keep(account, token.RefreshToken); err != nil {
		return Account{}, err
	}
	return account, nil
}

// emailOf reads the email address from the ID token of the sign-in. The token came from the
// token endpoint of Google over TLS, so the program checks its issuer and its audience and
// not its signature (OpenID Connect Core 1.0, section 3.1.3.7).
func (g *Google) emailOf(token *oauth2.Token, client Client) (string, error) {
	raw, _ := token.Extra("id_token").(string)
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", errors.New("Google gave no ID token: sign in again")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("decode the ID token of the Google sign-in: %w", err)
	}
	var claims struct {
		Issuer   string `json:"iss"`
		Audience string `json:"aud"`
		Email    string `json:"email"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("decode the ID token of the Google sign-in: %w", err)
	}
	issuers := []string{g.Endpoints.Issuer, strings.TrimPrefix(g.Endpoints.Issuer, "https://")}
	switch {
	case !slices.Contains(issuers, claims.Issuer):
		return "", fmt.Errorf("the ID token of the sign-in comes from %q, not from Google",
			claims.Issuer)
	case claims.Audience != client.ID:
		return "", errors.New("the ID token of the sign-in is for another OAuth client")
	case claims.Email == "":
		return "", errors.New("Google gave no email address: sign in again and allow S.R.C. " +
			"to see it")
	}
	return claims.Email, nil
}

// randomText returns 32 random bytes as URL-safe text.
func randomText() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make the state of the Google sign-in: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
