package setup

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// The stand-in of ops answers from files in $FAKE_DIR, so that each test says what ops
// does, and keeps its arguments, its environment and its configuration there. It calls
// nothing.
const fakeOps = `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$@" >"${FAKE_DIR}/ops.args"
{
  echo "AWS_PROFILE=${AWS_PROFILE:-}"
  echo "AWS_REGION=${AWS_REGION:-}"
  echo "AWS_ACCESS_KEY_ID=${AWS_ACCESS_KEY_ID:-}"
} >"${FAKE_DIR}/ops.env"
config=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-c" ]; then config="$2"; fi
  shift
done
cp "${config}" "${FAKE_DIR}/ops.config"
if [ -f "${FAKE_DIR}/ops.fail" ]; then
  cat "${FAKE_DIR}/ops.fail" >&2
  exit 1
fi
if [ -f "${FAKE_DIR}/ops.says" ]; then
  cat "${FAKE_DIR}/ops.says"
fi
`

const (
	testImageID    = "ami-0fa1e2d3c4b5a6978"
	testSnapshotID = "snap-0a1b2c3d4e5f60718"
)

// stage is the directory of the stand-in of ops of one test, and the account that the AWS
// SDK calls.
type stage struct {
	t       *testing.T
	dir     string
	account *awstest.Account
}

// newStage puts the stand-in of ops first in PATH and starts an account without images.
// Without ops, PATH and HOME hold no ops.
func newStage(t *testing.T, withOps bool) stage {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if withOps {
		write(t, filepath.Join(bin, "ops"), fakeOps, 0o755)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("HOME", dir)
	t.Setenv("FAKE_DIR", dir)
	return stage{t: t, dir: dir, account: awstest.Start(t, &awstest.Account{})}
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func (s stage) read(name string) string {
	s.t.Helper()
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		s.t.Fatalf("read %s of the stand-ins: %v", name, err)
	}
	return string(data)
}

// operations returns the operations that the account answered, in their order.
func (s stage) operations() []string {
	operations := []string{}
	for _, call := range s.account.Calls() {
		operations = append(operations, call.Operation)
	}
	return operations
}

// hold makes the account hold the images and the snapshots.
func (s stage) hold(images []awstest.Image, snapshots []awstest.Snapshot) {
	s.account.Update(func(a *awstest.Account) { a.Images, a.Snapshots = images, snapshots })
}

// held returns the images and the snapshots that the account holds.
func (s stage) held() ([]awstest.Image, []awstest.Snapshot) {
	var images []awstest.Image
	var snapshots []awstest.Snapshot
	s.account.Update(func(a *awstest.Account) {
		images, snapshots = slices.Clone(a.Images), slices.Clone(a.Snapshots)
	})
	return images, snapshots
}

// writeELF writes the header of a 64-bit ELF program for the machine.
func writeELF(t *testing.T, path string, machine elf.Machine) {
	t.Helper()
	header := elf.Header64{Type: uint16(elf.ET_EXEC), Machine: uint16(machine),
		Version: uint32(elf.EV_CURRENT), Ehsize: 64, Phentsize: 56, Shentsize: 64}
	copy(header.Ident[:], elf.ELFMAG)
	header.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	header.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	header.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, header); err != nil {
		t.Fatal(err)
	}
	write(t, path, buf.String(), 0o755)
}

func testAWS() AWS {
	return AWS{Profile: "fixture", Region: "us-west-2", Env: "prod",
		SDK: NewSDK(&fakeClients{})}
}

func testBuild(t *testing.T, s stage) ImageBuild {
	t.Helper()
	binaryPath := filepath.Join(s.dir, "clanker-linux-arm64")
	writeELF(t, binaryPath, elf.EM_AARCH64)
	return ImageBuild{Binary: binaryPath, Release: "v0.3.0", Nanos: "0.1.55",
		Zone: "us-west-2a", Bucket: "unused-ops-bucket", Dir: s.dir}
}

