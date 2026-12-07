package main

import (
	"reflect"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// firstRunOn returns the components of a control plane of one environment on cloud, on an
// empty database.
func firstRunOn(t *testing.T, cloud string) *components {
	t.Helper()
	db := storetest.Open(t)
	clock, err := sim.NewClock(db)
	if err != nil {
		t.Fatal(err)
	}
	return &components{db: db, clock: clock, orch: &orchestrator.Orchestrator{DB: db,
		Audit: audit.New(db, clock), Clock: clock,
		Envs: map[string]orchestrator.EnvConfig{"prod": {Name: "prod", Cloud: cloud}}}}
}

// On its first start the control plane proposes the blank-slate deployment, except on Google
// Cloud, where only the changes that people push run plans until slice 8 (#388).
func TestTheFirstStartProposesTheBlankSlateDeploymentExceptOnGoogleCloud(t *testing.T) {
	cases := map[string][]string{"aws": orchestrator.Layers[1:],
		"local": orchestrator.Layers, "gcp": nil}
	for cloud, want := range cases {
		c := firstRunOn(t, cloud)
		wi, proposed, err := proposeFirstDeployment(c, options{env: "prod", cloud: cloud})
		if err != nil {
			t.Fatalf("%s: %v", cloud, err)
		}
		items, err := c.orch.List()
		if err != nil {
			t.Fatal(err)
		}
		if want == nil {
			if proposed || len(items) != 0 {
				t.Errorf("%s: proposed %v, work items %+v; want none", cloud, proposed, items)
			}
			continue
		}
		if !proposed || len(items) != 1 || wi.Kind != orchestrator.KindBlankSlate ||
			!reflect.DeepEqual(wi.Layers, want) {
			t.Errorf("%s: proposed %v %+v, %d work items; want the blank slate of %v", cloud,
				proposed, wi, len(items), want)
		}
	}
}
