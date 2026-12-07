package detect

import (
	"context"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// On Google Cloud only the changes that people push run plans until slice 8 (#388): the
// nightly drift check plans nothing there, even with applied layers. On AWS it goes on to
// the layers.
func TestTheNightlyDriftCheckPlansNothingOnGoogleCloud(t *testing.T) {
	db := storetest.Open(t)
	envs := map[string]orchestrator.EnvConfig{
		"gcp-dev":     {Name: "gcp-dev", Cloud: "gcp"},
		"aws-sandbox": {Name: "aws-sandbox", Cloud: "aws"}}
	if err := store.SetLayerOutputs(db, "gcp-dev", "30-data", map[string]any{"up": true},
		"then"); err != nil {
		t.Fatal(err)
	}
	d := &Detector{DB: db, Orch: &orchestrator.Orchestrator{DB: db, Envs: envs}}
	_, err := d.CheckDrift(context.Background(), "gcp-dev")
	if err == nil || !strings.Contains(err.Error(), "only the changes that people push run "+
		"plans on gcp") {
		t.Errorf("gcp: error %v, want the reason", err)
	}
	_, err = d.CheckDrift(context.Background(), "aws-sandbox")
	if err == nil || !strings.Contains(err.Error(), "no layer is applied") {
		t.Errorf("aws: error %v, want the check of the applied layers", err)
	}
	var items int
	if err := db.QueryRow(`SELECT count(*) FROM work_items`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if items != 0 {
		t.Errorf("%d work items, want none", items)
	}
}
