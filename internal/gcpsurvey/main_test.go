package gcpsurvey

import (
	"os"
	"strings"
	"testing"
)

// TestMain removes every Google sign-in of the environment, so that no client of a test
// finds credentials of this user, and no test reaches Google.
func TestMain(m *testing.M) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GOOGLE_") || strings.HasPrefix(name, "CLOUDSDK_") {
			os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
}
