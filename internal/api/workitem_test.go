package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/layerpreview"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// withPlatform returns the handler of a demo server whose forge has the runbooks and the
// platform of this repository, with the local environment, and its orchestrator.
func withPlatform(t *testing.T) (http.Handler, *orchestrator.Orchestrator) {
	t.Helper()
	db := storetest.Open(t)
	f := forge.New(db)
	if err := f.Seed(orchestrator.RunbooksRepo, packtest.Runbooks(t), "Seed runbooks"); err != nil {
		t.Fatal(err)
	}
	if err := f.Seed(orchestrator.PlatformRepo,
		map[string]fs.FS{"platform": os.DirFS("../../platform")}, "Seed platform"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('carol', 'Carol Reyes', 'admin', 'carol@example.com')`); err != nil {
		t.Fatal(err)
	}
	clock := fixedClock{runbooksNow}
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := broker.New(db, clock, key, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	log := audit.New(db, clock)
	orch := &orchestrator.Orchestrator{DB: db, Audit: log, Forge: f, Broker: b, Clock: clock,
		App:  packtest.Example(t),
		Envs: map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: "local"}}}
	server := &Server{Forge: f, Orch: orch, Audit: log, Broker: b}
	t.Cleanup(server.WaitForBackground)
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return handler, orch
}

// planDeferred plans a new work item of the local environment whose layers are all
// planned at apply time, and returns its identifier.
func planDeferred(t *testing.T, orch *orchestrator.Orchestrator, layers []string) string {
	t.Helper()
	wi, err := orch.Create(orchestrator.NewWorkItem{Title: "Deploy local",
		Kind: orchestrator.KindBlankSlate, Env: "local", Layers: layers, Trigger: "test",
		Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	wi, err = orch.PlanWorkItem(context.Background(), wi.ID)
	if err != nil || wi.State != orchestrator.StateAwaitingApproval {
		t.Fatalf("state %s, %v; want %s", wi.State, err, orchestrator.StateAwaitingApproval)
	}
	return wi.ID
}

func TestTheWorkItemPageHasThePreviewOfALayerPlannedAtApplyTime(t *testing.T) {
	handler, orch := withPlatform(t)
	answer := ask(handler, "GET", "/api/v1/work-items/"+planDeferred(t, orch,
		[]string{"20-cluster"}))
	var detail struct {
		Deferred []string               `json:"deferred_layers"`
		Previews []layerpreview.Preview `json:"layer_previews"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &detail); err != nil {
		t.Fatalf("status %d, %v: %s", answer.Code, err, answer.Body)
	}
	if len(detail.Deferred) != 1 || len(detail.Previews) != 1 {
		t.Fatalf("deferred %v and previews %+v, want one of 20-cluster", detail.Deferred,
			detail.Previews)
	}
	preview := detail.Previews[0]
	if preview.Layer != "20-cluster" || preview.Error != "" {
		t.Errorf("preview = %+v, want the one of the local 20-cluster", preview)
	}
	addresses := []string{}
	for _, resource := range preview.Resources {
		addresses = append(addresses, resource.Address)
	}
	if !slices.Contains(addresses, "kind_cluster.this") {
		t.Errorf("resources %v, want kind_cluster.this", addresses)
	}
}

func TestAPreviewOfALayerThatHasAPlanNowIsLeftOut(t *testing.T) {
	previews := []layerpreview.Preview{{Layer: "20-cluster"}, {Layer: "30-data"}}
	got := deferredPreviews(previews, []string{"30-data"})
	if len(got) != 1 || got[0].Layer != "30-data" {
		t.Errorf("previews = %+v, want the one of 30-data", got)
	}
	if got := deferredPreviews(previews, []string{}); got == nil || len(got) != 0 {
		t.Errorf("previews = %#v, want an empty list", got)
	}
}
