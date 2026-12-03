package gcpauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// accountFile names the person of the sign-in. It holds no token.
const accountFile = "account.json"

// Account is the person of the sign-in.
type Account struct {
	Email    string    `json:"email"`
	SignedIn time.Time `json:"signed_in"`
}

// Secrets keeps the refresh token of the sign-in. The access tokens stay in the memory of
// each program, which gets a new one when it starts.
type Secrets interface {
	// Load returns what Save kept, or an error that ErrNotSignedIn matches.
	Load() ([]byte, error)
	Save(secret []byte) error
	// Delete removes the refresh token. It is no error when there is none.
	Delete() error
	// Name says where the refresh token is, for a message.
	Name() string
}

// stored is what Secrets keeps. No text form shows its value.
type stored struct {
	Refresh string `json:"refresh_token"`
}

// String names the stored sign-in without its value.
func (s stored) String() string { return "the refresh token of a Google Cloud sign-in" }

// GoString names the stored sign-in without its value.
func (s stored) GoString() string { return s.String() }

func (g *Google) accountPath() string { return filepath.Join(g.Dir, accountFile) }

// Account returns the person of the sign-in, or an error that ErrNotSignedIn matches. It
// does not read the refresh token.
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

// keep saves the refresh token, then the account, which makes the sign-in visible.
func (g *Google) keep(account Account, refresh string) error {
	if err := g.saveRefresh(refresh); err != nil {
		return err
	}
	data, err := json.MarshalIndent(account, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the Google Cloud account: %w", err)
	}
	return writePrivate(g.accountPath(), data)
}

func (g *Google) saveRefresh(refresh string) error {
	data, err := json.Marshal(stored{Refresh: refresh})
	if err != nil {
		return fmt.Errorf("encode the Google Cloud sign-in: %w", err)
	}
	return g.Secrets.Save(data)
}

// loadRefresh returns the refresh token of the sign-in, or an error that ErrNotSignedIn
// matches.
func (g *Google) loadRefresh() (string, error) {
	if _, err := g.Account(); err != nil {
		return "", err
	}
	data, err := g.Secrets.Load()
	if err != nil {
		return "", err
	}
	var current stored
	if err := json.Unmarshal(data, &current); err != nil || current.Refresh == "" {
		return "", fmt.Errorf("%w: the sign-in in %s cannot be read", ErrNotSignedIn,
			g.Secrets.Name())
	}
	return current.Refresh, nil
}

// forget removes the account, then the refresh token.
func (g *Google) forget() error {
	if err := os.Remove(g.accountPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the Google Cloud account: %w", err)
	}
	return g.Secrets.Delete()
}

// FileSecrets keeps the refresh token in a file that only this user can read.
type FileSecrets struct{ Path string }

// Load reads the file.
func (f FileSecrets) Load() ([]byte, error) {
	data, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotSignedIn
	}
	if err != nil {
		return nil, fmt.Errorf("read the Google Cloud sign-in: %w", err)
	}
	return data, nil
}

// Save writes the file with mode 0600.
func (f FileSecrets) Save(secret []byte) error { return writePrivate(f.Path, secret) }

// Delete removes the file.
func (f FileSecrets) Delete() error {
	if err := os.Remove(f.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the Google Cloud sign-in: %w", err)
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
