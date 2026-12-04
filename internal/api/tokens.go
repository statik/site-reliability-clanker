package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/signin"
)

// TokenStore makes, lists and revokes the tokens with which a program works as a person:
// git on the command line, a script, the phone app. signin.Service is one.
type TokenStore interface {
	MakeToken(r *http.Request, name string, days int) (signin.Token, string, error)
	Tokens(ctx context.Context, email string) ([]signin.Token, error)
	RevokeToken(ctx context.Context, number int64, email string) (signin.Token, error)
	// TokenOf returns the token of a secret that did not end, or signin.ErrNoSession.
	TokenOf(ctx context.Context, secret string) (signin.Token, error)
}

// errNoTokens answers a request for tokens on a control plane with no sign-in.
var errNoTokens = notFound(errors.New("this control plane has no sign-in, so it has no tokens"))

// tokenOwner returns the email whose tokens the person behind the request may list and
// revoke: their own, or every token ("") for an admin.
func (s *Server) tokenOwner(r *http.Request) (orchestrator.User, string, error) {
	if s.Tokens == nil {
		return orchestrator.User{}, "", errNoTokens
	}
	user, err := s.currentUser(r)
	if err != nil {
		return orchestrator.User{}, "", err
	}
	if user.Role == "admin" {
		return user, "", nil
	}
	return user, user.Email, nil
}

// getTokens lists the tokens that did not end: those of the person, or all for an admin.
func (s *Server) getTokens(r *http.Request) (any, error) {
	_, owner, err := s.tokenOwner(r)
	if err != nil {
		return nil, err
	}
	return s.Tokens.Tokens(r.Context(), owner)
}

// tokenStatus maps an error of the token store to the status of the answer.
func tokenStatus(err error) error {
	switch {
	case errors.Is(err, signin.ErrNeedsBrowser):
		return forbidden(err)
	case errors.Is(err, signin.ErrTokenNotValid):
		return statusError{http.StatusBadRequest, err}
	case errors.Is(err, signin.ErrNoToken):
		return notFound(err)
	}
	return err
}

// postToken makes a personal access token for the person of the browser session. The
// answer holds the secret once: nothing shows it again.
func (s *Server) postToken(r *http.Request) (any, error) {
	user, _, err := s.tokenOwner(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Name string `json:"name"`
		Days int    `json:"days"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	token, secret, err := s.Tokens.MakeToken(r, body.Name, body.Days)
	if err != nil {
		return nil, tokenStatus(err)
	}
	s.Audit.MustAppend(audit.Event{Type: "token.made", Actor: user.Name,
		Summary: fmt.Sprintf("%s made the token %q until %s", user.Display, token.Name,
			token.Expires),
		Data: map[string]any{"token": token.Number, "name": token.Name, "kind": token.Kind,
			"email": token.Email, "expires": token.Expires}})
	return map[string]any{"token": token, "secret": secret}, nil
}

// deleteToken revokes a token of the person, or any token for an admin.
func (s *Server) deleteToken(r *http.Request) (any, error) {
	user, owner, err := s.tokenOwner(r)
	if err != nil {
		return nil, err
	}
	number, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, badRequest("token ID %q is not a number", r.PathValue("id"))
	}
	token, err := s.Tokens.RevokeToken(r.Context(), number, owner)
	if err != nil {
		return nil, tokenStatus(err)
	}
	s.Audit.MustAppend(audit.Event{Type: "token.revoked", Actor: user.Name,
		Summary: fmt.Sprintf("%s revoked the token %q of %s", user.Display, token.Name,
			token.Email),
		Data: map[string]any{"token": token.Number, "name": token.Name, "kind": token.Kind,
			"email": token.Email}})
	return token, nil
}