// madeImage returns the image of the release v0.3.0 with the tag Name and the tags that
// ops gives it from its configuration, and its snapshot, which has only its name.
func madeImage(name string) ([]awstest.Image, []awstest.Snapshot) {
	return []awstest.Image{{ID: testImageID, Name: "clanker-prod-v0-3-0",
			SnapshotID: testSnapshotID, Tags: map[string]string{"Name": name, planTagKey: "prod"}}},
		[]awstest.Snapshot{{ID: testSnapshotID,
			Tags: map[string]string{"Name": "clanker-prod-v0-3-0"}}}
}

// opsMakesTheImage makes the account hold the image once ops has run.
func (s stage) opsMakesTheImage() {
	s.account.Update(func(a *awstest.Account) {
		a.OnCall = func(awstest.Call) error {
			if _, err := os.Stat(filepath.Join(s.dir, "ops.args")); err == nil && a.Images == nil {
				a.Images, a.Snapshots = madeImage("clanker-prod-v0-3-0")
			}
			return nil
		}
	})
}

// checkLookUp checks that a call looks for the images of this account with the name of the
// image of the release and the tag of the environment.
func checkLookUp(t *testing.T, call awstest.Call) {
	t.Helper()
	want := map[string]string{"Owner.1": "self", "Filter.1.Name": "tag:Name",
		"Filter.1.Value.1": "clanker-prod-v0-3-0", "Filter.2.Name": "tag:" + planTagKey,
		"Filter.2.Value.1": "prod"}
	for name, value := range want {
		if got := call.Params.Get(name); got != value {
			t.Errorf("%s of %s = %q, want %q", name, call.Operation, got, value)
		}
	}
}

func TestBuildImageRunsOpsWithTheReleaseKernelAndTagsTheImage(t *testing.T) {
	s := newStage(t, true)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAFIXTUREKEY")
	t.Setenv("AWS_PROFILE", "other")
	s.opsMakesTheImage()
	build := testBuild(t, s)

	image, err := testAWS().BuildImage(context.Background(), build)
	if err != nil {
		t.Fatal(err)
	}
	want := Image{Name: "clanker-prod-v0-3-0", ID: testImageID, SnapshotID: testSnapshotID}
	if image != want {
		t.Fatalf("image = %+v, want %+v", image, want)
	}

	configPath := filepath.Join(s.dir, "clanker-prod-v0-3-0.ops.json")
	args := strings.Fields(s.read("ops.args"))
	wantArgs := []string{"image", "create", build.Binary, "-t", "aws", "-c", configPath,
		"-i", "clanker-prod-v0-3-0", "--arch", "arm64", "--nanos-version", "0.1.55"}
	if !slices.Equal(args, wantArgs) {
		t.Fatalf("ops arguments = %q, want %q", args, wantArgs)
	}
	if slices.Contains(args, "-n") || slices.Contains(args, "--nightly") {
		t.Fatalf("ops got the nightly kernel: %q", args)
	}
	env := s.read("ops.env")
	if env != "AWS_PROFILE=fixture\nAWS_REGION=us-west-2\nAWS_ACCESS_KEY_ID=\n" {
		t.Fatalf("environment of ops = %q, want the profile and region of the survey "+
			"and no key", env)
	}

	wantCalls := []string{"ec2 DescribeImages", "ec2 DescribeImages", "ec2 CreateTags"}
	if operations := s.operations(); !slices.Equal(operations, wantCalls) {
		t.Fatalf("calls = %q, want %q", operations, wantCalls)
	}
	for _, call := range s.account.Calls("ec2 DescribeImages") {
		checkLookUp(t, call)
	}
	images, snapshots := s.held()
	if images[0].Tags[planTagKey] != "prod" || snapshots[0].Tags[planTagKey] != "prod" {
		t.Fatalf("tags of the image %v and of the snapshot %v, want %s=prod on both",
			images[0].Tags, snapshots[0].Tags, planTagKey)
	}
}

