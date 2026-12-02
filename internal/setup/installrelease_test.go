package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// arm64Header is the header of a 64-bit ELF program for arm64, as the stand-in of Docker
// writes it: enough for the checks of the build and for the stand-in of ops.
func arm64Header() []byte {
	header := make([]byte, 64)
	copy(header, "\x7fELF\x02\x01\x01")
	header[16], header[18], header[20] = 2, 0xb7, 1
	header[52], header[54], header[56], header[58] = 64, 56, 0, 64
	return header
}

// releaseStage is an installation stage whose installer is a release build: a registry of
// the release with its images, a registry of the account that the stand-in of OpenTofu
// names in its outputs, and a server with the assets of the release.
type releaseStage struct {
	*installStage
	manifest release.Manifest
	source   *testRegistry
	account  *testRegistry
	// core is what the server of the assets gives for the binary of the core, and
	// downloads counts its downloads.
	core      atomic.Pointer[[]byte]
	downloads atomic.Int64
	assets    *httptest.Server
}

func newReleaseStage(t *testing.T) *releaseStage {
	t.Helper()
	s := &releaseStage{installStage: newInstallStage(t), source: newTestRegistry(t, nil),
		account: newTestRegistry(t, nil)}
	t.Setenv("SRC_FIXTURE_REGISTRY", s.account.host)
	core := arm64Header()
	s.core.Store(&core)
	sum := sha256.Sum256(core)
	s.manifest = release.Manifest{Version: "v0.5.0", Commit: strings.Repeat("c", 40),
		Runner: s.source.pushIndex(t, "release/runner", "v0.5.0"),
		Applications: map[string][]release.Image{"paperboat": {
			s.source.pushImage(t, "release/paperboat", "1.0.0"),
			s.source.pushIndex(t, "release/paperboat", "1.2.0-bad")}},
		Binaries: map[string]string{release.CoreAsset: hex.EncodeToString(sum[:])}}
	if err := s.manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	s.assets = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0.5.0/"+release.CoreAsset ||
			r.Header.Get("User-Agent") != "site-reliability-clanker/v0.5.0" {
			http.NotFound(w, r)
			return
		}
		s.downloads.Add(1)
		w.Write(*s.core.Load()) //nolint:errcheck // a failed write fails the download
	}))
	t.Cleanup(s.assets.Close)
	return s
}

func (s *releaseStage) installer() *Installer {
	installer := s.installStage.installer()
	installer.Version, installer.Release = s.manifest.Version, &s.manifest
	installer.Files, installer.Downloads = os.DirFS(s.repo), s.assets.URL
	return installer
}

func (s *releaseStage) input() InstallInput {
	in := s.installStage.input()
	in.Source = ""
	return in
}

func (s *releaseStage) install() error {
	s.steps = nil
	_, err := s.installer().Install(context.Background(), s.input(), s.report())
	return err
}

func TestAReleaseIsInstalledWithoutDockerAndWithItsOwnImages(t *testing.T) {
	s := newReleaseStage(t)
	if err := s.install(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	s.checkPrivate(nil)
	for _, program := range []string{"docker", "make"} {
		if calls := s.calls(program + " "); len(calls) > 0 {
			t.Errorf("the installation of a release ran %s: %q", program, calls)
		}
	}
	runner := s.account.digestOf(t, "clanker-fixture/runner", "v0.5.0")
	if runner != s.manifest.Runner.Digest {
		t.Errorf("the runner repository holds %s, want %s", runner, s.manifest.Runner.Digest)
	}
	for _, image := range s.manifest.Applications["paperboat"] {
		if got := s.account.digestOf(t, "clanker-fixture/paperboat", image.Tag); got != image.Digest {
			t.Errorf("paperboat:%s is %s, want %s", image.Tag, got, image.Digest)
		}
	}
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil {
		t.Fatal(err)
	}
	if record.Runner.Release != "v0.5.0" || record.Runner.Digest != runner ||
		record.Runner.From != s.manifest.Runner.Reference() || record.Application != "v0.5.0" {
		t.Errorf("record = %+v", record)
	}
	if len(record.Images) != 1 || record.Images[0].Binary != s.manifest.Binaries[release.CoreAsset] ||
		record.Images[0].Release != "v0.5.0" {
		t.Errorf("images = %+v", record.Images)
	}
	applies := s.plans()
	if len(applies) != 2 || !strings.Contains(applies[1], "-var=runner_image_digest="+runner) {
		t.Errorf("applies of the home stack = %q", applies)
	}
	images := s.calls("ops image create")
	if len(images) != 1 || !strings.Contains(images[0],
		filepath.Join(s.dir(), "build", release.CoreAsset+"-v0.5.0")) {
		t.Errorf("ops = %q, want one image of the downloaded core", images)
	}
	s.checkSecondRunKeepsEverything(t)
}

// checkSecondRunKeepsEverything runs the installation again: the images are in the
// account already, the binary of the core is on this machine, and the image of the core
// exists.
func (s *releaseStage) checkSecondRunKeepsEverything(t *testing.T) {
	t.Helper()
	writes := s.account.writes.Load()
	if err := s.install(); err != nil {
		t.Fatalf("the second run: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if s.account.writes.Load() != writes {
		t.Error("the second run wrote to the registry of the account")
	}
	if s.downloads.Load() != 1 {
		t.Errorf("the binary of the core was downloaded %d times, want once", s.downloads.Load())
	}
	if images := s.calls("ops image create"); len(images) != 1 {
		t.Errorf("ops ran %d times, want once", len(images))
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "holds "+s.manifest.Runner.Digest+" of the release")
	}) {
		t.Errorf("the second run does not say that the runner image is there:\n%s",
			strings.Join(s.lines, "\n"))
	}
}

