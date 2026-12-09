// Command manifest writes the manifest of a release (internal/release): the images that
// scripts/release/push-images.sh pushed, the version, the commit, the SHA-256 of each
// binary that it gets, and the disk images of the core for AWS and for Google Cloud (Arm and
// x86-64) that scripts/release/coreimage built. It refuses a manifest that is not valid, so a release
// build cannot carry one.
//
// Usage:
//
//	go run ./scripts/release/manifest -images FILE -core-image FILE -core-image-gcp FILE \
//	    -core-image-gcp-amd64 FILE -version TAG -commit HASH -out FILE BINARY...
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// images is the file of push-images.sh.
type images struct {
	Runner       release.Image              `json:"runner"`
	Applications map[string][]release.Image `json:"applications"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "manifest:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("manifest", flag.ContinueOnError)
	imagesFile := flags.String("images", "", "the file of scripts/release/push-images.sh")
	coreImageFile := flags.String("core-image", "", "the file of scripts/release/coreimage "+
		"for aws")
	coreImageGCPFile := flags.String("core-image-gcp", "", "the file of "+
		"scripts/release/coreimage for gcp")
	coreImageGCPAMD64File := flags.String("core-image-gcp-amd64", "", "the file of "+
		"scripts/release/coreimage for gcp with -arch amd64")
	version := flags.String("version", "", "the tag of the release")
	commit := flags.String("commit", "", "the full hash of the commit of the tag")
	out := flags.String("out", "", "the manifest to write")
	if err := flags.Parse(args); err != nil {
		return err
	}
	given := []string{*imagesFile, *coreImageFile, *coreImageGCPFile, *coreImageGCPAMD64File,
		*out}
	if slices.Contains(given, "") || flags.NArg() == 0 {
		return errors.New("give -images FILE, -core-image FILE, -core-image-gcp FILE, " +
			"-core-image-gcp-amd64 FILE, -version TAG, -commit HASH, -out FILE and the binaries")
	}
	files := sources{images: *imagesFile, coreImage: *coreImageFile,
		coreImageGCP: *coreImageGCPFile, coreImageGCPAMD64: *coreImageGCPAMD64File}
	data, err := build(files, *version, *commit, flags.Args())
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}
	return nil
}

// sources are the files of the other release steps that the manifest takes.
type sources struct {
	images, coreImage, coreImageGCP, coreImageGCPAMD64 string
}

// build makes the manifest of the images, the disk images of the core and the checksums of
// the binaries.
func build(files sources, version, commit string, binaries []string) ([]byte, error) {
	pushed, err := readImages(files.images)
	if err != nil {
		return nil, err
	}
	manifest := release.Manifest{Version: version, Commit: commit, Runner: pushed.Runner,
		Applications: pushed.Applications, Binaries: map[string]string{}}
	diskImages := []struct {
		path  string
		image *release.CoreImage
	}{{files.coreImage, &manifest.CoreImage}, {files.coreImageGCP, &manifest.CoreImageGCP},
		{files.coreImageGCPAMD64, &manifest.CoreImageGCPAMD64}}
	for _, disk := range diskImages {
		if err := readStrict(disk.path, disk.image); err != nil {
			return nil, err
		}
	}
	for _, binary := range binaries {
		sum, err := release.FileSHA256(binary)
		if err != nil {
			return nil, err
		}
		manifest.Binaries[filepath.Base(binary)] = sum
	}
	return manifest.Encode()
}

func readImages(path string) (images, error) {
	var pushed images
	if err := readStrict(path, &pushed); err != nil {
		return images{}, fmt.Errorf("read the images of the release: %w", err)
	}
	return pushed, nil
}

// readStrict reads a JSON file that has no unknown field.
func readStrict(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}
