package orchestrator

import "testing"

// Until slice 8, only the changes that people push run plans on Google Cloud (#388). The
// other targets keep the work that the control plane proposes itself.
func TestOnlyGoogleCloudRunsOnlyThePushedChanges(t *testing.T) {
	for cloud, want := range map[string]bool{"gcp": true, "aws": false, "local": false} {
		if got := (EnvConfig{Cloud: cloud}).OnlyPushedChanges(); got != want {
			t.Errorf("%s: only pushed changes %v, want %v", cloud, got, want)
		}
	}
}
