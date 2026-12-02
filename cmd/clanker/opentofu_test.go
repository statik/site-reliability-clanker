package main

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// TestEveryCommandOfAReleaseBuildRunsThePinnedOpenTofu checks that the choice comes from the
// manifest that the binary carries, not from the options: uninstall reads no manifest.
func TestEveryCommandOfAReleaseBuildRunsThePinnedOpenTofu(t *testing.T) {
	saved := releaseBuild
	t.Cleanup(func() { releaseBuild = saved })
	for _, isRelease := range []bool{true, false} {
		releaseBuild = func() bool { return isRelease }
		data := t.TempDir()
		o, err := parse("uninstall", []string{"--data", data, "--source", "../.."})
		if err != nil {
			t.Fatal(err)
		}
		if o.release != nil {
			t.Fatalf("uninstall read the manifest %+v", o.release)
		}
		finder := installer(o).Tofu
		if finder.Release != isRelease || finder.DataDir != data {
			t.Errorf("release build %v: the installer chooses OpenTofu with %+v", isRelease,
				finder)
		}
	}
}

func TestTheLayersRunTheOpenTofuThatTheInstallerChose(t *testing.T) {
	chosen := tofu.Program{Path: filepath.Join(t.TempDir(), "tofu"),
		PluginCache: filepath.Join(t.TempDir(), "plugin-cache")}
	o := options{dataDir: t.TempDir(), tofu: chosen}
	r, err := jobRunner(context.Background(), o, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if r.Tofu != chosen.Path || r.PluginCache != chosen.PluginCache {
		t.Errorf("the runner runs %q with the cache %q, want %+v", r.Tofu, r.PluginCache,
			chosen)
	}
}
