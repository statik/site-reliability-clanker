package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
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
// names in its outputs, a server with the assets of the release, and the stand-in of EBS
// and EC2 that receives the disk image of the core.
type releaseStage struct {
	*installStage
	manifest release.Manifest
	source   *testRegistry
	account  *testRegistry
	// core and disk are what the server of the assets gives for the binary of the core
	// and for its disk image, and downloads and diskDownloads count their downloads.
	core          atomic.Pointer[[]byte]
	disk          atomic.Pointer[[]byte]
	downloads     atomic.Int64
	diskDownloads atomic.Int64
	assets        *httptest.Server
	volumes       *fakeVolumes
}

func newReleaseStage(t *testing.T) *releaseStage {
	t.Helper()
	s := &releaseStage{installStage: newInstallStage(t), source: newTestRegistry(t, nil),
		account: newTestRegistry(t, nil)}
	t.Setenv("SRC_FIXTURE_REGISTRY", s.account.host)
	s.volumes = newFakeVolumes(t)
	s.volumes.state, s.volumes.account = s.state, os.Getenv("AWS_ENDPOINT_URL")
	t.Setenv("AWS_ENDPOINT_URL_EBS", s.volumes.server.URL)
	t.Setenv("AWS_ENDPOINT_URL_EC2", s.volumes.server.URL)
	core := arm64Header()
	s.core.Store(&core)
	disk, coreImage := gzipped(t, testDisk())
	s.disk.Store(&disk)
	sum := sha256.Sum256(core)
	s.manifest = release.Manifest{Version: "v0.5.0", Commit: strings.Repeat("c", 40),
		Runner: s.source.pushIndex(t, "release/runner", "v0.5.0"),
		Applications: map[string][]release.Image{"paperboat": {
			s.source.pushImage(t, "release/paperboat", "1.0.0"),
			s.source.pushIndex(t, "release/paperboat", "1.2.0-bad")}},
		Binaries:  map[string]string{release.CoreAsset: hex.EncodeToString(sum[:])},
		CoreImage: coreImage, CoreImageGCP: release.CoreImage{SHA256: coreImage.SHA256,
			Size: coreImage.Size, DiskSize: release.GCPDiskUnit, Nanos: coreImage.Nanos},
		CoreImageGCPAMD64: release.CoreImage{SHA256: coreImage.SHA256, Size: coreImage.Size,
			DiskSize: release.GCPDiskUnit, Nanos: coreImage.Nanos}}
	if err := s.manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	s.assets = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "site-reliability-clanker/v0.5.0" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/v0.5.0/" + release.CoreAsset:
			s.downloads.Add(1)
			w.Write(*s.core.Load()) //nolint:errcheck // a failed write fails the download
		case "/v0.5.0/" + release.CoreImageAsset:
			s.diskDownloads.Add(1)
			w.Write(*s.disk.Load()) //nolint:errcheck // a failed write fails the download
		default:
			http.NotFound(w, r)
		}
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
	for _, program := range []string{"docker", "make", "ops"} {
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
	record := s.saved(t)
	if record.Runner.Release != "v0.5.0" || record.Runner.Digest != runner ||
		record.Runner.From != s.manifest.Runner.Reference() || record.Application != "v0.5.0" {
		t.Errorf("record = %+v", record)
	}
	image := s.checkTheImageOfTheDisk(t, record)
	applies := s.plans()
	if len(applies) != 2 || !strings.Contains(applies[1], "-var=runner_image_digest="+runner) {
		t.Errorf("applies of the home stack = %q", applies)
	}
	checkText(t, "the applies of the home stack", strings.Join(applies, "\n"),
		"-var=core_image_id="+image.ID)
	s.checkSecondRunKeepsEverything(t)
}

