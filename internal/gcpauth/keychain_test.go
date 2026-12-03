package gcpauth

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeKeychain stands in for the keychain tool: it keeps one item and records each run.
type fakeKeychain struct {
	t     *testing.T
	value string
	kept  bool
	// lose makes an add end with no error and keep nothing, as the tool can.
	lose bool
	runs [][]string
}

// missing is the exit status 44 of the keychain tool, from a real process.
func missing() error {
	return exec.Command("/bin/sh", "-c", "exit 44").Run()
}

func (f *fakeKeychain) run(stdin []byte, args ...string) ([]byte, error) {
	f.runs = append(f.runs, args)
	switch args[0] {
	case "-i":
		f.add(stdin)
		return nil, nil
	case "find-generic-password":
		return f.find()
	case "delete-generic-password":
		return f.remove()
	}
	f.t.Fatalf("args %v", args)
	return nil, nil
}

// add keeps the value of an add-generic-password command on the standard input.
func (f *fakeKeychain) add(stdin []byte) {
	words := strings.Fields(string(stdin))
	if words[0] != "add-generic-password" || !strings.HasSuffix(string(stdin), "\n") {
		f.t.Fatalf("stdin %q", stdin)
	}
	if !f.lose {
		f.value, f.kept = words[len(words)-1], true
	}
}

func (f *fakeKeychain) find() ([]byte, error) {
	if !f.kept {
		return nil, missing()
	}
	return []byte(f.value + "\n"), nil
}

func (f *fakeKeychain) remove() ([]byte, error) {
	if !f.kept {
		return nil, missing()
	}
	f.kept = false
	return nil, nil
}

func TestTheKeychainGetsTheTokensOnItsInputOnly(t *testing.T) {
	fake := &fakeKeychain{t: t}
	keychain := Keychain{Service: KeychainService, Account: KeychainAccount, Run: fake.run}
	secret := []byte(`{"refresh_token":"1//secret-value"}`)
	if err := keychain.Save(secret); err != nil {
		t.Fatal(err)
	}
	for _, args := range fake.runs {
		if strings.Contains(strings.Join(args, " "), "secret-value") {
			t.Fatalf("the token is on the command line: %v", args)
		}
	}
	if got, err := keychain.Load(); err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("load %q, %v", got, err)
	}
}

func TestTheKeychainRemovesTheItem(t *testing.T) {
	fake := &fakeKeychain{t: t}
	keychain := Keychain{Service: KeychainService, Account: KeychainAccount, Run: fake.run}
	if err := keychain.Save([]byte("sign-in")); err != nil {
		t.Fatal(err)
	}
	if err := keychain.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := keychain.Load(); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("a removed item gave %v", err)
	}
	if err := keychain.Delete(); err != nil {
		t.Fatalf("removing a missing item gave %v", err)
	}
}

func TestAKeychainThatKeepsNothingIsAnError(t *testing.T) {
	fake := &fakeKeychain{t: t, lose: true}
	keychain := Keychain{Service: KeychainService, Account: KeychainAccount, Run: fake.run}
	if err := keychain.Save([]byte("tokens")); err == nil ||
		!strings.Contains(err.Error(), "keychain") {
		t.Fatalf("error %v", err)
	}
}

// largestSecret is as long as what the store keeps for a refresh token of 512 bytes, the most
// that Google documents. Its first bytes encode to + and /, so that its base64 form tests the
// whole alphabet; the rest is random.
func largestSecret(t *testing.T) []byte {
	t.Helper()
	size := len(`{"refresh_token":""}`) + 512
	secret := make([]byte, size)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	copy(secret, []byte{0xfb, 0xff, 0xbf})
	if encoded := base64.StdEncoding.EncodeToString(secret); !strings.HasPrefix(encoded, "+/+/") {
		t.Fatalf("the secret does not test + and /: %s", encoded[:8])
	}
	return secret
}

func TestTheLargestSignInFitsTheKeychainTool(t *testing.T) {
	fake := &fakeKeychain{t: t}
	keychain := Keychain{Service: KeychainService, Account: KeychainAccount, Run: fake.run}
	secret := largestSecret(t)
	if err := keychain.Save(secret); err != nil {
		t.Fatal(err)
	}
	if got, err := keychain.Load(); err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("load %q, %v", got, err)
	}
}

func TestTheTestsCannotRunTheKeychainTool(t *testing.T) {
	keychain := Keychain{Service: KeychainService, Account: KeychainAccount}
	if _, err := keychain.Load(); err == nil || errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("the keychain tool ran: %v", err)
	}
}

// TestTheKeychainKeepsTheTokensInAKeychainOfItsOwn runs the real keychain tool against a
// keychain file of its own, with an item name of its own, when CLANKER_KEYCHAIN_CHECK=1 on
// macOS. It never writes the keychain of the user: it checks the file of the keychain first,
// because the tool writes into the default keychain when it cannot open the one it is given.
func TestTheKeychainKeepsTheTokensInAKeychainOfItsOwn(t *testing.T) {
	keychain := Keychain{Service: "dev.clanker.src.check-" + filepath.Base(t.TempDir()),
		Account: KeychainAccount, File: keychainOfItsOwn(t)}
	secret := largestSecret(t)
	if err := keychain.Save(secret); err != nil {
		t.Fatal(err)
	}
	if got, err := keychain.Load(); err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("load %q, %v", got, err)
	}
	elsewhere := Keychain{Service: keychain.Service, Account: KeychainAccount}
	if _, err := elsewhere.Load(); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("the item is in the keychain of the user too: %v", err)
	}
	if err := keychain.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := keychain.Load(); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("the item is still there: %v", err)
	}
}

// keychainOfItsOwn creates a keychain file for the test, removes it at the end, and lets the
// test run the real keychain tool. Without CLANKER_KEYCHAIN_CHECK=1 on macOS it skips the
// test.
func keychainOfItsOwn(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" || os.Getenv("CLANKER_KEYCHAIN_CHECK") != "1" {
		t.Skip("set CLANKER_KEYCHAIN_CHECK=1 on macOS to run the keychain tool")
	}
	tool := "/usr/bin/security"
	file := filepath.Join(t.TempDir(), "check.keychain-db")
	if output, err := exec.Command(tool, "create-keychain", "-p", "check",
		file).CombinedOutput(); err != nil {
		t.Fatalf("create the keychain: %v: %s", err, output)
	}
	t.Cleanup(func() { _ = exec.Command(tool, "delete-keychain", file).Run() })
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("the keychain file is not there: %v", err)
	}
	saved := securityPath
	securityPath = tool
	t.Cleanup(func() { securityPath = saved })
	return file
}
