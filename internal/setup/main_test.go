package setup

import (
	"os"
	"strings"
	"testing"
)

// TestMain sends each call of the AWS SDK that no stand-in of a test answers to a closed
// port on this machine, so that no test reaches AWS.
func TestMain(m *testing.M) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_ENDPOINT_URL_") {
			os.Unsetenv(name)
		}
	}
	os.Setenv("AWS_ENDPOINT_URL", "http://127.0.0.1:9")
	os.Exit(m.Run())
}
