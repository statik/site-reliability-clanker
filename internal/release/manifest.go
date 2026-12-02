package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
)

// VersionHeader is the header of the answer of the core to GET /healthz that names the
// release of its program.
const VersionHeader = "X-Clanker-Version"

// CoreAsset is the release asset that the core runs on AWS: the machine image of the core
// is made from it. It carries no manifest, because the manifest holds its checksum.
const CoreAsset = "clanker-linux-arm64"

// embedded is release.json, which `make release RELEASE_IMAGES=...` writes. It is nil in a
// build without the tag `release`.
var embedded []byte

// Image is a container image of a release: the repository where `make release-images`
// pushed it, the tag that a copy gives it, and its digest, which a copy verifies.
type Image struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
}

// Reference is the image by its digest, as a registry names it.
func (i Image) Reference() string { return i.Repository + "@" + i.Digest }

// Manifest is what a release brings for the installer on AWS: the runner image, the images
// of each application pack that has a build program, and the SHA-256 of the release assets.
// A release build carries it, so the installer trusts no tag of a registry and no file of a
// download that the manifest does not pin.
type Manifest struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Runner  Image  `json:"runner"`
	// Applications are the images of each pack, by the name of the pack.
	Applications map[string][]Image `json:"applications"`
	// Binaries is the SHA-256 of each `clanker-*` asset, in hex. The manifest that a binary
	// carries has CoreAsset only; the asset release.json has every binary.
	Binaries map[string]string `json:"binaries"`
}

var (
	versionPattern    = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
	commitPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	repositoryPattern = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)+$`)
	imageTagPattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestPattern     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	sumPattern        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	assetPattern      = regexp.MustCompile(`^clanker-(darwin|linux)-(arm64|amd64)$`)
)

// Parse reads a manifest and validates it. A field that the manifest does not know is an
// error, so that a typo cannot drop an image.
func Parse(data []byte) (Manifest, error) {
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("read the release manifest: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// Validate checks every field: the version is a tag of a release, each image has a digest,
// and the checksum of the core is present.
func (m Manifest) Validate() error {
	if !versionPattern.MatchString(m.Version) {
		return fmt.Errorf("the release manifest has the version %q, which is not the tag of "+
			"a release such as v0.5.0", m.Version)
	}
	if !commitPattern.MatchString(m.Commit) {
		return fmt.Errorf("the release manifest of %s has the commit %q, which is not a full "+
			"git commit hash", m.Version, m.Commit)
	}
	if err := m.Runner.validate("the runner image"); err != nil {
		return err
	}
	if m.Runner.Tag != m.Version {
		return fmt.Errorf("the runner image of the release manifest has the tag %q, not the "+
			"version %s", m.Runner.Tag, m.Version)
	}
	if err := m.validateApplications(); err != nil {
		return err
	}
	return m.validateBinaries()
}

func (m Manifest) validateApplications() error {
	for _, name := range sortedKeys(m.Applications) {
		if len(m.Applications[name]) == 0 {
			return fmt.Errorf("the release manifest lists the application %s without an image",
				name)
		}
		for _, image := range m.Applications[name] {
			if err := image.validate("an image of the application " + name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m Manifest) validateBinaries() error {
	if _, found := m.Binaries[CoreAsset]; !found {
		return fmt.Errorf("the release manifest of %s has no checksum of %s, the binary of "+
			"the core", m.Version, CoreAsset)
	}
	for _, name := range sortedKeys(m.Binaries) {
		if !assetPattern.MatchString(name) {
			return fmt.Errorf("the release manifest has a checksum of %q, which is not a "+
				"binary of a release", name)
		}
		if !sumPattern.MatchString(m.Binaries[name]) {
			return fmt.Errorf("the release manifest has the checksum %q for %s, which is not "+
				"a SHA-256 in hex", m.Binaries[name], name)
		}
	}
	return nil
}

func (i Image) validate(what string) error {
	switch {
	case !repositoryPattern.MatchString(i.Repository):
		return fmt.Errorf("%s has the repository %q, which is not a repository of a "+
			"registry", what, i.Repository)
	case !imageTagPattern.MatchString(i.Tag):
		return fmt.Errorf("%s (%s) has the tag %q, which is not valid", what, i.Repository,
			i.Tag)
	case !digestPattern.MatchString(i.Digest):
		return fmt.Errorf("%s (%s:%s) has the digest %q, not a digest sha256:<64 hex>: the "+
			"installer copies an image by its digest only", what, i.Repository, i.Tag,
			i.Digest)
	}
	return nil
}

// Embedded returns the manifest of this binary. The second value is false for a build
// without a manifest: a development build, or the binary of the core.
func Embedded() (Manifest, bool, error) {
	if len(embedded) == 0 {
		return Manifest{}, false, nil
	}
	manifest, err := Parse(embedded)
	if err != nil {
		return Manifest{}, false, fmt.Errorf("the manifest of this binary is not valid, so "+
			"the build is broken: %w", err)
	}
	return manifest, true, nil
}

// ForProgram returns the manifest of this binary when the program is of the same version.
// A manifest of another version means that the build is broken.
func ForProgram(version string) (*Manifest, error) {
	manifest, found, err := Embedded()
	if err != nil || !found {
		return nil, err
	}
	if manifest.Version != version {
		return nil, fmt.Errorf("this program is %s and carries the manifest of the release "+
			"%s: the build is broken. Download the release again", version, manifest.Version)
	}
	return &manifest, nil
}

// FileSHA256 returns the SHA-256 of a file in hex.
func FileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// VerifyFile checks that a file has the SHA-256 that the manifest gives for an asset.
func (m Manifest) VerifyFile(asset, path string) error {
	want, found := m.Binaries[asset]
	if !found {
		return fmt.Errorf("the release manifest of %s has no checksum of %s", m.Version, asset)
	}
	got, err := FileSHA256(path)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s has the SHA-256 %s, and the release manifest of %s says %s: "+
			"the file is not the asset %s of the release", path, got, m.Version, want, asset)
	}
	return nil
}

// Encode writes the manifest as indented JSON after it validates it.
func (m Manifest) Encode() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, errors.New("encode the release manifest: " + err.Error())
	}
	return append(data, '\n'), nil
}

// sortedKeys returns the keys of a map in order, so that errors do not depend on the map.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
