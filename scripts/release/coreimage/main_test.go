package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// fakeOps is a stand-in for ops: `ops build` records its arguments, its OPS_HOME and its
// configuration, and writes a small disk image where ops writes one, unless it is told to
// fail quietly, as ops 0.1.47 can.
const fakeOps = `#!/bin/sh
set -eu
printf '%s\n' "$*" >"$OPS_HOME/args"
printf '%s\n' "$OPS_HOME" >"$OPS_HOME/home"
config=""
previous=""
for option in "$@"; do
  if [ "$previous" = -c ]; then config="$option"; fi
  previous="$option"
done
cp "$config" "$OPS_HOME/config"
if [ -n "${FAKE_OPS_QUIET_FAILURE:-}" ]; then
  echo "an error that ops prints and then ends with 0"
  exit 0
fi
mkdir -p "$OPS_HOME/.ops/images"
head -c 3000000 /dev/zero >"$OPS_HOME/.ops/images/clanker-core"
printf 'nanos disk' | dd of="$OPS_HOME/.ops/images/clanker-core" conv=notrunc 2>/dev/null
`

// arm64Binary writes the header of a 64-bit ELF program for arm64.
func arm64Binary(t *testing.T, dir string) string {
	t.Helper()
	header := make([]byte, 64)
	copy(header, "\x7fELF\x02\x01\x01")
	header[16], header[18], header[20] = 2, 0xb7, 1
	header[52], header[54], header[56], header[58] = 64, 56, 0, 64
	path := filepath.Join(dir, release.CoreAsset)
	if err := os.WriteFile(path, header, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type stage struct {
	dir, ops, work, binary, out, info string
}

func newStage(t *testing.T) stage {
	t.Helper()
	dir := t.TempDir()
	s := stage{dir: dir, ops: filepath.Join(dir, "ops"), work: filepath.Join(dir, "work"),
		binary: arm64Binary(t, dir), out: filepath.Join(dir, release.CoreImageAsset),
		info: filepath.Join(dir, "core-image.json")}
	if err := os.WriteFile(s.ops, []byte(fakeOps), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s stage) run() error {
	return run(context.Background(), []string{"-ops", s.ops, "-work", s.work, "-binary",
		s.binary, "-out", s.out, "-info", s.info})
}

func (s stage) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestTheDiskImageOfAReleaseIsBuiltWithOpsAndCompressed(t *testing.T) {
	s := newStage(t)
	if err := s.run(); err != nil {
		t.Fatal(err)
	}
	wantArgs := "build " + s.binary + " -c " + filepath.Join(s.work, "core.ops.json") +
		" -i clanker-core --arch arm64 --nanos-version " + release.Nanos + "\n"
	if args := s.read(t, filepath.Join(s.work, "args")); args != wantArgs {
		t.Errorf("ops got %q, want %q", args, wantArgs)
	}
	if home := strings.TrimSpace(s.read(t, filepath.Join(s.work, "home"))); home != s.work {
		t.Errorf("OPS_HOME = %q, want the directory of the build", home)
	}
	config := s.read(t, filepath.Join(s.work, "config"))
	for _, want := range []string{`"--instance-settings"`, `"169.254.169.253"`, `"Uefi": true`} {
		if !strings.Contains(config, want) {
			t.Errorf("the configuration of ops lacks %s:\n%s", want, config)
		}
	}
	asset := s.read(t, s.out)
	var info release.CoreImage
	if err := json.Unmarshal([]byte(s.read(t, s.info)), &info); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(asset))
	want := release.CoreImage{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(asset)),
		DiskSize: 3000000, Nanos: release.Nanos}
	if info != want {
		t.Errorf("info = %+v, want %+v", info, want)
	}
	disk, err := gzip.NewReader(strings.NewReader(asset))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(disk)
	image := s.read(t, filepath.Join(s.work, ".ops", "images", "clanker-core"))
	if err != nil || !bytes.Equal(raw, []byte(image)) {
		t.Errorf("the asset does not hold the image of ops: %v", err)
	}
	if _, err := os.Stat(s.out + ".part"); !os.IsNotExist(err) {
		t.Errorf("the partial file stays: %v", err)
	}
}

func TestTheBuildFailsWhenOpsLeavesNoImage(t *testing.T) {
	s := newStage(t)
	if err := s.run(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_OPS_QUIET_FAILURE", "1")
	err := s.run()
	if err == nil || !strings.Contains(err.Error(), "ops ended without the disk image") {
		t.Fatalf("error = %v, want a refusal of the image of the earlier build", err)
	}
}

func TestTheBuildRefusesABinaryForAnotherArchitecture(t *testing.T) {
	s := newStage(t)
	if err := os.WriteFile(s.binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := s.run()
	if err == nil || !strings.Contains(err.Error(), "dist/clanker-linux-arm64") {
		t.Fatalf("error = %v, want a refusal of the binary", err)
	}
	if _, err := os.Stat(filepath.Join(s.work, "args")); !os.IsNotExist(err) {
		t.Error("ops ran")
	}
}

func TestTheBuildNeedsEveryPath(t *testing.T) {
	err := run(context.Background(), []string{"-work", "w", "-binary", "b", "-out", "o"})
	if err == nil || !strings.Contains(err.Error(), "-info FILE") {
		t.Fatalf("error = %v", err)
	}
}
