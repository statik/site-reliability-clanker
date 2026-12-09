package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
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
image=""
previous=""
for option in "$@"; do
  if [ "$previous" = -i ]; then image="$OPS_HOME/.ops/images/$option"; fi
  previous="$option"
done
mkdir -p "$OPS_HOME/.ops/images"
head -c 3000000 /dev/zero >"$image"
printf 'nanos disk' | dd of="$image" conv=notrunc 2>/dev/null
printf 'last partition' | dd of="$image" bs=1 seek=2999986 conv=notrunc 2>/dev/null
`

// arm64Binary writes the header of a 64-bit ELF program for arm64.
func arm64Binary(t *testing.T, dir string) string {
	t.Helper()
	return writeBinary(t, dir, 0xb7)
}

// writeBinary writes the header of a 64-bit ELF program for the machine with the code
// machine: 0xb7 is arm64 and 0x3e is x86-64.
func writeBinary(t *testing.T, dir string, machine byte) string {
	t.Helper()
	header := make([]byte, 64)
	copy(header, "\x7fELF\x02\x01\x01")
	header[16], header[18], header[20] = 2, machine, 1
	header[52], header[54], header[56], header[58] = 64, 56, 0, 64
	path := filepath.Join(dir, release.CoreAsset)
	if err := os.WriteFile(path, header, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type stage struct {
	cloud, dir, ops, work, binary, out, info string
}

func newStage(t *testing.T, cloud string) stage {
	t.Helper()
	dir := t.TempDir()
	asset := release.CoreImageAsset
	if cloud == "gcp" {
		asset = release.CoreImageGCPAsset
	}
	s := stage{cloud: cloud, dir: dir, ops: filepath.Join(dir, "ops"),
		work: filepath.Join(dir, "work"), binary: arm64Binary(t, dir),
		out: filepath.Join(dir, asset), info: filepath.Join(dir, "core-image.json")}
	if err := os.WriteFile(s.ops, []byte(fakeOps), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s stage) run() error {
	return run(context.Background(), []string{"-cloud", s.cloud, "-ops", s.ops, "-work",
		s.work, "-binary", s.binary, "-out", s.out, "-info", s.info})
}

// checkInfo checks that the JSON file of the build describes the asset.
func (s stage) checkInfo(t *testing.T, diskSize int64) {
	t.Helper()
	asset := s.read(t, s.out)
	var info release.CoreImage
	if err := json.Unmarshal([]byte(s.read(t, s.info)), &info); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(asset))
	want := release.CoreImage{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(asset)),
		DiskSize: diskSize, Nanos: release.Nanos}
	if info != want {
		t.Errorf("info = %+v, want %+v", info, want)
	}
	if _, err := os.Stat(s.out + ".part"); !os.IsNotExist(err) {
		t.Errorf("the partial file stays: %v", err)
	}
}

func (s stage) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// checkConfig checks the configuration of ops of the build: it has each of want and none of
// refused.
func (s stage) checkConfig(t *testing.T, want, refused []string) {
	t.Helper()
	config := s.read(t, filepath.Join(s.work, "config"))
	for _, text := range want {
		if !strings.Contains(config, text) {
			t.Errorf("the configuration of ops lacks %s:\n%s", text, config)
		}
	}
	for _, text := range refused {
		if strings.Contains(config, text) {
			t.Errorf("the configuration of ops has %s:\n%s", text, config)
		}
	}
}

func TestTheDiskImageOfAReleaseIsBuiltWithOpsAndCompressed(t *testing.T) {
	s := newStage(t, "aws")
	if err := s.run(); err != nil {
		t.Fatal(err)
	}
	wantArgs := "build " + s.binary + " -c " + filepath.Join(s.work, "core-aws.ops.json") +
		" -i clanker-core-aws --arch arm64 --nanos-version " + release.Nanos + "\n"
	if args := s.read(t, filepath.Join(s.work, "args")); args != wantArgs {
		t.Errorf("ops got %q, want %q", args, wantArgs)
	}
	if home := strings.TrimSpace(s.read(t, filepath.Join(s.work, "home"))); home != s.work {
		t.Errorf("OPS_HOME = %q, want the directory of the build", home)
	}
	s.checkConfig(t, []string{`"--instance-settings"`, `"169.254.169.253"`, `"Uefi": true`}, nil)
	s.checkInfo(t, 3000000)
	disk, err := gzip.NewReader(strings.NewReader(s.read(t, s.out)))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(disk)
	image := s.read(t, filepath.Join(s.work, ".ops", "images", "clanker-core-aws"))
	if err != nil || !bytes.Equal(raw, []byte(image)) {
		t.Errorf("the asset does not hold the image of ops: %v", err)
	}
}

// The asset for Google Cloud is the form that Compute Engine imports: a gzip'd tar file in
// the GNU format whose only member is disk.raw, the image of ops padded with zeros to 1 GiB.
func TestTheDiskImageForGoogleCloudIsDiskRawInATarFile(t *testing.T) {
	s := newStage(t, "gcp")
	if err := s.run(); err != nil {
		t.Fatal(err)
	}
	if args := s.read(t, filepath.Join(s.work, "args")); !strings.Contains(args,
		"core-gcp.ops.json -i clanker-core-gcp --arch arm64 --nanos-version "+release.Nanos) {
		t.Errorf("ops got %q", args)
	}
	s.checkConfig(t, []string{`"gcp"`, `"169.254.169.254"`, `"Uefi": true`},
		[]string{"--instance-settings"})
	s.checkInfo(t, release.GCPDiskUnit)
	members := openDiskRaw(t, s.read(t, s.out))
	image := s.read(t, filepath.Join(s.work, ".ops", "images", "clanker-core-gcp"))
	checkPadded(t, members, []byte(image))
	if _, err := members.Next(); err != io.EOF {
		t.Errorf("the archive has a second member: %v", err)
	}
}

// openDiskRaw opens the archive of an asset for Google Cloud at its first member, which must
// be the regular file disk.raw of 1 GiB in the GNU format.
func openDiskRaw(t *testing.T, asset string) *tar.Reader {
	t.Helper()
	compressed, err := gzip.NewReader(strings.NewReader(asset))
	if err != nil {
		t.Fatal(err)
	}
	members := tar.NewReader(compressed)
	header, err := members.Next()
	if err != nil {
		t.Fatal(err)
	}
	want := tar.Header{Typeflag: tar.TypeReg, Name: "disk.raw", Size: release.GCPDiskUnit,
		Format: tar.FormatGNU}
	got := tar.Header{Typeflag: header.Typeflag, Name: header.Name, Size: header.Size,
		Format: header.Format}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("member = %+v, want %+v", got, want)
	}
	return members
}

// checkPadded reads a disk and checks that it is image followed by zeros only. It reads the
// zeros a block at a time, so that the test does not hold a disk of 1 GiB.
func checkPadded(t *testing.T, disk io.Reader, image []byte) {
	t.Helper()
	start := make([]byte, len(image))
	if _, err := io.ReadFull(disk, start); err != nil || !bytes.Equal(start, image) {
		t.Fatalf("disk.raw does not start with the image of ops: %v", err)
	}
	block, zeros := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		n, err := disk.Read(block)
		if !bytes.Equal(block[:n], zeros[:n]) {
			t.Fatal("disk.raw has data after the image of ops")
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Both images can share one directory of the build, so ops downloads the kernel once.
func TestTheImagesOfBothCloudsShareTheDirectoryOfTheBuild(t *testing.T) {
	aws := newStage(t, "aws")
	gcp := aws
	gcp.cloud, gcp.out = "gcp", filepath.Join(aws.dir, release.CoreImageGCPAsset)
	gcp.info = filepath.Join(aws.dir, "gcp.json")
	if err := aws.run(); err != nil {
		t.Fatal(err)
	}
	if err := gcp.run(); err != nil {
		t.Fatal(err)
	}
	aws.checkInfo(t, 3000000)
	gcp.checkInfo(t, release.GCPDiskUnit)
}

func TestTheBuildFailsWhenOpsLeavesNoImage(t *testing.T) {
	s := newStage(t, "aws")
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
	s := newStage(t, "aws")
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

func TestTheBuildNeedsEveryPathAndACloud(t *testing.T) {
	err := run(context.Background(), []string{"-cloud", "aws", "-work", "w", "-binary", "b",
		"-out", "o"})
	if err == nil || !strings.Contains(err.Error(), "-info FILE") {
		t.Fatalf("error = %v", err)
	}
	for _, cloud := range []string{"", "azure"} {
		err := run(context.Background(), []string{"-cloud", cloud, "-work", "w", "-binary",
			"b", "-out", "o", "-info", "i"})
		if err == nil || !strings.Contains(err.Error(), "give aws or gcp") {
			t.Errorf("-cloud %q: error = %v", cloud, err)
		}
	}
}

// With -arch amd64 the build takes a linux/amd64 binary, asks ops for an amd64 image under its
// own name, and writes a configuration without UEFI. The arm64 build can share the directory.
func TestTheX86ImageForGoogleCloudIsBuiltFromAnAMD64Binary(t *testing.T) {
	s := newStage(t, "gcp")
	s.binary = writeBinary(t, s.dir, 0x3e)
	args := []string{"-cloud", "gcp", "-arch", "amd64", "-ops", s.ops, "-work", s.work,
		"-binary", s.binary, "-out", s.out, "-info", s.info}
	if err := run(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if got := s.read(t, filepath.Join(s.work, "args")); !strings.Contains(got,
		"core-gcp-amd64.ops.json -i clanker-core-gcp-amd64 --arch amd64 --nanos-version "+
			release.Nanos) {
		t.Errorf("ops got %q", got)
	}
	s.checkConfig(t, []string{`"gcp"`, `"169.254.169.254"`, `"Uefi": false`}, nil)
	s.checkInfo(t, release.GCPDiskUnit)
	image := s.read(t, filepath.Join(s.work, ".ops", "images", "clanker-core-gcp-amd64"))
	checkPadded(t, openDiskRaw(t, s.read(t, s.out)), []byte(image))
}

func TestTheBuildRefusesTheBinaryOfTheOtherArchitecture(t *testing.T) {
	for _, test := range []struct {
		arch    string
		machine byte
		want    string
	}{{"amd64", 0xb7, "dist/clanker-linux-amd64"}, {"arm64", 0x3e, "dist/clanker-linux-arm64"}} {
		s := newStage(t, "gcp")
		s.binary = writeBinary(t, s.dir, test.machine)
		err := run(context.Background(), []string{"-cloud", "gcp", "-arch", test.arch, "-ops",
			s.ops, "-work", s.work, "-binary", s.binary, "-out", s.out, "-info", s.info})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("-arch %s: error = %v, want a refusal that names %s", test.arch, err,
				test.want)
		}
	}
}

func TestTheArchitectureIsArm64OrAMD64ForGoogleCloud(t *testing.T) {
	for _, test := range []struct{ cloud, arch, want string }{
		{"gcp", "riscv64", "give arm64 or amd64"},
		{"aws", "amd64", "for -cloud gcp only"},
	} {
		err := run(context.Background(), []string{"-cloud", test.cloud, "-arch", test.arch,
			"-work", "w", "-binary", "b", "-out", "o", "-info", "i"})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("-cloud %s -arch %s: error = %v", test.cloud, test.arch, err)
		}
	}
}
