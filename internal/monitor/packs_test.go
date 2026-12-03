package monitor

import (
	"context"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

// twoPacks returns a monitor of the second pack, deployed at a test server, in an
// environment that also has the example pack, which is not deployed.
func twoPacks(t *testing.T) (*Monitor, pack.Pack) {
	t.Helper()
	second := packtest.Second(t)
	m, _ := deployed(t, second, map[string]int{"/api/healthz": 200, "/v2/berths": 200})
	example := packtest.Example(t)
	m.Packs = func(string) ([]pack.Pack, error) { return []pack.Pack{example, second}, nil }
	return m, example
}

func TestTheChecksAfterAnApplyAreThoseOfThePacksOfTheWorkItem(t *testing.T) {
	m, example := twoPacks(t)
	for name, tc := range map[string]struct {
		wi   orchestrator.WorkItem
		want string
	}{
		"an upgrade of one pack": {orchestrator.WorkItem{Env: "local", Packs: []string{"harbor"}},
			"harbor"},
		"shared code": {orchestrator.WorkItem{Env: "local"}, "paperboat harbor"},
		"a removal": {orchestrator.WorkItem{Env: "local", Kind: orchestrator.KindPackRemove,
			Packs: []string{"quay"}}, "paperboat harbor"},
	} {
		packs, err := m.verifiedPacks(tc.wi)
		names := []string{}
		for _, p := range packs {
			names = append(names, p.Name)
		}
		if err != nil || strings.Join(names, " ") != tc.want {
			t.Errorf("%s: the checks of %v, %v; want %s", name, names, err, tc.want)
		}
	}
	// The check of one pack names no pack; the check of several names each one.
	one, err := m.Verify(context.Background(), orchestrator.WorkItem{Env: "local",
		Packs: []string{"harbor"}})
	if err != nil || !one.OK || strings.Contains(strings.Join(one.Checks, "\n"), "Harbor:") {
		t.Errorf("the check of one pack: %+v, %v", one, err)
	}
	m.Packs = func(string) ([]pack.Pack, error) {
		return []pack.Pack{packtest.Second(t), example}, nil
	}
	// The layer has no address of the example pack, so its check fails, and the failure
	// names it.
	both, err := m.Verify(context.Background(), orchestrator.WorkItem{Env: "local"})
	if err != nil || both.OK || !strings.HasPrefix(both.Checks[0], "Harbor: ") ||
		!strings.HasPrefix(both.Reason, "Paperboat: the layer 50-app has no output app_url") {
		t.Errorf("the check of two packs: %+v, %v", both, err)
	}
}

func TestEachPackHasItsHealthSamples(t *testing.T) {
	m, example := twoPacks(t)
	m.probeEach(context.Background(), "local")
	second, err := m.History("local", "", "", 10)
	if err != nil || len(second) != 1 || second[0].App != "harbor" || second[0].OK != 8 {
		t.Fatalf("the samples of harbor: %+v, %v", second, err)
	}
	// The example pack is not deployed: it has no address and no sample.
	if first, err := m.ForPack(example).History("local", "", "", 10); err != nil ||
		len(first) != 0 {
		t.Errorf("the samples of a pack that is not deployed: %+v, %v", first, err)
	}
}