func TestBuildImageWritesAConfigurationWithoutASecret(t *testing.T) {
	s := newStage(t, true)
	s.opsMakesTheImage()
	if _, err := testAWS().BuildImage(context.Background(), testBuild(t, s)); err != nil {
		t.Fatal(err)
	}

	decoder := json.NewDecoder(strings.NewReader(s.read("ops.config")))
	decoder.DisallowUnknownFields()
	var config opsConfig
	if err := decoder.Decode(&config); err != nil {
		t.Fatalf("decode the configuration that ops got: %v", err)
	}
	wantCloud := opsCloudConfig{Zone: "us-west-2a", Flavor: "t4g.small",
		BucketName: "unused-ops-bucket", ImageName: "clanker-prod-v0-3-0",
		Tags: []opsTag{{Key: "clanker_env", Value: "prod"}}}
	if config.CloudConfig == nil || !reflect.DeepEqual(*config.CloudConfig, wantCloud) {
		t.Fatalf("CloudConfig = %+v, want %+v", config.CloudConfig, wantCloud)
	}
	checkImageConfig(t, config)
}

// checkImageConfig checks the part of a configuration of ops that every image of the core
// has: no setting of an installation, and the same in every account.
func checkImageConfig(t *testing.T, config opsConfig) {
	t.Helper()
	wantArgs := []string{"up", "--cloud", "aws", "--instance-settings", "--demo=false",
		"--addr", "0.0.0.0:7070", "--exit-delay=2m"}
	if !slices.Equal(config.Args, wantArgs) {
		t.Fatalf("Args = %q, want %q: the core reads env from the user data", config.Args,
			wantArgs)
	}
	if !slices.Equal(config.NameServers, []string{"169.254.169.253"}) {
		t.Fatalf("NameServers = %q, want the Amazon DNS server", config.NameServers)
	}
	if !config.Uefi {
		t.Fatal("the image has no UEFI boot, which Graviton needs")
	}
}