// checkTheImageOfTheDisk checks that the record has one image of the core, which holds the
// disk image of the release and carries the tags of the organization, and returns it.
func (s *releaseStage) checkTheImageOfTheDisk(t *testing.T, record installRecord) Image {
	t.Helper()
	if len(record.Images) != 1 {
		t.Fatalf("images = %+v, want one", record.Images)
	}
	image := record.Images[0]
	checkSame(t, "the binary of the image", image.Binary, s.manifest.Binaries[release.CoreAsset])
	checkSame(t, "the release of the image", image.Release, "v0.5.0")
	checkSame(t, "the kernel of the image", image.Nanos, release.Nanos)
	checkSame(t, "unfinished snapshots", len(record.UnfinishedSnapshots), 0)
	checkSame(t, "downloads of the binary of the core", s.downloads.Load(), 0)
	checkSame(t, "downloads of the disk image", s.diskDownloads.Load(), 1)
	disk := s.volumes.disk(image.SnapshotID, s.manifest.CoreImage.DiskSize)
	checkSame(t, "the snapshot holds the disk image of the release", bytes.Equal(disk,
		testDisk()), true)
	want := map[string]string{"Name": "clanker-fixture-v0-5-0", "clanker_env": "fixture",
		"example:owner": fixtureTagValue}
	s.volumes.mu.Lock()
	form, tags := s.volumes.images[image.ID], s.volumes.snapshots[image.SnapshotID].tags
	s.volumes.mu.Unlock()
	checkSame(t, "the snapshot has the tags of the organization, Name and the environment",
		maps.Equal(tags, want), true)
	checkSame(t, "the image has the tags of the organization, Name and the environment",
		maps.Equal(imageTagsOf(form), want), true)
	return image.Image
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
	if s.diskDownloads.Load() != 1 {
		t.Errorf("the disk image of the core was downloaded %d times, want once",
			s.diskDownloads.Load())
	}
	if registered := s.volumes.count("RegisterImage"); registered != 1 {
		t.Errorf("%d images were registered, want one", registered)
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "holds "+s.manifest.Runner.Digest+" of the release")
	}) {
		t.Errorf("the second run does not say that the runner image is there:\n%s",
			strings.Join(s.lines, "\n"))
	}
}

