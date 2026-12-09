package signin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/statik/site-reliability-clanker/internal/store"
)

// A token lets a program work as a person: git, a script, the phone app, an AI client. The
// database holds only the hash of each token. The program shows the token as a bearer
// token, or as the password of basic authentication, which is what git does. The token has
// the role that its person has at each request, so a change of the role changes the token
// too. Its scope says where it works, and it never changes: a person makes a new token for
// another scope.

const (
	// KindDevice is a token of the device flow: clanker login, or the phone app.
	KindDevice = "device"
	// KindPersonal is a personal access token that a person made in the dashboard.
	KindPersonal = "personal"
	// MaxTokenDays is the longest life of a personal access token.
	MaxTokenDays = 90
	// maxTokenName is the longest name of a personal access token.
	maxTokenName = 60
	// deviceTokenName is the name of each token of the device flow.
	deviceTokenName = "clanker login"
	// ScopeAPI is the scope of a token that works on the API and on git.
	ScopeAPI = "api"
	// ScopeMCP is the scope of a token that works only on the MCP server, so that an AI
	// client with it cannot skip the rules of the server and call the API itself.
	ScopeMCP = "mcp"
)

// ErrNeedsBrowser means that a request that is not a browser session asked for a token. A
// program with a token must not make itself a token with a longer life.
var ErrNeedsBrowser = errors.New("only a person signed in to the dashboard in a browser can " +
	"make a token; a program with a token cannot make another one")

// ErrTokenNotValid means that the name or the life of a new token is not valid.
var ErrTokenNotValid = errors.New("the token is not valid")

// ErrNoToken means that no token of the person has this number.
var ErrNoToken = errors.New("no such token")

// Token is a token as a list shows it. It never holds the secret.
type Token struct {
	// Number names the token in the list and in a revocation.
	Number  int64  `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Scope   string `json:"scope"`
	Email   string `json:"email"`
	Created string `json:"created_at"`
	Expires string `json:"expires"`
}

// checkTokenName returns the name of a new token without the spaces around it, or an error
// when it is empty, too long or has a character that does not print.
func checkTokenName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxTokenName {
		return "", fmt.Errorf("%w: give it a name of 1 to %d characters, such as the machine "+
			"where git uses it", ErrTokenNotValid, maxTokenName)
	}
	for _, c := range name {
		if !unicode.IsPrint(c) {
			return "", fmt.Errorf("%w: the name has a character that does not print",
				ErrTokenNotValid)
		}
	}
	return name, nil
}

// checkScope returns an error when a scope is not one of ScopeAPI and ScopeMCP.
func checkScope(scope string) error {
	if scope != ScopeAPI && scope != ScopeMCP {
		return fmt.Errorf("%w: its scope is %q; give %s for git and scripts (the API and "+
			"git) or %s for an AI client (only the MCP server)", ErrTokenNotValid, scope,
			ScopeAPI, ScopeMCP)
	}
	return nil
}

// insertToken records the hash of a new token with the name, kind, scope and email of
// token, and returns the token as a list shows it.
func (s *Service) insertToken(ctx context.Context, secret string, token Token,
	life time.Duration) (Token, error) {
	now := s.now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM tokens WHERE expires <= $1`,
		store.FormatTime(now)); err != nil {
		return Token{}, fmt.Errorf("remove old tokens: %w", err)
	}
	token.Created, token.Expires = store.FormatTime(now), store.FormatTime(now.Add(life))
	if err := s.db.QueryRowContext(ctx, `INSERT INTO tokens (id, email, expires, created_at,
		name, kind, scope) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING number`, hash(secret),
		token.Email, token.Expires, token.Created, token.Name, token.Kind,
		token.Scope).Scan(&token.Number); err != nil {
		return Token{}, fmt.Errorf("record the token: %w", err)
	}
	return token, nil
}

