package detect

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// Each pack of an environment has its release check, and its findings name the pack.
func TestTheReleaseCheckRunsForEachPack(t *testing.T) {
	db := storetest.Open(t)
	second, example := packtest.Second(t), packtest.Example(t)
	clock := fixedClock{time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)}
	f := forge.New(db)
	if err := f.Seed(second.Releases.Repository, notesOf(t, second), "Releases"); err != nil {
		t.Fatal(err)
	}
	notes := fstest.MapFS{"1.0.0.md": {Data: []byte("# 1.0.0\n")},
		"1.1.0.md": {Data: []byte("# 1.1.0\n")}}
	if err := f.Seed(example.Releases.Repository, map[string]fs.FS{
		example.Releases.Directory: notes}, "Releases"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLayerOutputs(db, "local", second.Layer, map[string]any{
		second.VersionVariable: "3.4.0", example.VersionVariable: "1.0.0"},
		store.FormatTime(clock.Now())); err != nil {
		t.Fatal(err)
	}
	d := &Detector{DB: db, Audit: audit.New(db, clock), Forge: f, Clock: clock, App: example,
		Packs:     func(string) ([]pack.Pack, error) { return []pack.Pack{example, second}, nil },
		OnFinding: func(context.Context, Finding) {}}
	if err := d.CheckReleases(context.Background(), "local"); err != nil {
		t.Fatal(err)
	}
	findings, err := d.Findings()
	if err != nil || len(findings) != 2 {
		t.Fatalf("%d findings, %v", len(findings), err)
	}
	keys := map[string]any{}
	for _, found := range findings {
		keys[found.Key] = found.Detail["pack"]
	}
	if keys["release:local:paperboat:1.1.0"] != "paperboat" ||
		keys["release:local:harbor:3.5.0"] != "harbor" {
		t.Errorf("the findings are %v", keys)
	}
}
