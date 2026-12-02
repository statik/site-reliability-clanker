// Package tofu chooses the OpenTofu program that the installer runs on this machine. A
// release of S.R.C. runs one pinned release of OpenTofu: the copy in the macOS app, or a copy
// that it downloads once and checks against the SHA-256 that it carries. A development build
// runs the tofu on PATH.
package tofu

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
)

// sumsFile has a line "<sha256>  tofu_<version>_<platform>.zip" for each platform.
//
//go:embed opentofu.sums
var sumsFile string

// Pin is a release of OpenTofu and the SHA-256 of its zip for each platform.
type Pin struct {
	Version string
	// Sums is the SHA-256 of each zip in hex, by platform such as darwin_arm64.
	Sums map[string]string
}

var (
	sumLine = regexp.MustCompile(`^([0-9a-f]{64})  ` +
		`tofu_([0-9]+\.[0-9]+\.[0-9]+)_([a-z]+_[a-z0-9]+)\.zip$`)
	pinnedRelease = mustParsePin(sumsFile)
)

// Pinned returns the release of OpenTofu that a release of S.R.C. runs.
func Pinned() Pin { return pinnedRelease }

// ParsePin reads lines of a checksum file of OpenTofu: one zip of one release for each
// platform. Empty lines and lines that start with # are comments.
func ParsePin(text string) (Pin, error) {
	pin := Pin{Sums: map[string]string{}}
	for number, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		match := sumLine.FindStringSubmatch(line)
		if match == nil {
			return Pin{}, fmt.Errorf("line %d of the OpenTofu pin is not "+
				"\"<sha256>  tofu_<version>_<platform>.zip\": %q", number+1, line)
		}
		sum, version, platform := match[1], match[2], match[3]
		if pin.Version != "" && pin.Version != version {
			return Pin{}, fmt.Errorf("the OpenTofu pin names two releases, %s and %s",
				pin.Version, version)
		}
		if _, found := pin.Sums[platform]; found {
			return Pin{}, fmt.Errorf("the OpenTofu pin has two lines for %s", platform)
		}
		pin.Version, pin.Sums[platform] = version, sum
	}
	if pin.Version == "" {
		return Pin{}, fmt.Errorf("the OpenTofu pin has no release")
	}
	return pin, nil
}

func mustParsePin(text string) Pin {
	pin, err := ParsePin(text)
	if err != nil {
		panic("internal/tofu/opentofu.sums: " + err.Error())
	}
	return pin
}

// Archive is the name of the zip of a platform in the release.
func (p Pin) Archive(platform string) string {
	return "tofu_" + p.Version + "_" + platform + ".zip"
}
