// Command manifest writes the manifest of a release (internal/release): the images that
// scripts/release/push-images.sh pushed, the version, the commit and the SHA-256 of each
// binary that it gets. It refuses a manifest that is not valid, so a release build cannot
// carry one.
//
// Usage:
//
//	go run ./scripts/release/manifest -images FILE -version TAG -commit HASH -out FILE BINARY...
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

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
	version := flags.String("version", "", "the tag of the release")
	commit := flags.String("commit", "", "the full hash of the commit of the tag")
	out := flags.String("out", "", "the manifest to write")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *imagesFile == "" || *out == "" || flags.NArg() == 0 {
		return errors.New("give -images FILE, -version TAG, -commit HASH, -out FILE and the " +
			"binaries")
	}
	data, err := build(*imagesFile, *version, *commit, flags.Args())
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}
	return nil
}

// build makes the manifest of the images and the checksums of the binaries.
func build(imagesFile, version, commit string, binaries []string) ([]byte, error) {
	pushed, err := readImages(imagesFile)
	if err != nil {
		return nil, err
	}
	manifest := release.Manifest{Version: version, Commit: commit, Runner: pushed.Runner,
		Applications: pushed.Applications, Binaries: map[string]string{}}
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
	data, err := os.ReadFile(path)
	if err != nil {
		return images{}, fmt.Errorf("read the images of the release: %w", err)
	}
	var pushed images
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&pushed); err != nil {
		return images{}, fmt.Errorf("read %s: %w", path, err)
	}
	return pushed, nil
}
