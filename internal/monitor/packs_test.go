package monitor

import (
	"context"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store"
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

// A host pack has no route yet, so its URL output is empty. The step install checked it on
// its host, so its version output passes the check of a change of the whole environment;
// without a version output the step did not end, and the check fails.
func TestAHostPackWithoutARouteIsCheckedByItsStepInstall(t *testing.T) {
	m, _ := twoPacks(t)
	harbor, host := packtest.Second(t), packtest.Host(t)
	m.Packs = func(string) ([]pack.Pack, error) { return []pack.Pack{harbor, host}, nil }
	outputs, err := store.LayerOutputs(m.DB, "local", harbor.Layer)
	if err != nil {
		t.Fatal(err)
	}
	for version, ok := range map[string]bool{"4.2.1": true, "": false} {
		outputs[host.URLOutput], outputs[host.VersionVariable] = "", version
		if err := store.SetLayerOutputs(m.DB, "local", harbor.Layer, outputs,
			"2026-11-20T12:00:00Z"); err != nil {
			t.Fatal(err)
		}
		result, err := m.Verify(context.Background(), orchestrator.WorkItem{Env: "local"})
		checks := strings.Join(result.Checks, "\n")
		if err != nil || result.OK != ok {
			t.Errorf("version %q: %+v, %v", version, result, err)
		}
		if ok && !strings.Contains(checks, "Ledger: Ledger has no route yet; the step "+
			"install on its host checked /ping on the loopback address and the version 4.2.1") {
			t.Errorf("the checks of the host pack: %s", checks)
		}
		if !ok && !strings.HasPrefix(result.Reason, "Ledger: the layer 50-app has no output "+
			"ledger_version") {
			t.Errorf("the reason without a version: %q", result.Reason)
		}
	}
}

// A host pack that runs without a licence passes the check, which says that it needs one: a
// finding for a person, not a failure that rolls back or an incident. With a licence on the
// host the check says nothing of it.
func TestAHostPackWithoutALicencePassesAndNeedsOne(t *testing.T) {
	m, _ := twoPacks(t)
	harbor, host := packtest.Second(t), packtest.Host(t)
	m.Packs = func(string) ([]pack.Pack, error) { return []pack.Pack{host}, nil }
	outputs, err := store.LayerOutputs(m.DB, "local", harbor.Layer)
	if err != nil {
		t.Fatal(err)
	}
	outputs[host.URLOutput], outputs[host.VersionVariable] = "", "4.2.1"
	verify := func(applied map[string]any) orchestrator.VerifyResult {
		t.Helper()
		outputs["host_inputs_revision"] = applied
		if err := store.SetLayerOutputs(m.DB, "local", harbor.Layer, outputs,
			"2026-11-20T12:00:00Z"); err != nil {
			t.Fatal(err)
		}
		result, err := m.Verify(context.Background(), orchestrator.WorkItem{Env: "local"})
		if err != nil || !result.OK {
			t.Fatalf("Verify() = %+v, %v", result, err)
		}
		return result
	}
	const needs = "Ledger needs a licence: it runs, and answers 402 until a person gives one"
	if checks := strings.Join(verify(map[string]any{}).Checks, "\n"); !strings.Contains(checks,
		needs) {
		t.Errorf("without a licence: %s", checks)
	}
	// The record of the core of a licence that a person gave (internal/orchestrator).
	if err := store.SetKV(m.DB, "host-inputs/local/ledger",
		`{"revision": 7, "given": ["license-file"]}`); err != nil {
		t.Fatal(err)
	}
	if checks := strings.Join(verify(map[string]any{"ledger": 7}).Checks,
		"\n"); strings.Contains(checks, "needs a licence") {
		t.Errorf("with the licence on the host: %s", checks)
	}
}
