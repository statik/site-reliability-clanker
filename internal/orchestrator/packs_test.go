package orchestrator

import (
	"fmt"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// summary returns the name, the position and the host name of each pack of an environment.
func summary(t *testing.T, o *Orchestrator, env string) string {
	t.Helper()
	installed, err := o.InstalledPacks(env)
	if err != nil {
		t.Fatal(err)
	}
	parts := []string{}
	for _, p := range installed {
		if p.AddedAt == "" {
			t.Errorf("the pack %s has no time of installation", p.Name)
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%t", p.Name, p.Position, p.Hostname))
	}
	return strings.Join(parts, " ")
}

func TestThePacksOfAnEnvironmentKeepTheOrderOfTheirInstallation(t *testing.T) {
	o := &Orchestrator{DB: storetest.Open(t), Clock: fixedClock{}}
	for _, p := range []InstalledPack{
		{Env: "local", Name: "paperboat", Version: "0.1.0", Origin: "built in"},
		{Env: "prod", Name: "coder", Version: "0.1.0", Origin: "built in"},
		{Env: "local", Name: "nginx", Version: "0.1.0", Origin: "built in", Hostname: true},
	} {
		if err := o.AddInstalledPack(p); err != nil {
			t.Fatal(err)
		}
	}
	if got := summary(t, o, "local"); got != "paperboat:1:false nginx:2:true" {
		t.Errorf("the packs of local: %s", got)
	}
	if got := summary(t, o, "prod"); got != "coder:1:false" {
		t.Errorf("the packs of prod: %s", got)
	}
	if err := o.AddInstalledPack(InstalledPack{Env: "local", Name: "nginx"}); err == nil {
		t.Error("a pack is recorded twice in one environment")
	}
	if err := o.RemoveInstalledPack("local", "paperboat"); err != nil {
		t.Fatal(err)
	}
	if err := o.AddInstalledPack(InstalledPack{Env: "local", Name: "keycloak"}); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, o, "local"); got != "nginx:2:true keycloak:3:false" {
		t.Errorf("after a removal and an addition: %s", got)
	}
}

func TestThePlacedPacksHaveTheirManifestsAndRoutes(t *testing.T) {
	example, harbor := packtest.Example(t), packtest.Second(t)
	catalog := map[string]pack.Pack{example.Name: example, harbor.Name: harbor}
	placed, err := Placed([]InstalledPack{{Env: "local", Name: "harbor"},
		{Env: "local", Name: "paperboat", Hostname: true}}, catalog)
	if err != nil || len(placed) != 2 || placed[0].Pack.Name != "harbor" ||
		placed[1].Pack.Title != example.Title || !placed[1].Hostname {
		t.Errorf("Placed = %+v, %v", placed, err)
	}
	_, err = Placed([]InstalledPack{{Env: "local", Name: "quay"}}, catalog)
	if err == nil || !strings.Contains(err.Error(), "the pack quay") ||
		!strings.Contains(err.Error(), "--pack") {
		t.Errorf("a pack that the catalog does not have: %v", err)
	}
}
