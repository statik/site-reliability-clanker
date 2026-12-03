package detect

import (
	"context"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// licenceDetector has the host pack ledger installed on local by WI-0001, applied without
// a licence, and the example pack.
func licenceDetector(t *testing.T) (*Detector, chan Finding) {
	t.Helper()
	db := storetest.Open(t)
	clock := fixedClock{time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	orch := &orchestrator.Orchestrator{DB: db}
	host, example := packtest.Host(t), packtest.Example(t)
	for _, name := range []string{example.Name, host.Name} {
		if err := orch.AddInstalledPack(orchestrator.InstalledPack{Env: "local", Name: name,
			WorkItem: "WI-0001", AddedAt: "2026-12-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetLayerOutputs(db, "local", host.Layer, map[string]any{
		host.VersionVariable: "4.2.1", "host_inputs_revision": map[string]any{}},
		store.FormatTime(clock.Now())); err != nil {
		t.Fatal(err)
	}
	raised := make(chan Finding, 4)
	return &Detector{DB: db, Audit: audit.New(db, clock), Orch: orch, Clock: clock,
		App:       example,
		Packs:     func(string) ([]pack.Pack, error) { return []pack.Pack{example, host}, nil },
		OnFinding: func(_ context.Context, found Finding) { raised <- found }}, raised
}

// A host pack that runs without a licence gets one finding for a person: no finding for
// the agent, no incident. A second check opens no second finding.
func TestAHostPackWithoutALicenceIsAFindingForAPerson(t *testing.T) {
	d, raised := licenceDetector(t)
	for range 2 {
		if err := d.CheckLicences(context.Background(), "local"); err != nil {
			t.Fatal(err)
		}
	}
	findings, err := d.Findings()
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || findings[0].Key != "licence:local:ledger:WI-0001" ||
		findings[0].Detail["kind"] != LicenceKind || findings[0].State != "open" ||
		findings[0].Title != "Ledger in local needs a licence: it runs, and answers 402 "+
			"until a person gives one" {
		t.Errorf("findings = %+v", findings)
	}
	if len(raised) != 0 {
		t.Errorf("the agent got the finding: %+v", <-raised)
	}
}

// A licence that a person gave is followed by its work item, not by a finding.
func TestAGivenLicenceOpensNoFinding(t *testing.T) {
	d, _ := licenceDetector(t)
	// The record of the core of a licence that a person gave (internal/orchestrator).
	if err := store.SetKV(d.DB, "host-inputs/local/ledger",
		`{"revision": 7, "given": ["license-key"]}`); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckLicences(context.Background(), "local"); err != nil {
		t.Fatal(err)
	}
	if findings, err := d.Findings(); err != nil || len(findings) != 0 {
		t.Errorf("findings = %+v, %v", findings, err)
	}
}
