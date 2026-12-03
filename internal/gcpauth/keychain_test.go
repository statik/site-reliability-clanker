package gcpauth

import (
	"bytes"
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
		words := strings.Fields(string(stdin))
		if words[0] != "add-generic-password" || !strings.HasSuffix(string(stdin), "\n") {
			f.t.Fatalf("stdin %q", stdin)
		}
		if !f.lose {
			f.value, f.kept = words[len(words)-1], true
		}
		return nil, nil
	case "find-generic-password":
		if !f.kept {
			return nil, missing()
		}
		return []byte(f.value + "\n"), nil
	case "delete-generic-password":
		if !f.kept {
			return nil, missing()
		}
		f.kept = false
		return nil, nil
	}
	f.t.Fatalf("args %v", args)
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
	got, err := keychain.Load()
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("load %q, %v", got, err)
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
	keychain := Keychain{Service: "dev.clanker.src.check-" + filepath.Base(t.TempDir()),
		Account: KeychainAccount, File: file}
	secret := []byte(`{"refresh_token":"check"}`)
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
