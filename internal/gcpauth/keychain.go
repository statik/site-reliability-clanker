package gcpauth

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// The item of the sign-in in the macOS keychain.
const (
	KeychainService = "dev.clanker.src.google-cloud"
	KeychainAccount = "sign-in"
)

// securityPath is the keychain tool of macOS. The program is built without cgo, so it keeps
// the tokens through this tool, as a generic password that only this user can read. The
// tests of this package set a path that does not exist.
var securityPath = "/usr/bin/security"

// notFound is the exit status of the keychain tool when the item does not exist.
const notFound = 44

// commandLimit is the longest command line that the keychain tool reads.
const commandLimit = 4096

// Keychain keeps the tokens as a generic password in the keychain of the user on macOS. The
// tokens go to the keychain tool on its standard input, never on its command line, which
// other programs of the machine can see.
type Keychain struct {
	Service string
	Account string
	// File is a keychain file, for a check against a keychain of its own. Empty means the
	// default keychain of the user.
	File string
	// Run runs the keychain tool with the arguments and the standard input, and returns
	// its output. Nil runs /usr/bin/security.
	Run func(stdin []byte, args ...string) ([]byte, error)
}

// Load reads the tokens from the keychain.
func (k Keychain) Load() ([]byte, error) {
	output, err := k.run(nil, k.with("find-generic-password", "-s", k.Service, "-a",
		k.Account, "-w")...)
	if exitStatus(err) == notFound {
		return nil, ErrNotSignedIn
	}
	if err != nil {
		return nil, keychainError("read", err)
	}
	secret, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(output)))
	if err != nil {
		return nil, fmt.Errorf("%w: the keychain item %s is not one that S.R.C. wrote",
			ErrNotSignedIn, k.Service)
	}
	return secret, nil
}

// Save writes the tokens into the keychain, then reads them back: the keychain tool can end
// with no error when it could not write.
func (k Keychain) Save(secret []byte) error {
	encoded := base64.StdEncoding.EncodeToString(secret)
	words := k.with("add-generic-password", "-U", "-s", k.Service, "-a", k.Account, "-w",
		encoded)
	command := strings.Join(words, " ") + "\n"
	if len(command) > commandLimit {
		return fmt.Errorf("the Google Cloud tokens are too long for the keychain (%d bytes)",
			len(command))
	}
	if _, err := k.run([]byte(command), "-i"); err != nil {
		return keychainError("save", err)
	}
	kept, err := k.Load()
	if err != nil || !bytes.Equal(kept, secret) {
		return fmt.Errorf("the macOS keychain did not keep the Google Cloud sign-in: unlock " +
			"the login keychain, then sign in again")
	}
	return nil
}

// Delete removes the tokens from the keychain.
func (k Keychain) Delete() error {
	_, err := k.run(nil, k.with("delete-generic-password", "-s", k.Service, "-a",
		k.Account)...)
	if err != nil && exitStatus(err) != notFound {
		return keychainError("remove", err)
	}
	return nil
}

// Name says where the tokens are.
func (k Keychain) Name() string { return "the macOS keychain (item " + k.Service + ")" }

// with adds the keychain file, when there is one, to the arguments of a command.
func (k Keychain) with(args ...string) []string {
	if k.File != "" {
		return append(args, k.File)
	}
	return args
}

func (k Keychain) run(stdin []byte, args ...string) ([]byte, error) {
	if k.Run != nil {
		return k.Run(stdin, args...)
	}
	command := exec.Command(securityPath, args...)
	command.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return output, nil
}

// exitStatus returns the exit status of a failed run of the keychain tool, or 0.
func exitStatus(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 0
}

func keychainError(operation string, err error) error {
	return fmt.Errorf("the macOS keychain could not %s the Google Cloud sign-in (%v): unlock "+
		"the login keychain and try again", operation, err)
}
