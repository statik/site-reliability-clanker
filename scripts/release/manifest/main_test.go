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

// releaseFiles writes the files of the other release steps, with the Arm disk image for
// Google Cloud of gcp and an x86-64 one, and returns them with the binary of the core.
func releaseFiles(t *testing.T, gcp string) (sources, string) {
	t.Helper()
	dir := t.TempDir()
	images := writeFile(t, dir, "images.json", `{"runner": {"repository": `+
		`"ghcr.io/statik/site-reliability-clanker/runner", "tag": "v0.5.0", "digest": "`+
		testDigest+`"}, "applications": {}}`)
	coreImage := writeFile(t, dir, "core-image.json", `{"sha256": "`+testSum+`", "size": 40,`+
		` "disk_size": 120, "nanos": "`+release.Nanos+`"}`)
	coreImageGCP := writeFile(t, dir, "core-image-gcp.json", gcp)
	coreImageGCPAMD64 := writeFile(t, dir, "core-image-gcp-amd64.json", gcpAMD64ImageInfo)
	binary := writeFile(t, dir, release.CoreAsset, "core")
	return sources{images: images, coreImage: coreImage, coreImageGCP: coreImageGCP,
		coreImageGCPAMD64: coreImageGCPAMD64}, binary
}

const gcpAMD64ImageInfo = `{"sha256": "` + testSum + `", "size": 42, ` +
	`"disk_size": 1073741824, "nanos": "` + release.Nanos + `"}`

const gcpImageInfo = `{"sha256": "` + testSum + `", "size": 41, "disk_size": 1073741824, ` +
	`"nanos": "` + release.Nanos + `"}`

func TestTheManifestHasTheDiskImageOfTheCore(t *testing.T) {
	files, binary := releaseFiles(t, gcpImageInfo)
	data, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := release.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	want := release.CoreImage{SHA256: testSum, Size: 40, DiskSize: 120, Nanos: release.Nanos}
	if manifest.CoreImage != want || manifest.Binaries[release.CoreAsset] == "" {
		t.Errorf("manifest = %+v", manifest)
	}

	refusals := map[string]string{
		`{"sha256": "` + testSum + `", "size": 40}`: "disk size",
		`{"sha": "` + testSum + `"}`:                "unknown field",
	}
	for info, want := range refusals {
		writeFile(t, filepath.Dir(files.coreImage), "core-image.json", info)
		_, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the disk image %s: %v, want an error with %q", info, err, want)
		}
	}
}

// The manifest pins the disk image for Google Cloud too, whose raw disk fills whole GiB.
func TestTheManifestHasTheDiskImageForGoogleCloud(t *testing.T) {
	files, binary := releaseFiles(t, gcpImageInfo)
	data, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := release.Parse(data)
	want := release.CoreImage{SHA256: testSum, Size: 41, DiskSize: release.GCPDiskUnit,
		Nanos: release.Nanos}
	if err != nil || manifest.CoreImageGCP != want {
		t.Errorf("manifest = %+v, %v", manifest, err)
	}
	want.Size = 42
	if manifest.CoreImageGCPAMD64 != want {
		t.Errorf("the x86-64 disk image is %+v, want %+v", manifest.CoreImageGCPAMD64, want)
	}
	files, binary = releaseFiles(t, strings.Replace(gcpImageInfo, "1073741824", "120", 1))
	if _, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary}); err == nil ||
		!strings.Contains(err.Error(), "not a multiple of 1 GiB") {
		t.Errorf("a disk image for Google Cloud that is not whole GiB: %v", err)
	}
}

func TestTheManifestNeedsEachDiskImage(t *testing.T) {
	files, binary := releaseFiles(t, gcpImageInfo)
	out := filepath.Join(t.TempDir(), "m.json")
	if err := run([]string{"-images", files.images, "-out", out, binary}); err == nil ||
		!strings.Contains(err.Error(), "-core-image FILE") {
		t.Errorf("a run without -core-image: %v", err)
	}
	if err := run([]string{"-images", files.images, "-core-image", files.coreImage, "-out", out,
		binary}); err == nil || !strings.Contains(err.Error(), "-core-image-gcp FILE") {
		t.Errorf("a run without -core-image-gcp: %v", err)
	}
	if err := run([]string{"-images", files.images, "-core-image", files.coreImage,
		"-core-image-gcp", files.coreImageGCP, "-out", out, binary}); err == nil ||
		!strings.Contains(err.Error(), "-core-image-gcp-amd64 FILE") {
		t.Errorf("a run without -core-image-gcp-amd64: %v", err)
	}
	writeFile(t, filepath.Dir(files.coreImage), "core-image-gcp-amd64.json",
		strings.Replace(gcpAMD64ImageInfo, "1073741824", "120", 1))
	if _, err := build(files, "v0.5.0", strings.Repeat("a", 40), []string{binary}); err == nil ||
		!strings.Contains(err.Error(), release.CoreImageGCPAMD64Asset) {
		t.Errorf("an x86-64 disk image that is not whole GiB: %v", err)
	}
}