// MakeToken makes a personal access token for the person of the browser session of r, with
// a name, a scope (ScopeAPI or ScopeMCP) and a life of 1 to MaxTokenDays days. It returns
// the token as a list shows it and the secret, which nothing shows again. A request that
// is not a browser session gets ErrNeedsBrowser.
func (s *Service) MakeToken(r *http.Request, name, scope string, days int) (Token, string,
	error) {
	email, err := s.BrowserEmail(r)
	if errors.Is(err, ErrNoSession) {
		return Token{}, "", ErrNeedsBrowser
	}
	if err != nil {
		return Token{}, "", err
	}
	if name, err = checkTokenName(name); err != nil {
		return Token{}, "", err
	}
	if err := checkScope(scope); err != nil {
		return Token{}, "", err
	}
	if days < 1 || days > MaxTokenDays {
		return Token{}, "", fmt.Errorf("%w: its life is %d days; give 1 to %d days",
			ErrTokenNotValid, days, MaxTokenDays)
	}
	secret, err := random()
	if err != nil {
		return Token{}, "", err
	}
	token, err := s.insertToken(r.Context(), secret, Token{Name: name, Kind: KindPersonal,
		Scope: scope, Email: email}, time.Duration(days)*24*time.Hour)
	if err != nil {
		return Token{}, "", err
	}
	return token, secret, nil
}

const tokenColumns = `number, name, kind, scope, email, created_at, expires`

// columns returns where a scan puts the columns of tokenColumns.
func (t *Token) columns() []any {
	return []any{&t.Number, &t.Name, &t.Kind, &t.Scope, &t.Email, &t.Created, &t.Expires}
}

// Tokens lists the tokens that did not end, newest first: those of the person with this
// email, or of every person when email is empty.
func (s *Service) Tokens(ctx context.Context, email string) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenColumns+` FROM tokens
		WHERE expires > $1 AND ($2 = '' OR lower(email) = lower($2)) ORDER BY number DESC`,
		store.FormatTime(s.now()), email)
	if err != nil {
		return nil, fmt.Errorf("list the tokens: %w", err)
	}
	defer rows.Close()
	tokens := []Token{}
	for rows.Next() {
		var t Token
		if err := rows.Scan(t.columns()...); err != nil {
			return nil, fmt.Errorf("read a token: %w", err)
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// RevokeToken removes the token with this number, so that the next request with it gets
// no access: a token of the person with this email, or of any person when email is empty.
// It returns the token that it removed, or ErrNoToken.
func (s *Service) RevokeToken(ctx context.Context, number int64, email string) (Token, error) {
	var t Token
	err := s.db.QueryRowContext(ctx, `DELETE FROM tokens WHERE number = $1
		AND ($2 = '' OR lower(email) = lower($2)) RETURNING `+tokenColumns, number,
		email).Scan(t.columns()...)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, fmt.Errorf("%w: %d", ErrNoToken, number)
	}
	if err != nil {
		return Token{}, fmt.Errorf("revoke token %d: %w", number, err)
	}
	return t, nil
}

// TokenOf returns the token whose secret a program shows, as a list shows it. It returns
// ErrNoSession when no token has the secret, and when the token ended or was revoked. The
// MCP server reads the token of each request with it: it takes a bearer token only, never
// the cookie of a browser, and its audit events name the token.
func (s *Service) TokenOf(ctx context.Context, secret string) (Token, error) {
	var t Token
	err := s.db.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM tokens WHERE id = $1
		AND expires > $2`, hash(secret), store.FormatTime(s.now())).Scan(t.columns()...)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNoSession
	}
	if err != nil {
		return Token{}, fmt.Errorf("read the token: %w", err)
	}
	return t, nil
}

// RequestToken returns the token that a request carries as a bearer token or as the
// password of basic authentication, as Email reads it. It returns ErrNoSession when the
// request carries a browser session or no token, and when no token that did not end has
// the secret. The API checks the scope of the token with it before each route.
func (s *Service) RequestToken(r *http.Request) (Token, error) {
	secret, table := presented(r)
	if table != "tokens" {
		return Token{}, ErrNoSession
	}
	return s.TokenOf(r.Context(), secret)
}