// releaseImageConfig decodes the configuration of ops of the image of a release on a cloud,
// which must hold no setting of an installation.
func releaseImageConfig(t *testing.T, cloud, arch string) opsConfig {
	t.Helper()
	data, err := ReleaseImageConfig(cloud, arch)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"CloudConfig", "Env", "prod", "us-west-2", "/src"} {
		if strings.Contains(string(data), setting) {
			t.Fatalf("the configuration of the image of a release has %q:\n%s", setting, data)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var config opsConfig
	if err := decoder.Decode(&config); err != nil {
		t.Fatal(err)
	}
	return config
}

func TestTheImageOfAReleaseHoldsNoSettingOfAnInstallation(t *testing.T) {
	checkImageConfig(t, releaseImageConfig(t, "aws", "arm64"))
}

// The image on Google Cloud boots with UEFI, asks the metadata server for names and reads no
// settings: it has no --instance-settings, which reads the user data of EC2.
func TestTheImageOfAReleaseForGoogleCloudStartsTheCoreOnGCP(t *testing.T) {
	config := releaseImageConfig(t, "gcp", "arm64")
	wantArgs := []string{"up", "--cloud", "gcp", "--demo=false", "--addr", "0.0.0.0:7070",
		"--exit-delay=2m"}
	if !slices.Equal(config.Args, wantArgs) {
		t.Errorf("Args = %q, want %q", config.Args, wantArgs)
	}
	if !slices.Equal(config.NameServers, []string{"169.254.169.254"}) {
		t.Errorf("NameServers = %q, want the metadata server of Compute Engine",
			config.NameServers)
	}
	if !config.Uefi {
		t.Error("the image has no UEFI boot, which an Arm instance of Compute Engine needs")
	}
	if _, err := ReleaseImageConfig("azure", "arm64"); err == nil ||
		!strings.Contains(err.Error(), "use aws or gcp") {
		t.Errorf("a cloud without an image: %v", err)
	}
}

// The x86-64 image for Google Cloud is the fallback of the boot check: it starts the same core
// but boots the way ops makes an image for Compute Engine, without UEFI.
func TestTheX86ImageForGoogleCloudBootsWithoutUEFI(t *testing.T) {
	arm, x86 := releaseImageConfig(t, "gcp", "arm64"), releaseImageConfig(t, "gcp", "amd64")
	if x86.Uefi {
		t.Error("the x86-64 image has UEFI boot")
	}
	x86.Uefi = true
	if !reflect.DeepEqual(arm, x86) {
		t.Errorf("the configurations differ beyond UEFI: %+v and %+v", arm, x86)
	}
}

func TestAReleaseImageIsForGoogleCloudOrArmOnAWS(t *testing.T) {
	for _, test := range [][2]string{{"aws", "amd64"}, {"gcp", "riscv64"}} {
		if _, err := ReleaseImageConfig(test[0], test[1]); err == nil {
			t.Errorf("ReleaseImageConfig(%q, %q) succeeded", test[0], test[1])
		}
	}
}

func TestBuildImageRefusesInputsBeforeItRunsAnything(t *testing.T) {
	tests := []struct {
		name   string
		change func(*AWS, *ImageBuild)
		want   string
	}{
		{"nightly kernel", func(_ *AWS, b *ImageBuild) { b.Nanos = "nightly" }, "Nanos version"},
		{"no kernel", func(_ *AWS, b *ImageBuild) { b.Nanos = "" }, "Nanos version"},
		{"release with a space", func(_ *AWS, b *ImageBuild) { b.Release = "v1 x" }, "release"},
		{"zone of another region", func(_ *AWS, b *ImageBuild) { b.Zone = "us-east-1a" },
			"not an availability zone of us-west-2"},
		{"bucket name", func(_ *AWS, b *ImageBuild) { b.Bucket = "Bad_Bucket" }, "bucket name"},
		{"environment name", func(a *AWS, _ *ImageBuild) { a.Env = "Prod" }, "environment name"},
		{"missing binary", func(_ *AWS, b *ImageBuild) { b.Binary += ".missing" },
			"read the binary"},
		{"no directory", func(_ *AWS, b *ImageBuild) { b.Dir = "" }, "directory"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s := newStage(t, true)
			a, build := testAWS(), testBuild(t, s)
			test.change(&a, &build)
			_, err := a.BuildImage(context.Background(), build)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want one about %q", err, test.want)
			}
			if _, err := os.Stat(filepath.Join(s.dir, "ops.args")); err == nil {
				t.Fatal("ops ran")
			}
			if operations := s.operations(); len(operations) != 0 {
				t.Fatalf("AWS was called: %q", operations)
			}
		})
	}
}

func TestBuildImageRefusesABinaryForAnotherArchitecture(t *testing.T) {
	s := newStage(t, true)
	build := testBuild(t, s)
	writeELF(t, build.Binary, elf.EM_X86_64)
	_, err := testAWS().BuildImage(context.Background(), build)
	if err == nil || !strings.Contains(err.Error(), "not for arm64") {
		t.Fatalf("error = %v, want a refusal of an x86-64 binary", err)
	}
}

func TestBuildImageWithoutOpsSaysWhereToGetIt(t *testing.T) {
	s := newStage(t, false)
	_, err := testAWS().BuildImage(context.Background(), testBuild(t, s))
	if err == nil || !strings.Contains(err.Error(), "https://ops.city") {
		t.Fatalf("error = %v, want the place to install ops", err)
	}
}

