package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/release"
)

const (
	testDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testSum    = "2222222222222222222222222222222222222222222222222222222222222222"
)

func writeFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheManifestHasTheDiskImageOfTheCore(t *testing.T) {
	dir := t.TempDir()
	images := writeFile(t, dir, "images.json", `{"runner": {"repository": `+
		`"ghcr.io/statik/site-reliability-clanker/runner", "tag": "v0.5.0", "digest": "`+
		testDigest+`"}, "applications": {}}`)
	coreImage := writeFile(t, dir, "core-image.json", `{"sha256": "`+testSum+`", "size": 40,`+
		` "disk_size": 120, "nanos": "`+release.Nanos+`"}`)
	coreImageGCP := writeFile(t, dir, "core-image-gcp.json", `{"sha256": "`+testSum+`", `+
		`"size": 41, "disk_size": 1073741824, "nanos": "`+release.Nanos+`"}`)
	binary := writeFile(t, dir, release.CoreAsset, "core")
	files := sources{images: images, coreImage: coreImage, coreImageGCP: coreImageGCP}
	data, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := release.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	want := release.CoreImage{SHA256: testSum, Size: 40, DiskSize: 120, Nanos: release.Nanos}
	wantGCP := release.CoreImage{SHA256: testSum, Size: 41, DiskSize: release.GCPDiskUnit,
		Nanos: release.Nanos}
	if manifest.CoreImage != want || manifest.CoreImageGCP != wantGCP ||
		manifest.Binaries[release.CoreAsset] == "" {
		t.Errorf("manifest = %+v", manifest)
	}

	writeFile(t, dir, "core-image-gcp.json", `{"sha256": "`+testSum+`", "size": 41, `+
		`"disk_size": 120, "nanos": "`+release.Nanos+`"}`)
	if _, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary}); err == nil ||
		!strings.Contains(err.Error(), "not a multiple of 1 GiB") {
		t.Errorf("a disk image for Google Cloud that is not whole GiB: %v", err)
	}
	writeFile(t, dir, "core-image-gcp.json", `{"sha256": "`+testSum+`", "size": 41, `+
		`"disk_size": 1073741824, "nanos": "`+release.Nanos+`"}`)

	writeFile(t, dir, "core-image.json", `{"sha256": "`+testSum+`", "size": 40}`)
	if _, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary}); err == nil ||
		!strings.Contains(err.Error(), "disk size") {
		t.Errorf("a disk image without a disk size: %v", err)
	}
	writeFile(t, dir, "core-image.json", `{"sha": "`+testSum+`"}`)
	if _, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary}); err == nil ||
		!strings.Contains(err.Error(), "unknown field") {
		t.Errorf("a disk image with an unknown field: %v", err)
	}
	if err := run([]string{"-images", images, "-out", filepath.Join(dir, "m.json"),
		binary}); err == nil || !strings.Contains(err.Error(), "-core-image FILE") {
		t.Errorf("a run without -core-image: %v", err)
	}
	if err := run([]string{"-images", images, "-core-image", coreImage, "-out",
		filepath.Join(dir, "m.json"), binary}); err == nil ||
		!strings.Contains(err.Error(), "-core-image-gcp FILE") {
		t.Errorf("a run without -core-image-gcp: %v", err)
	}
}
