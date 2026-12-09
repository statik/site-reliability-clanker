package setup

import (
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
)

// TestMain sends each call of the AWS SDK that no stand-in of a test answers to a closed
// port on this machine, so that no test reaches AWS. It removes the Google sign-ins of the
// environment and sends the Google sign-in of S.R.C. to a closed port too, which also keeps
// its tokens in a file under HOME, never in the keychain. HOME is a new directory, so that no
// test reads or writes ~/.clanker/gcp of this user.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "clanker-test-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_ENDPOINT_URL_") || strings.HasPrefix(name, "GOOGLE_") ||
			strings.HasPrefix(name, "CLOUDSDK_") {
			os.Unsetenv(name)
		}
	}
	os.Setenv("AWS_ENDPOINT_URL", "http://127.0.0.1:9")
	os.Setenv(gcpauth.TestEndpointEnv, "http://127.0.0.1:9")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