func TestBuildImageFindsOpsInItsOwnDirectory(t *testing.T) {
	s := newStage(t, false)
	if err := os.MkdirAll(filepath.Join(s.dir, ".ops", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(s.dir, ".ops", "bin", "ops"), fakeOps, 0o755)
	s.opsMakesTheImage()
	if _, err := testAWS().BuildImage(context.Background(), testBuild(t, s)); err != nil {
		t.Fatal(err)
	}
	s.read("ops.args")
}

func TestBuildImageReportsTheFailureOfOps(t *testing.T) {
	s := newStage(t, true)
	write(t, filepath.Join(s.dir, "ops.fail"), "failed creating image: AccessDenied", 0o644)
	_, err := testAWS().BuildImage(context.Background(), testBuild(t, s))
	if err == nil {
		t.Fatal("the build did not fail")
	}
	for _, part := range []string{"ops image create clanker-prod-v0-3-0", "AccessDenied",
		"clanker_env=prod"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %v, want %q in it", err, part)
		}
	}
	if operations := s.operations(); !slices.Equal(operations,
		[]string{"ec2 DescribeImages"}) {
		t.Fatalf("calls = %q, want only the look-up before ops", operations)
	}
}

func TestBuildImageFailsWhenOpsLeftNoImage(t *testing.T) {
	s := newStage(t, true)
	// ops 0.1.47 ends with the status 0 after some errors.
	write(t, filepath.Join(s.dir, "ops.says"), "Error: failed converting configuration file",
		0o644)
	_, err := testAWS().BuildImage(context.Background(), testBuild(t, s))
	if err == nil {
		t.Fatal("the build did not fail")
	}
	for _, part := range []string{"0 images in us-west-2 have the tag Name=clanker-prod-v0-3-0",
		"failed converting configuration file"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %v, want %q in it", err, part)
		}
	}
}

func TestBuildImageRefusesAReleaseWhoseImageExists(t *testing.T) {
	s := newStage(t, true)
	s.hold(madeImage("clanker-prod-v0-3-0"))
	_, err := testAWS().BuildImage(context.Background(), testBuild(t, s))
	if err == nil || !strings.Contains(err.Error(), "clanker-prod-v0-3-0 exists already as "+
		testImageID) {
		t.Fatalf("error = %v, want a refusal of the existing image", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "ops.args")); err == nil {
		t.Fatal("ops ran")
	}
}

func TestBuildImageReturnsTheImageWhenTheTagFails(t *testing.T) {
	s := newStage(t, true)
	s.opsMakesTheImage()
	s.account.Fail("ec2 CreateTags", awstest.Error{Code: "UnauthorizedOperation",
		Message: "You are not authorized to perform this operation."})
	image, err := testAWS().BuildImage(context.Background(), testBuild(t, s))
	if err == nil || !strings.Contains(err.Error(), "UnauthorizedOperation") ||
		!strings.Contains(err.Error(), "tag the image "+testImageID) {
		t.Fatalf("error = %v, want the refused tag", err)
	}
	if image.ID != testImageID || image.SnapshotID != testSnapshotID {
		t.Fatalf("image = %+v, want the image that ops made, for the record", image)
	}
}

func recorded() Image {
	return Image{Name: "clanker-prod-v0-3-0", ID: testImageID, SnapshotID: testSnapshotID}
}

func TestRemoveImageDeregistersTheImageAndThenDeletesItsSnapshot(t *testing.T) {
	s := newStage(t, false)
	s.hold(madeImage("clanker-prod-v0-3-0"))
	if err := testAWS().RemoveImage(context.Background(), recorded()); err != nil {
		t.Fatal(err)
	}
	want := []string{"ec2 DescribeImages", "ec2 DeregisterImage", "ec2 DeleteSnapshot"}
	if operations := s.operations(); !slices.Equal(operations, want) {
		t.Fatalf("calls = %q, want %q", operations, want)
	}
	if images, snapshots := s.held(); len(images)+len(snapshots) != 0 {
		t.Fatalf("the account holds %v and %v", images, snapshots)
	}
}

