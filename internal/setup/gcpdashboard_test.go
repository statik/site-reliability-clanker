package setup

import (
	"net/http"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
)

// The transport of the tunnel opens streams to the name of the dashboard on 443 only.
func TestTheTunnelOfTheInstallerReachesOnlyTheDashboard(t *testing.T) {
	transport := tunnelTransport(&http.Client{}, stageDashboard, nil, iaptunnel.Target{})
	for _, address := range []string{"src-test-idp.gcp.example.com:443",
		stageDashboard + ":80", "10.20.0.5:443"} {
		if _, err := transport.DialContext(t.Context(), "tcp", address); err == nil ||
			!strings.Contains(err.Error(), "the tunnel reaches "+stageDashboard+":443 only") {
			t.Errorf("%s: %v", address, err)
		}
	}
}
