package agent

import (
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

func TestOnlyAChangeOfTheEnvironmentAboveT0IsListedAsRecent(t *testing.T) {
	cases := []struct {
		name string
		item orchestrator.WorkItem
		want bool
	}{
		{"a change", orchestrator.WorkItem{Env: "prod", Tier: "T2"}, true},
		{"another environment", orchestrator.WorkItem{Env: "dev", Tier: "T2"}, false},
		{"an incident", orchestrator.WorkItem{Env: "prod", Tier: "T2",
			Kind: orchestrator.KindIncident}, false},
		{"no tier", orchestrator.WorkItem{Env: "prod"}, false},
		{"tier T0", orchestrator.WorkItem{Env: "prod", Tier: "T0"}, false},
	}
	for _, c := range cases {
		if got := isFinishedChange(c.item, "prod"); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