func TestRemoveImageFinishesARemovalThatStoppedHalfway(t *testing.T) {
	s := newStage(t, false)
	_, snapshots := madeImage("clanker-prod-v0-3-0")
	s.hold(nil, snapshots)
	if err := testAWS().RemoveImage(context.Background(), recorded()); err != nil {
		t.Fatal(err)
	}
	want := []string{"ec2 DescribeImages", "ec2 DeleteSnapshot"}
	if operations := s.operations(); !slices.Equal(operations, want) {
		t.Fatalf("calls = %q, want %q", operations, want)
	}
	if _, snapshots := s.held(); len(snapshots) != 0 {
		t.Fatalf("the account holds %v", snapshots)
	}
}

func TestRemoveImageWithNothingLeftChangesNothing(t *testing.T) {
	s := newStage(t, false)
	if err := testAWS().RemoveImage(context.Background(), recorded()); err != nil {
		t.Fatal(err)
	}
	want := []string{"ec2 DescribeImages", "ec2 DeleteSnapshot"}
	if operations := s.operations(); !slices.Equal(operations, want) {
		t.Fatalf("calls = %q, want %q", operations, want)
	}
}

func TestRemoveImageRefusesAnImageWithAnotherName(t *testing.T) {
	s := newStage(t, false)
	s.hold(madeImage("someone-else"))
	err := testAWS().RemoveImage(context.Background(), recorded())
	if err == nil || !strings.Contains(err.Error(), "nothing was removed") {
		t.Fatalf("error = %v, want a refusal", err)
	}
	if operations := s.operations(); !slices.Equal(operations, []string{"ec2 DescribeImages"}) {
		t.Fatalf("calls = %q, want only the look-up", operations)
	}
	if images, snapshots := s.held(); len(images) != 1 || len(snapshots) != 1 {
		t.Fatalf("the account holds %v and %v, want the image and its snapshot", images,
			snapshots)
	}
}

func TestRemoveImageRefusesARecordThatIsNotValid(t *testing.T) {
	s := newStage(t, false)
	image := recorded()
	image.SnapshotID = "snap-1; rm"
	err := testAWS().RemoveImage(context.Background(), image)
	if err == nil || !strings.Contains(err.Error(), "record of the image is not valid") {
		t.Fatalf("error = %v, want a refusal of the record", err)
	}
	if operations := s.operations(); len(operations) != 0 {
		t.Fatalf("AWS was called: %q", operations)
	}
}

func TestRemoveImageReportsAFailedCallWithItsContext(t *testing.T) {
	s := newStage(t, false)
	s.hold(madeImage("clanker-prod-v0-3-0"))
	s.account.Fail("ec2 DeleteSnapshot", awstest.Error{Code: "InvalidSnapshot.InUse",
		Message: "The snapshot " + testSnapshotID + " is currently in use by " + testImageID})
	err := testAWS().RemoveImage(context.Background(), recorded())
	if err == nil || !strings.Contains(err.Error(), "delete the snapshot "+testSnapshotID) ||
		!strings.Contains(err.Error(), "InvalidSnapshot.InUse") {
		t.Fatalf("error = %v, want the failed deletion with its snapshot", err)
	}
}

func TestRemoveImageNeedsASignInWhenTheCredentialsEnded(t *testing.T) {
	for _, operation := range []string{"ec2 DescribeImages", "ec2 DeregisterImage",
		"ec2 DeleteSnapshot"} {
		t.Run(operation, func(t *testing.T) {
			s := newStage(t, false)
			s.hold(madeImage("clanker-prod-v0-3-0"))
			s.account.Fail(operation, awstest.Error{Code: "ExpiredToken",
				Message: "The security token included in the request is expired"})
			err := testAWS().RemoveImage(context.Background(), recorded())
			if !errors.Is(err, ErrNeedsLogin) {
				t.Fatalf("error = %v, want ErrNeedsLogin", err)
			}
		})
	}
}
