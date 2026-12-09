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
// git on the command line, a script, the phone app, an AI client. signin.Service is one.
type TokenStore interface {
	MakeToken(r *http.Request, name, scope string, days int) (signin.Token, string, error)
	Tokens(ctx context.Context, email string) ([]signin.Token, error)
	RevokeToken(ctx context.Context, number int64, email string) (signin.Token, error)
	// TokenOf returns the token of a secret that did not end, or signin.ErrNoSession.
	TokenOf(ctx context.Context, secret string) (signin.Token, error)
	// RequestToken returns the token of a request, as the sign-in reads it, or
	// signin.ErrNoSession for a browser session, no token and a token that ended.
	RequestToken(r *http.Request) (signin.Token, error)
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
		Name  string `json:"name"`
		Scope string `json:"scope"`
		Days  int    `json:"days"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	token, secret, err := s.Tokens.MakeToken(r, body.Name, body.Scope, body.Days)
	if err != nil {
		return nil, tokenStatus(err)
	}
	s.Audit.MustAppend(audit.Event{Type: "token.made", Actor: user.Name,
		Summary: fmt.Sprintf("%s made the token %q of scope %s until %s", user.Display,
			token.Name, token.Scope, token.Expires),
		Data: map[string]any{"token": token.Number, "name": token.Name, "kind": token.Kind,
			"scope": token.Scope, "email": token.Email, "expires": token.Expires}})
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

// outOfScope refuses a request with a token whose scope does not cover its path, and
// reports whether it refused it. A token of scope api works on each path. A token of scope
// mcp works only on MCPPath: the API and git refuse it, so that an AI client cannot skip
// the rules of the MCP server. The gate calls it for each request before the route, so no
// route can forget the check. The refusal records token.refused with the route and the
// scope.
func (s *Server) outOfScope(w http.ResponseWriter, r *http.Request) bool {
	if s.Tokens == nil || r.URL.Path == MCPPath {
		return false
	}
	token, err := s.Tokens.RequestToken(r)
	if errors.Is(err, signin.ErrNoSession) {
		return false
	}
	if err != nil {
		refuse(w, r, fmt.Errorf("check the scope of the token: %w", err))
		return true
	}
	if token.Scope == signin.ScopeAPI {
		return false
	}
	route := cleanName(r.Method + " " + r.URL.Path)
	actor, who := token.Email, token.Email
	if user, err := s.Orch.GetUserByEmail(token.Email); err == nil {
		actor, who = user.Name, user.Display
	}
	s.Audit.MustAppend(audit.Event{Type: "token.refused", Actor: actor,
		Summary: fmt.Sprintf("The token %q of %s, of scope %s, was refused on %s", token.Name,
			who, token.Scope, route),
		Data: map[string]any{"token": token.Number, "name": token.Name, "kind": token.Kind,
			"scope": token.Scope, "email": token.Email, "route": route}})
	refusal(w, r, http.StatusForbidden, fmt.Sprintf("the token %q has the scope %s: it works "+
		"only on the MCP server at %s, not on %s. For the API and git, make a token for git "+
		"and scripts in Settings of the dashboard", token.Name, token.Scope, MCPPath, route))
	return true
}
