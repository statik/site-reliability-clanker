package api

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/monitor"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// withPacks returns the handler of a server whose environment local has the example pack,
// and whose catalog has the packs of this repository. The layer of the platform of local has
// no domain for host names.
func withPacks(t *testing.T) (http.Handler, *orchestrator.Orchestrator) {
	t.Helper()
	_, orch := withRunbooks(t, nil)
	orch.Envs = map[string]orchestrator.EnvConfig{"local": {Name: "local", Cloud: "local"}}
	orch.Catalog = map[string]orchestrator.CatalogPack{}
	packs, problems := pack.Catalog(os.DirFS(packtest.Root(t)))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	for _, p := range packs {
		orch.Catalog[p.Name] = orchestrator.CatalogPack{Pack: p, Origin: "built in"}
	}
	if err := orch.AddInstalledPack(orchestrator.InstalledPack{Env: "local",
		Name: "paperboat"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(orch.DB, "local", pack.TargetsLayer,
		map[string]any{"app_domain": ""}, "then"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(orch.DB, "local", orchestrator.AppLayer,
		map[string]any{"app_url": "http://localhost:8088", "paperboat_version": "1.1.0"},
		"then"); err != nil {
		t.Fatal(err)
	}
	server := &Server{Forge: orch.Forge, Orch: orch, Audit: orch.Audit}
	t.Cleanup(server.WaitForBackground)
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return handler, orch
}

func TestTheCatalogSaysWhatEachPackNeedsAndWhyItCannotBeAdded(t *testing.T) {
	handler, _ := withPacks(t)
	answer := send(handler, http.MethodGet, "/api/v1/packs?env=local", "dave", "")
	var body struct {
		Packs []catalogEntry `json:"packs"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&body); err != nil || answer.Code != 200 {
		t.Fatalf("answer %d, %v", answer.Code, err)
	}
	found := map[string]catalogEntry{}
	for _, entry := range body.Packs {
		found[entry.Name] = entry
	}
	coder, connect, paperboat := found["coder"], found["connect"], found["paperboat"]
	if !paperboat.Installed || paperboat.Blocked != "" ||
		!strings.Contains(strings.Join(paperboat.Needs, "; "), "the address of the gateway") {
		t.Errorf("the installed pack: %+v", paperboat)
	}
	if coder.Installed || !strings.Contains(coder.Blocked, "no domain for the host names") ||
		!strings.Contains(strings.Join(coder.Needs, "; "), "coder-workloads") {
		t.Errorf("a pack on a target with no domain: %+v", coder)
	}
	if !slices.Contains(coder.Needs, "1 generated secret") {
		t.Errorf("the count of the generated secrets: %v", coder.Needs)
	}
	if !strings.Contains(strings.Join(connect.Needs, "; "), "a value that a person gives: "+
		"Licence key (the setting CLANKER_PACK_CONNECT_LICENSE_KEY) or Licence file") {
		t.Errorf("the needs of a pack with a licence: %v", connect.Needs)
	}
}

func TestTheInstalledPacksHaveTheirAddressAndRelease(t *testing.T) {
	handler, _ := withPacks(t)
	answer := send(handler, http.MethodGet, "/api/v1/environments/local/packs", "dave", "")
	var packs []installedEntry
	if err := json.NewDecoder(answer.Body).Decode(&packs); err != nil || answer.Code != 200 {
		t.Fatalf("answer %d, %v", answer.Code, err)
	}
	if len(packs) != 1 || packs[0].Title != "Paperboat" ||
		packs[0].URL != "http://localhost:8088" || packs[0].Release != "1.1.0" ||
		packs[0].RoutesByHost {
		t.Errorf("the installed packs: %+v", packs)
	}
	if answer := send(handler, http.MethodGet, "/api/v1/environments/prod/packs", "dave",
		""); answer.Code != http.StatusNotFound {
		t.Errorf("an environment that does not exist: %d", answer.Code)
	}
}

func TestOnlyAnApproverOrAnAdminAddsOrRemovesAPack(t *testing.T) {
	handler, _ := withPacks(t)
	const packsPath = "/api/v1/environments/local/packs"
	for name, request := range map[string]struct{ method, path, user, body string }{
		"a viewer adds":    {http.MethodPost, packsPath, "dave", `{"name":"nginx"}`},
		"a viewer removes": {http.MethodDelete, packsPath + "/paperboat", "dave", ""},
	} {
		if answer := send(handler, request.method, request.path, request.user,
			request.body); answer.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, answer.Code, answer.Body)
		}
	}
	add := send(handler, http.MethodPost, "/api/v1/environments/local/packs", "alice",
		`{"name":"nginx"}`)
	if add.Code != http.StatusBadRequest || !strings.Contains(add.Body.String(), "no domain") {
		t.Errorf("an addition with no domain: %d %s", add.Code, add.Body)
	}
	last := send(handler, http.MethodDelete, "/api/v1/environments/local/packs/paperboat",
		"alice", "")
	if last.Code != http.StatusBadRequest || !strings.Contains(last.Body.String(), "last pack") {
		t.Errorf("the removal of the last pack: %d %s", last.Code, last.Body)
	}
}

// The posture has a column for each pack of an environment, and the overview has each pack
// with its version. The latest release of a pack comes from its own releases repository.
func TestThePostureAndTheOverviewHaveEachPack(t *testing.T) {
	_, orch := withPacks(t)
	if err := orch.AddInstalledPack(orchestrator.InstalledPack{Env: "local",
		Name: "nginx", Hostname: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(orch.DB, "local", orchestrator.AppLayer,
		map[string]any{"app_url": "http://localhost:8088", "paperboat_version": "1.1.0",
			"nginx_url": "http://nginx.example.test", "nginx_version": "1.30.5"},
		"then"); err != nil {
		t.Fatal(err)
	}
	if err := orch.Forge.Seed("nginx", map[string]fs.FS{"releases": fstest.MapFS{
		"1.30.5.md": {Data: []byte("# 1.30.5\n")}, "1.30.6.md": {Data: []byte("# 1.30.6\n")}}},
		"Releases"); err != nil {
		t.Fatal(err)
	}
	clock, err := sim.NewClock(orch.DB)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{Forge: orch.Forge, Orch: orch, Audit: orch.Audit, Clock: clock,
		Monitor: monitor.New(orch.DB, clock), Detector: &detect.Detector{DB: orch.DB}}

	answer, err := server.getPosture(httptest.NewRequest(http.MethodGet, "/api/v1/posture", nil))
	if err != nil {
		t.Fatal(err)
	}
	posture, _ := answer.(map[string]any)
	components, _ := posture["components"].([]string)
	labels, _ := posture["labels"].(map[string]string)
	if !slices.Contains(components, "paperboat") || !slices.Contains(components, "nginx") ||
		labels["nginx"] != "Nginx" {
		t.Fatalf("components %v, labels %v", components, labels)
	}
	rows, _ := posture["rows"].([]map[string]any)
	cells, _ := rows[0]["cells"].(map[string]any)
	nginx, _ := cells["nginx"].(map[string]any)
	paperboat, _ := cells["paperboat"].(map[string]any)
	if nginx["current"] != "1.30.5" || nginx["latest"] != "1.30.6" || nginx["status"] != "behind" {
		t.Errorf("the cell of nginx: %v", nginx)
	}
	if paperboat["current"] != "1.1.0" || paperboat["status"] != "current" {
		t.Errorf("the cell of paperboat: %v", paperboat)
	}

	summary, err := server.environmentSummary("local", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	found, _ := summary["versions"].(map[string]string)
	packs, _ := summary["packs"].([]installedEntry)
	if found["nginx"] != "1.30.5" || found["paperboat"] != "1.1.0" || len(packs) != 2 ||
		packs[1].Title != "Nginx" || packs[1].URL != "http://nginx.example.test" {
		t.Errorf("versions %v, packs %+v", found, packs)
	}
}
