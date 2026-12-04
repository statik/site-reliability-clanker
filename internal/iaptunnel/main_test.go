package iaptunnel

import (
	"os"
	"strings"
	"testing"
)

// TestMain removes the cloud credentials of the environment, so that no test finds those
// of this user or reaches a cloud.
func TestMain(m *testing.M) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_") || strings.HasPrefix(name, "GOOGLE_") ||
			strings.HasPrefix(name, "CLOUDSDK_") {
			os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
}