// An image that an older installer registered with gp2 is not reused: the run registers a
// new image from a new snapshot, with a gp3 root volume, and removes the old image.
func TestAReleaseReplacesARecordedImageWithAGP2RootVolume(t *testing.T) {
	s := newReleaseStage(t)
	if err := s.install(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	old := s.saved(t).Images[0]
	images := filepath.Join(s.state, "images")
	text, err := os.ReadFile(images)
	if err != nil {
		t.Fatal(err)
	}
	write(t, images, strings.TrimSpace(string(text))+" gp2\n", 0o600)

	if err := s.install(); err != nil {
		t.Fatalf("the second run: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	checkSame(t, "registered images", s.volumes.count("RegisterImage"), 2)
	record := s.saved(t)
	if len(record.Images) != 1 || record.Images[0].ID == old.ID {
		t.Fatalf("recorded images = %+v, want one new image and not %s", record.Images, old.ID)
	}
	s.volumes.mu.Lock()
	form := s.volumes.images[record.Images[0].ID]
	s.volumes.mu.Unlock()
	checkSame(t, "volume type of the new image",
		first(form, "BlockDeviceMapping.1.Ebs.VolumeType"), "gp3")
	checkText(t, "the log", strings.Join(s.lines, "\n"), old.ID+" of v0.5.0 has a gp2 root volume")
}

func TestAReleaseRefusesADiskImageWithAnotherChecksum(t *testing.T) {
	s := newReleaseStage(t)
	changed := testDisk()
	changed[7]++
	other, _ := gzipped(t, changed)
	s.disk.Store(&other)
	err := s.install()
	if err == nil {
		t.Fatal("the run with another disk image passed")
	}
	checkText(t, "the error", err.Error(), "step 7 of 13", "not the asset of the release",
		s.manifest.CoreImage.SHA256)
	for operation, want := range map[string]int{"CompleteSnapshot": 0, "RegisterImage": 0,
		"DeleteSnapshot": 1} {
		checkSame(t, "calls of "+operation, s.volumes.count(operation), want)
	}
	checkSame(t, "snapshots in the account", s.volumes.held(), 0)
	record := s.saved(t)
	checkSame(t, "recorded images", len(record.Images), 0)
	checkSame(t, "unfinished snapshots", len(record.UnfinishedSnapshots), 0)
	good, _ := gzipped(t, testDisk())
	s.disk.Store(&good)
	if err := s.install(); err != nil {
		t.Fatalf("the run with the disk image of the release: %v", err)
	}
}

func TestAnUploadThatStoppedStartsAgain(t *testing.T) {
	s := newReleaseStage(t)
	s.volumes.failBlock, s.volumes.pending = 2, true
	err := s.install()
	if err == nil {
		t.Fatal("the run with a failed block passed")
	}
	checkText(t, "the error", err.Error(), "write block 2 of the snapshot")
	record := s.saved(t)
	if len(record.UnfinishedSnapshots) != 1 {
		t.Fatalf("unfinished snapshots %q, want the pending one", record.UnfinishedSnapshots)
	}
	stopped := record.UnfinishedSnapshots[0]
	checkText(t, "the log", strings.Join(s.lines, "\n"), "AWS did not delete the snapshot "+
		stopped+" of an upload that did not finish: IncorrectState")
	s.volumes.failBlock, s.volumes.pending = -1, false
	s.lines = nil
	if err := s.install(); err != nil {
		t.Fatalf("the run after the stop: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	checkText(t, "the log", strings.Join(s.lines, "\n"), "Removed the snapshot "+stopped+
		" of an upload")
	record = s.saved(t)
	checkSame(t, "unfinished snapshots", len(record.UnfinishedSnapshots), 0)
	checkSame(t, "recorded images", len(record.Images), 1)
	checkSame(t, "snapshots in the account", s.volumes.held(), 1)
}

func TestTheRemovalWaitsForAPendingUpload(t *testing.T) {
	s := newReleaseStage(t)
	s.volumes.failBlock, s.volumes.pending = 2, true
	if err := s.install(); err == nil {
		t.Fatal("the run with a failed block passed")
	}
	err := s.uninstall()
	if err == nil {
		t.Fatal("the removal passed with a pending snapshot")
	}
	checkText(t, "the error of the removal", err.Error(), "AWS did not delete the snapshots")
	s.volumes.pending = false
	if err := s.uninstall(); err != nil {
		t.Fatalf("the removal after the upload ended: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	checkSame(t, "snapshots in the account", s.volumes.held(), 0)
}

// A run that stopped after the registration of the image and before the record of it left
// an image of the release and its snapshot, recorded as unfinished. AWS refuses to delete a
// snapshot that an image uses, so the next run removes the image first.
func TestARunThatStoppedAfterTheRegistrationStartsAgain(t *testing.T) {
	s := newReleaseStage(t)
	if err := s.install(); err != nil {
		t.Fatal(err)
	}
	record := s.saved(t)
	stopped := record.Images[0]
	record.Images, record.UnfinishedSnapshots = nil, []string{stopped.SnapshotID}
	if err := writeRecord(filepath.Join(s.dir(), "install.json"), record); err != nil {
		t.Fatal(err)
	}
	s.lines = nil
	if err := s.install(); err != nil {
		t.Fatalf("the run after the stop: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	record = s.saved(t)
	checkSame(t, "unfinished snapshots", len(record.UnfinishedSnapshots), 0)
	checkSame(t, "recorded images", len(record.Images), 1)
	checkSame(t, "images in the account", strings.Count(s.file(filepath.Join(s.state,
		"images")), " tagged"), 1)
	checkSame(t, "the image of the stopped run is left", strings.Contains(s.file(
		filepath.Join(s.state, "images")), stopped.ID), false)
	checkSame(t, "snapshots in the account", s.volumes.held(), 1)
}

func TestAReleaseWithAnotherKernelMakesTheImageWithOps(t *testing.T) {
	s := newReleaseStage(t)
	in := s.input()
	in.Nanos = "0.1.56"
	if _, err := s.installer().Install(context.Background(), in, s.report()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	images := s.calls("ops image create")
	if len(images) != 1 {
		t.Fatalf("ops = %q, want one image", images)
	}
	checkText(t, "the call of ops", images[0], filepath.Join(s.dir(), "build",
		release.CoreAsset+"-v0.5.0"), "--nanos-version 0.1.56")
	checkSame(t, "downloads of the disk image", s.diskDownloads.Load(), 0)
	checkSame(t, "calls of EBS and EC2", len(s.volumes.called()), 0)
}

func TestAReleaseRefusesACoreWithAnotherChecksum(t *testing.T) {
	s := newReleaseStage(t)
	other := append(arm64Header(), []byte("changed")...)
	s.core.Store(&other)
	in := s.input()
	in.Nanos = "0.1.56"
	_, err := s.installer().Install(context.Background(), in, s.report())
	if err == nil || !strings.Contains(err.Error(), "step 7 of 13") ||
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
	if _, err := s.installer().Install(context.Background(), in, s.report()); err != nil {
		t.Fatalf("the run with the binary of the release: %v", err)
	}
}

func TestAReleaseStopsAtAnImageThatTheRegistryDoesNotHave(t *testing.T) {
	s := newReleaseStage(t)
	s.manifest.Runner.Digest = "sha256:" + strings.Repeat("2", 64)
	err := s.install()
	if err == nil || !strings.Contains(err.Error(), "step 5 of 13") ||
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
	if err == nil || !strings.Contains(err.Error(), "step 1 of 13") ||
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

// saved reads the record of the installer.
func (s *releaseStage) saved(t *testing.T) installRecord {
	t.Helper()
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil {
		t.Fatal(err)
	}
	return record
}
