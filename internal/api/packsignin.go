package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// packSignInClient sends the sign-in checks of generated inputs. It follows no redirect: a
// redirect could send the password to another address.
var packSignInClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// maxSignInAnswer is the most of the body of a sign-in answer that the core reads. It
// reads the body only to reuse the connection: the body can hold a session.
const maxSignInAnswer = 64 << 10

// packURL returns the address of an installed pack, the URL output of its layer.
func (s *Server) packURL(env string, p pack.Pack) (string, error) {
	outputs, err := store.LayerOutputs(s.Orch.DB, env, p.Layer)
	if err != nil {
		return "", err
	}
	address, _ := outputs[p.URLOutput].(string)
	if address == "" {
		return "", statusError{http.StatusConflict, fmt.Errorf("%s has no address yet: the "+
			"core shows its sign-in after %s has applied it", p.Title, p.Layer)}
	}
	return strings.TrimSuffix(address, "/"), nil
}

// checkSignIn signs in to the application at base with the value of a generated input, as
// the sign-in of the input says. It returns nil when the application lets the user in, an
// error of status 409 when it refuses the value, and one of status 502 when the core cannot
// tell. No error holds the value or the body of an answer.
func checkSignIn(ctx context.Context, base string, p pack.Pack, input pack.Input,
	value string) error {
	signIn := *input.SignIn
	request, err := signInRequest(ctx, base+signIn.Path, signIn, value)
	if err != nil {
		return err
	}
	answer, err := packSignInClient.Do(request)
	if err != nil {
		return statusError{http.StatusBadGateway, fmt.Errorf("the core could not check the "+
			"%s of %s: %w. The dashboard shows it only after it signs in as %s", input.Title,
			p.Title, err, signIn.User)}
	}
	defer answer.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(answer.Body, maxSignInAnswer)); err != nil {
		return statusError{http.StatusBadGateway, fmt.Errorf("read the sign-in answer of "+
			"%s: %w", p.Title, err)}
	}
	switch answer.StatusCode {
	case signIn.Status:
		return nil
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return statusError{http.StatusConflict, fmt.Errorf("the %s of %s that the core makes "+
			"does not sign in as %s (POST %s answers %d): a person changed the password in "+
			"%s or removed the user. The dashboard shows only a password that signs in; use "+
			"the one that the person set", input.Title, p.Title, signIn.User, signIn.Path,
			answer.StatusCode, p.Title)}
	}
	return statusError{http.StatusBadGateway, fmt.Errorf("the core could not check the %s "+
		"of %s: POST %s answers %d, not %d or a refusal. The dashboard shows it only after "+
		"it signs in as %s", input.Title, p.Title, signIn.Path, answer.StatusCode,
		signIn.Status, signIn.User)}
}

// signInRequest returns the POST of a sign-in with the value, as a JSON object or a form.
func signInRequest(ctx context.Context, address string, signIn pack.SignIn,
	value string) (*http.Request, error) {
	fields := signIn.Request(value)
	var body, contentType string
	switch signIn.Body {
	case pack.SignInJSON:
		encoded, err := json.Marshal(fields)
		if err != nil {
			return nil, fmt.Errorf("encode the sign-in as JSON: %w", err)
		}
		body, contentType = string(encoded), "application/json"
	case pack.SignInForm:
		form := url.Values{}
		for name, field := range fields {
			form.Set(name, field)
		}
		body, contentType = form.Encode(), "application/x-www-form-urlencoded"
	default:
		return nil, fmt.Errorf("the sign-in has the body %q; this version sends %q or %q",
			signIn.Body, pack.SignInJSON, pack.SignInForm)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address,
		strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("make the sign-in request: %w", err)
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("Accept", "application/json")
	return request, nil
}
