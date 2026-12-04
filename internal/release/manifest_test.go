package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testSum    = "5ee9fe8a1fa8b5d8d2fb4d0d3c2d0e6f1d6c4d7ab6d1e0a7e1e5c3b9b0a4f2e1"
)

func validManifest() Manifest {
	return Manifest{Version: "v0.5.0", Commit: strings.Repeat("a", 40),
		Runner: Image{Repository: "ghcr.io/statik/site-reliability-clanker/runner",
			Tag: "v0.5.0", Digest: testDigest},
		Applications: map[string][]Image{"paperboat": {{
			Repository: "ghcr.io/statik/site-reliability-clanker/paperboat", Tag: "1.2.0-bad",
			Digest: testDigest}}},
		Binaries: map[string]string{CoreAsset: testSum},
		CoreImage: CoreImage{SHA256: testSum, Size: 40 << 20, DiskSize: 120 << 20,
			Nanos: Nanos},
		CoreImageGCP: CoreImage{SHA256: testSum, Size: 41 << 20, DiskSize: GCPDiskUnit,
			Nanos: Nanos},
		CoreImageGCPAMD64: CoreImage{SHA256: testSum, Size: 42 << 20, DiskSize: GCPDiskUnit,
			Nanos: Nanos}}
}

func TestAValidManifestRoundTrips(t *testing.T) {
	data, err := validManifest().Encode()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Runner.Reference() != "ghcr.io/statik/site-reliability-clanker/runner@"+testDigest {
		t.Errorf("runner reference = %s", parsed.Runner.Reference())
	}
	if parsed.Applications["paperboat"][0].Tag != "1.2.0-bad" {
		t.Errorf("applications = %+v", parsed.Applications)
	}
	want := validManifest()
	if parsed.CoreImage != want.CoreImage || parsed.CoreImageGCP != want.CoreImageGCP ||
		parsed.CoreImageGCPAMD64 != want.CoreImageGCPAMD64 {
		t.Errorf("core images = %+v, %+v and %+v", parsed.CoreImage, parsed.CoreImageGCP,
			parsed.CoreImageGCPAMD64)
	}
}

func TestAManifestWithoutAPinnedImageOrChecksumIsRefused(t *testing.T) {
	cases := map[string]struct {
		change func(*Manifest)
		want   string
	}{
		"version that is not a tag": {func(m *Manifest) { m.Version = "v0.5.0-3-gabc1234-dirty" },
			"not the tag of a release"},
		"dev version":    {func(m *Manifest) { m.Version = "dev" }, "not the tag of a release"},
		"short commit":   {func(m *Manifest) { m.Commit = "abc1234" }, "full git commit hash"},
		"runner by tag":  {func(m *Manifest) { m.Runner.Digest = "" }, "by its digest only"},
		"runner sha512":  {func(m *Manifest) { m.Runner.Digest = "sha512:00" }, "by its digest only"},
		"runner version": {func(m *Manifest) { m.Runner.Tag = "v0.4.0" }, "not the version v0.5.0"},
		"application digest": {func(m *Manifest) {
			m.Applications["paperboat"][0].Digest = "latest"
		}, "an image of the application paperboat"},
		"application without images": {func(m *Manifest) {
			m.Applications["paperboat"] = nil
		}, "without an image"},
		"repository with a scheme": {func(m *Manifest) {
			m.Runner.Repository = "https://ghcr.io/runner"
		}, "not a repository of a registry"},
		"no core checksum": {func(m *Manifest) { delete(m.Binaries, CoreAsset) },
			"no checksum of clanker-linux-arm64"},
		"short checksum": {func(m *Manifest) { m.Binaries[CoreAsset] = "abc" }, "not a SHA-256"},
		"other asset": {func(m *Manifest) { m.Binaries["install.sh"] = testSum },
			"not a binary of a release"},
		"no disk image": {func(m *Manifest) { m.CoreImage = CoreImage{} },
			"for clanker-core-arm64.img.gz, which is not a SHA-256"},
		"disk image without a size": {func(m *Manifest) { m.CoreImage.Size = 0 },
			"must be above 0"},
		"disk image without a disk size": {func(m *Manifest) { m.CoreImage.DiskSize = 0 },
			"must be above 0"},
		"disk image too large": {func(m *Manifest) { m.CoreImage.DiskSize = maxDiskSize + 1 },
			"at most"},
		"disk image without a kernel": {func(m *Manifest) { m.CoreImage.Nanos = "nightly" },
			"Nanos release \"nightly\""},
		"no disk image for Google Cloud": {func(m *Manifest) { m.CoreImageGCP = CoreImage{} },
			"for clanker-core-gcp-arm64.tar.gz, which is not a SHA-256"},
		"a disk for Google Cloud that is not whole GiB": {func(m *Manifest) {
			m.CoreImageGCP.DiskSize = GCPDiskUnit + 512
		}, "not a multiple of 1 GiB"},
		"a disk for Google Cloud without a kernel": {func(m *Manifest) {
			m.CoreImageGCP.Nanos = ""
		}, "gives clanker-core-gcp-arm64.tar.gz the Nanos release \"\""},
		"no x86-64 disk image for Google Cloud": {func(m *Manifest) {
			m.CoreImageGCPAMD64 = CoreImage{}
		}, "for clanker-core-gcp-amd64.tar.gz, which is not a SHA-256"},
		"an x86-64 disk for Google Cloud that is not whole GiB": {func(m *Manifest) {
			m.CoreImageGCPAMD64.DiskSize = GCPDiskUnit - 512
		}, "gives clanker-core-gcp-amd64.tar.gz the disk size"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			manifest := validManifest()
			c.change(&manifest)
			err := manifest.Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one with %q", err, c.want)
			}
			if _, err := manifest.Encode(); err == nil {
				t.Error("Encode wrote a manifest that is not valid")
			}
		})
	}
}

