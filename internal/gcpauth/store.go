package gcpauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/oauth2"
)

// accountFile names the person of the sign-in. It holds no token.
const accountFile = "account.json"

// Account is the person of the sign-in.
type Account struct {
	Email    string    `json:"email"`
	SignedIn time.Time `json:"signed_in"`
}

// Secrets keeps the tokens of the sign-in.
type Secrets interface {
	// Load returns what Save kept, or an error that ErrNotSignedIn matches.
	Load() ([]byte, error)
	Save(secret []byte) error
	// Delete removes the tokens. It is no error when there are none.
	Delete() error
	// Name says where the tokens are, for a message.
	Name() string
}

// tokens are the tokens of the sign-in. No text form shows their values.
type tokens struct {
	Refresh string    `json:"refresh_token"`
	Access  string    `json:"access_token"`
	Type    string    `json:"token_type"`
	Expiry  time.Time `json:"expiry"`
}

// String names the tokens without their values.
func (t tokens) String() string { return "the tokens of a Google Cloud sign-in" }

// GoString names the tokens without their values.
func (t tokens) GoString() string { return t.String() }

func (t tokens) token() *oauth2.Token {
	return &oauth2.Token{AccessToken: t.Access, TokenType: t.Type, RefreshToken: t.Refresh,
		Expiry: t.Expiry}
}

func tokensOf(token *oauth2.Token) tokens {
	return tokens{Refresh: token.RefreshToken, Access: token.AccessToken,
		Type: token.TokenType, Expiry: token.Expiry}
}

func (g *Google) accountPath() string { return filepath.Join(g.Dir, accountFile) }

// Account returns the person of the sign-in, or an error that ErrNotSignedIn matches. It
// does not read the tokens.
func (g *Google) Account() (Account, error) {
	data, err := os.ReadFile(g.accountPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Account{}, ErrNotSignedIn
	case err != nil:
		return Account{}, fmt.Errorf("read the Google Cloud sign-in: %w", err)
	}
	var account Account
	if err := json.Unmarshal(data, &account); err != nil {
		return Account{}, fmt.Errorf("decode %s: %w; run `clanker gcp logout`, then sign "+
			"in again", g.accountPath(), err)
	}
	return account, nil
}

// keep saves the tokens, then the account, which makes the sign-in visible.
func (g *Google) keep(account Account, current tokens) error {
	if err := g.saveTokens(current); err != nil {
		return err
	}
	data, err := json.MarshalIndent(account, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the Google Cloud account: %w", err)
	}
	return writePrivate(g.accountPath(), data)
}

func (g *Google) saveTokens(current tokens) error {
	data, err := json.Marshal(current)
	if err != nil {
		return fmt.Errorf("encode the Google Cloud tokens: %w", err)
	}
	return g.Secrets.Save(data)
}

// loadTokens returns the tokens of the sign-in, or an error that ErrNotSignedIn matches.
func (g *Google) loadTokens() (tokens, error) {
	if _, err := g.Account(); err != nil {
		return tokens{}, err
	}
	data, err := g.Secrets.Load()
	if err != nil {
		return tokens{}, err
	}
	var current tokens
	if err := json.Unmarshal(data, &current); err != nil || current.Refresh == "" {
		return tokens{}, fmt.Errorf("%w: the tokens in %s cannot be read", ErrNotSignedIn,
			g.Secrets.Name())
	}
	return current, nil
}

// forget removes the account, then the tokens.
func (g *Google) forget() error {
	if err := os.Remove(g.accountPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the Google Cloud account: %w", err)
	}
	return g.Secrets.Delete()
}

// FileSecrets keeps the tokens in a file that only this user can read.
type FileSecrets struct{ Path string }

// Load reads the file.
func (f FileSecrets) Load() ([]byte, error) {
	data, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotSignedIn
	}
	if err != nil {
		return nil, fmt.Errorf("read the Google Cloud tokens: %w", err)
	}
	return data, nil
}

// Save writes the file with mode 0600.
func (f FileSecrets) Save(secret []byte) error { return writePrivate(f.Path, secret) }

// Delete removes the file.
func (f FileSecrets) Delete() error {
	if err := os.Remove(f.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the Google Cloud tokens: %w", err)
	}
	return nil
}

// Name names the file.
func (f FileSecrets) Name() string { return f.Path }

// writePrivate writes a file that only this user can read, in a directory that only this
// user can open, through a file beside it so that a reader never sees half of it.
func writePrivate(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
