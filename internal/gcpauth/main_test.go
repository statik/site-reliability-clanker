package gcpauth

import (
	"os"
	"strings"
	"testing"
)

// TestMain removes every Google sign-in of the environment and points the keychain tool at a
// path that does not exist, so that no test reaches Google or the keychain of this user.
func TestMain(m *testing.M) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if otherSignIn(name) || name == TestEndpointEnv {
			os.Unsetenv(name)
		}
	}
	securityPath = "/nonexistent/the-tests-never-run-the-keychain-tool"
	os.Exit(m.Run())
}
