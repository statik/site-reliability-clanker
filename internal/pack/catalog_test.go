package pack_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
)

func TestTheCatalogHasEachPackBelowTheRoots(t *testing.T) {
	packs, problems := pack.Catalog(os.DirFS(packtest.Root(t)))
	if len(problems) > 0 {
		t.Fatalf("the packs of the repository do not load: %v", problems)
	}
	names := []string{}
	for _, p := range packs {
		names = append(names, p.Name)
	}
	want := []string{"paperboat", "coder", "connect", "connect-vm", "jupyterhub", "keycloak",
		"nginx"}
	if !slices.Equal(names, want) {
		t.Errorf("the catalog has %v, want %v", names, want)
	}
}

func TestAPackThatDoesNotLoadIsNotInTheCatalog(t *testing.T) {
	source := fstest.MapFS{
		"packs/broken/pack.json": {Data: []byte(`{"schema": 2, "name": "Broken"}`)},
		"packs/notes/README.md":  {Data: []byte("not a pack\n")},
	}
	packs, problems := pack.Catalog(source)
	if len(packs) != 0 || len(problems) != 1 ||
		!strings.Contains(problems[0].Error(), "packs/broken/pack.json") {
		t.Errorf("packs %v, problems %v", packs, problems)
	}
	if packs, problems := pack.Catalog(fstest.MapFS{}); len(packs) != 0 || len(problems) != 0 {
		t.Errorf("source files with no root: %v, %v", packs, problems)
	}
}

func TestAPackFitsWhenItSharesNoNameWithTheInstalledPacks(t *testing.T) {
	example, harbor := packtest.Example(t), packtest.Second(t)
	if err := pack.Fits([]pack.Pack{example}, harbor); err != nil {
		t.Errorf("two packs with other names: %v", err)
	}
	if err := pack.Fits(nil, example); err != nil {
		t.Errorf("the first pack: %v", err)
	}
	for name, tc := range map[string]struct {
		change func(*pack.Pack)
		want   string
	}{
		"the same name": {func(p *pack.Pack) { p.Name = "paperboat" }, "namespace paperboat"},
		"its workloads": {func(p *pack.Pack) { p.Name = "harbor-workloads" },
			"namespace harbor-workloads"},
		"a version": {func(p *pack.Pack) { p.VersionVariable = "paperboat_version" },
			"variable paperboat_version"},
		"a setting": {func(p *pack.Pack) { p.Deploy.Settings[0].Variable = "api_replicas" },
			"variable api_replicas"},
		"the URL output": {func(p *pack.Pack) { p.URLOutput = "app_url" }, "output app_url"},
		"the release notes": {func(p *pack.Pack) { p.Releases.Repository = "paperboat" },
			"releases repository paperboat"},
	} {
		candidate, installed := packtest.Second(t), []pack.Pack{example, packtest.Second(t)}
		candidate.Deploy.Settings = slices.Clone(candidate.Deploy.Settings)
		tc.change(&candidate)
		if name != "its workloads" {
			installed = installed[:1]
		}
		err := pack.Fits(installed, candidate)
		if !errors.Is(err, pack.ErrDoesNotFit) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v; want an error with %q", name, err, tc.want)
		}
	}
}