func TestParseRefusesAnUnknownField(t *testing.T) {
	data, err := validManifest().Encode()
	if err != nil {
		t.Fatal(err)
	}
	typo := strings.Replace(string(data), `"runner"`, `"runer"`, 1)
	if _, err := Parse([]byte(typo)); err == nil || !strings.Contains(err.Error(), "runer") {
		t.Fatalf("error = %v, want a refusal of the field runer", err)
	}
	if _, err := Parse([]byte("{")); err == nil {
		t.Fatal("no error for a manifest that is not JSON")
	}
}

func TestVerifyFileComparesTheChecksumOfTheAsset(t *testing.T) {
	path := filepath.Join(t.TempDir(), CoreAsset)
	if err := os.WriteFile(path, []byte("core"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := FileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest := validManifest()
	manifest.Binaries[CoreAsset] = sum
	if err := manifest.VerifyFile(CoreAsset, path); err != nil {
		t.Fatalf("the file of the manifest was refused: %v", err)
	}
	if err := os.WriteFile(path, []byte("another core"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = manifest.VerifyFile(CoreAsset, path)
	if err == nil || !strings.Contains(err.Error(), "not the asset clanker-linux-arm64") ||
		!strings.Contains(err.Error(), sum) {
		t.Fatalf("error = %v, want a mismatch that names the expected checksum", err)
	}
	if err := manifest.VerifyFile("clanker-darwin-arm64", path); err == nil {
		t.Fatal("a file without a checksum in the manifest was accepted")
	}
	if err := manifest.VerifyFile(CoreAsset, filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Fatal("a missing file was accepted")
	}
}

func TestForProgramNeedsTheVersionOfTheProgram(t *testing.T) {
	saved := embedded
	t.Cleanup(func() { embedded = saved })
	embedded = nil
	if manifest, err := ForProgram("dev"); manifest != nil || err != nil {
		t.Fatalf("a build without a manifest gave %+v, %v", manifest, err)
	}
	data, err := validManifest().Encode()
	if err != nil {
		t.Fatal(err)
	}
	embedded = data
	if manifest, err := ForProgram("v0.5.0"); err != nil || manifest.Version != "v0.5.0" {
		t.Fatalf("the manifest of the program = %+v, %v", manifest, err)
	}
	if _, err := ForProgram("v0.4.0"); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("error = %v, want a refusal of a manifest of another version", err)
	}
	embedded = []byte(`{"version": "v0.5.0"}`)
	if _, _, err := Embedded(); err == nil || !strings.Contains(err.Error(), "build is broken") {
		t.Fatalf("error = %v, want a refusal of an embedded manifest that is not valid", err)
	}
}
