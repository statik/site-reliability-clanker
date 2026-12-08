package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/monitor"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

func TestCatchUpNarrativeAgreesWithEachCount(t *testing.T) {
	cases := []struct {
		name    string
		counts  map[string]int
		waiting int
		want    string
	}{
		{"nothing happened", map[string]int{}, 0,
			"Since 2026-11-20: 0 changes applied, 0 failed, 0 rolled back, 0 incidents. " +
				"0 decisions wait for an approver."},
		{"one of each", map[string]int{"applied": 1, "failed": 1, "rolled_back": 1,
			"incidents": 1}, 1,
			"Since 2026-11-20: 1 change applied, 1 failed, 1 rolled back, 1 incident. " +
				"1 decision waits for an approver."},
		{"many of each", map[string]int{"applied": 3, "failed": 2, "rolled_back": 4,
			"incidents": 5}, 2,
			"Since 2026-11-20: 3 changes applied, 2 failed, 4 rolled back, 5 incidents. " +
				"2 decisions wait for an approver."},
	}
	for _, c := range cases {
		if got := catchUpNarrative("2026-11-20", c.counts, c.waiting); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// topologyServer is a server with three work items and the outputs of three layers of local.
func topologyServer(t *testing.T) *Server {
	t.Helper()
	db := storetest.Open(t)
	app := packtest.Second(t)
	orch := &orchestrator.Orchestrator{DB: db, App: app, Clock: fixedClock{virtualNow},
		Audit: audit.New(db, fixedClock{virtualNow}),
		Envs: map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: "local"},
			"prod": {Name: "prod", Cloud: "aws"}}}
	for _, n := range []orchestrator.NewWorkItem{
		{Title: "drift", Kind: "drift", Env: "local", Layers: []string{"30-data"}},
		{Title: "change", Kind: "change", Env: "local", Layers: []string{"20-cluster"}},
		{Title: "other env", Kind: "drift", Env: "prod", Layers: []string{"10-network"}},
	} {
		n.Actor = "test"
		if _, err := orch.Create(n); err != nil {
			t.Fatal(err)
		}
	}
	for layer, outputs := range map[string]map[string]any{
		"10-network": {"vpc_id": "net-1"}, "20-cluster": {"cluster_name": "c1"},
		"30-data": {"backup_bucket": "b1"}} {
		if err := store.SetLayerOutputs(db, "local", layer, outputs, "2026-11-20"); err != nil {
			t.Fatal(err)
		}
	}
	clock, err := sim.NewClock(db)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{App: app, Orch: orch, Clock: clock,
		Monitor: monitor.New(db, fixedClock{virtualNow})}
}

func TestTheTopologyAnswerShowsTheBadgesAndTheEdgesOfOneEnvironment(t *testing.T) {
	server := topologyServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/topology?env=local", nil)
	got, err := server.getTopology(request)
	if err != nil {
		t.Fatal(err)
	}
	answer, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("the answer is %T, not a map", got)
	}
	delete(answer, "snapshot_ts")
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != wantTopology {
		t.Errorf("the topology answer changed:\n got %s\nwant %s", body, wantTopology)
	}
}

// wantTopology is the answer of the topology view for the work items and the outputs of
// the test above, without the time of the snapshot.
const wantTopology = `{"as_of":"","edges":[{"from":"postgres","to":"backups"},{"from":"cluster",` +
	`"to":"network"},{"from":"nodes","to":"cluster"},{"from":"nodes",` +
	`"to":"registry"}],"env":"local","health":null,"layers":["00-bootstrap",` +
	`"10-network","20-cluster","30-data","40-platform","50-app"],` +
	`"nodes":[{"id":"network","layer":"10-network","kind":"network",` +
	`"label":"Network","detail":"","version":"","status":"ok","badges":[]},` +
	`{"id":"registry","layer":"10-network","kind":"registry",` +
	`"label":"Image registry","detail":"","version":"","status":"ok","badges":[]},` +
	`{"id":"cluster","layer":"20-cluster","kind":"cluster",` +
	`"label":"Kubernetes cluster","detail":"c1","version":"","status":"ok",` +
	`"badges":["pending change"]},{"id":"nodes","layer":"20-cluster","kind":"nodes",` +
	`"label":"Node pool","detail":"node image","version":"","status":"ok",` +
	`"badges":["pending change"]},{"id":"postgres","layer":"30-data",` +
	`"kind":"database","label":"Postgres","detail":"","version":"","status":"ok",` +
	`"badges":["drift"]},{"id":"sharedfs","layer":"30-data","kind":"filesystem",` +
	`"label":"Shared file system","detail":"","version":"","status":"ok",` +
	`"badges":["drift"]},{"id":"backups","layer":"30-data","kind":"bucket",` +
	`"label":"Backups","detail":"b1","version":"","status":"ok","badges":["drift"]}],` +
	`"snapshot_reason":"live"}`