func TestAReleaseRefusesACoreWithAnotherChecksum(t *testing.T) {
	s := newReleaseStage(t)
	other := append(arm64Header(), []byte("changed")...)
	s.core.Store(&other)
	err := s.install()
	if err == nil || !strings.Contains(err.Error(), "step 7 of 10") ||
		!strings.Contains(err.Error(), "not the asset clanker-linux-arm64 of the release") ||
		!strings.Contains(err.Error(), s.manifest.Binaries[release.CoreAsset]) {
		t.Fatalf("the run ended with %v, want a refusal of the binary of the core", err)
	}
	path := filepath.Join(s.dir(), "build", release.CoreAsset+"-v0.5.0")
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("the refused binary stays at %s: %v", path, statErr)
	}
	if images := s.calls("ops image create"); len(images) != 0 {
		t.Errorf("ops made an image of a binary that was refused: %q", images)
	}
	good := arm64Header()
	s.core.Store(&good)
	if err := s.install(); err != nil {
		t.Fatalf("the run with the binary of the release: %v", err)
	}
}

func TestAReleaseStopsAtAnImageThatTheRegistryDoesNotHave(t *testing.T) {
	s := newReleaseStage(t)
	s.manifest.Runner.Digest = "sha256:" + strings.Repeat("2", 64)
	err := s.install()
	if err == nil || !strings.Contains(err.Error(), "step 5 of 10") ||
		!strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("the run ended with %v, want a stop at the runner image", err)
	}
	record, readErr := readRecord(filepath.Join(s.dir(), "install.json"))
	if readErr != nil || record.Runner.Digest != "" {
		t.Errorf("the record names a runner image after a failed copy: %+v, %v", record.Runner,
			readErr)
	}
}

func TestADevelopmentBuildNeedsACheckout(t *testing.T) {
	s := newInstallStage(t)
	in := s.input()
	in.Source = ""
	_, err := s.installer().Install(context.Background(), in, s.report())
	if err == nil || !strings.Contains(err.Error(), "step 1 of 10") ||
		!strings.Contains(err.Error(), "development build and brings no release") {
		t.Fatalf("the run ended with %v, want a request for a checkout", err)
	}
}

func TestAReleaseBuildBuildsFromACheckoutWhenThePersonGivesOne(t *testing.T) {
	s := newReleaseStage(t)
	in := s.input()
	in.Source = s.repo
	_, err := s.installer().Install(context.Background(), in, s.report())
	// The checkout is not at the tag v0.5.0 of the program, which a build from a checkout
	// refuses: the refusal shows that the run took the checkout.
	if err == nil || !strings.Contains(err.Error(), "this program is v0.5.0") {
		t.Fatalf("the run ended with %v, want the check of the release of the checkout", err)
	}
	if s.downloads.Load() != 0 || s.account.writes.Load() != 0 {
		t.Error("a run with a checkout used the release")
	}
}
