package setup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// interruptedTofu stands in for tofu: it waits until it gets an interrupt, records it and
// ends as tofu does after it saved its state.
const interruptedTofu = `#!/bin/sh
trap 'echo interrupted >>"$MARK"; exit 130' INT
echo started >"$MARK.started"
while :; do sleep 0.05; done
`

func TestAStoppedRunInterruptsOpenTofuOnceAndWaits(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(interruptedTofu), 0o755); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(dir, "mark")
	t.Setenv("MARK", mark)
	home := stackHome{dir: dir}
	if err := os.MkdirAll(home.stack(), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if _, err := os.Stat(mark + ".started"); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	s := homeStack{home: home, session: AWS{Profile: "p", Region: "us-west-2"},
		out: io.Discard, opentofu: tofu.Program{Path: filepath.Join(bin, "tofu")}}
	if err := s.tofu(ctx, nil, "apply"); err == nil {
		t.Fatal("a stopped apply reported success")
	}
	recorded, err := os.ReadFile(mark)
	if err != nil || strings.Count(string(recorded), "interrupted") != 1 {
		t.Errorf("tofu recorded %q, %v; want one interrupt", recorded, err)
	}
}

// recordingTofu stands in for tofu: it writes its path and its plugin cache to $MARK.
const recordingTofu = `#!/bin/sh
echo "$0 cache=$TF_PLUGIN_CACHE_DIR" >"$MARK"
`

func TestTheHomeStackRunsTheChosenOpenTofuWithItsPluginCache(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	program := filepath.Join(bin, "tofu")
	if err := os.WriteFile(program, []byte(recordingTofu), 0o755); err != nil {
		t.Fatal(err)
	}
	mark, cache := filepath.Join(dir, "mark"), filepath.Join(dir, "plugin-cache")
	t.Setenv("MARK", mark)
	t.Setenv("TF_PLUGIN_CACHE_DIR", "/a/cache/of/the/shell")
	home := stackHome{dir: dir}
	if err := os.MkdirAll(home.stack(), 0o755); err != nil {
		t.Fatal(err)
	}
	s := homeStack{home: home, session: AWS{Profile: "p", Region: "us-west-2"},
		out: io.Discard}
	if err := s.tofu(context.Background(), nil, "init"); err == nil ||
		!strings.Contains(err.Error(), "did not choose its OpenTofu") {
		t.Fatalf("a run without a chosen OpenTofu: %v", err)
	}
	s.opentofu = tofu.Program{Path: program, PluginCache: cache}
	if err := s.tofu(context.Background(), nil, "init"); err != nil {
		t.Fatal(err)
	}
	recorded, err := os.ReadFile(mark)
	if want := program + " cache=" + cache + "\n"; err != nil || string(recorded) != want {
		t.Errorf("tofu recorded %q, %v; want %q", recorded, err, want)
	}
}
