package setup

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// coreFlavor is the instance type of the core on AWS. ops takes the architecture of the
// machine image and the UEFI boot from it. parameterPathEnv names the setting with the path
// of the settings in Parameter Store, which cmd/clanker reads. coreExitDelay is how long a
// core whose start failed waits before it stops: Nanos then powers the instance off, and
// a stopped instance has an empty console. Two minutes covers the looks of the watch of
// phase 2 every fastEvery for fastFor, and at least one look every watchEvery after them.
// instanceSettings makes the core read the name of the environment, the region and
// parameterPathEnv from the user data of its instance, which the home stack writes: the
// image holds no setting of one installation, so one image of a release fits every account.
const (
	coreFlavor       = "t4g.small"
	coreAddr         = "0.0.0.0:7070"
	coreExitDelay    = "--exit-delay=2m"
	parameterPathEnv = "CLANKER_PARAMETER_PATH"
	instanceSettings = "--instance-settings"
)

var (
	releasePattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	nanosVersionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	bucketPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	imageIDPattern      = regexp.MustCompile(`^ami-[0-9a-f]{8,17}$`)
	snapshotIDPattern   = regexp.MustCompile(`^snap-[0-9a-f]{8,17}$`)
)

// parameterPath is the path in Parameter Store below which the core on AWS finds its
// settings.
func parameterPath(env string) string {
	return "/src/" + env
}

// ImageBuild is what the build of the machine image of the core on AWS needs.
type ImageBuild struct {
	// Binary is the linux/arm64 binary of `make release`, which carries its source files.
	Binary string
	// Release is the version of the binary. The image is named clanker-<env>-<release>.
	Release string
	// Nanos is the version of the Nanos release whose kernel the image boots, for example
	// 0.1.55. ops gets it as --nanos-version; the image never has the nightly kernel. The
	// arm64 kernel of 0.1.56 did not boot on an Apple CPU under HVF, because its early boot
	// uses DC ZVA while the MMU is off (see ops/run-local.sh).
	Nanos string
	// Zone is an availability zone of the region.
	Zone string
	// Bucket is a bucket name. ops 0.1.47 refuses a configuration without one, but it
	// writes the snapshot with the EBS direct API and does not use the bucket.
	Bucket string
	// Dir is the directory that receives the configuration of ops.
	Dir string
}

// Image is a machine image of the core with its snapshot. The installer records it, so
// that the removal finds both.
type Image struct {
	// Name is the value of the tag Name. ops adds a time to it for the name of the image.
	Name       string `json:"name"`
	ID         string `json:"id"`
	SnapshotID string `json:"snapshot_id"`
}

// opsTag, opsCloudConfig and opsConfig are the part of the configuration file of ops 0.1.47
// that the build writes. ops refuses a field that it does not know.
type opsTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type opsCloudConfig struct {
	Zone       string   `json:"Zone"`
	Flavor     string   `json:"Flavor"`
	BucketName string   `json:"BucketName"`
	ImageName  string   `json:"ImageName"`
	Tags       []opsTag `json:"Tags"`
}

type opsConfig struct {
	CloudConfig *opsCloudConfig `json:"CloudConfig,omitempty"`
	Args        []string        `json:"Args"`
	NameServers []string        `json:"NameServers"`
	// Uefi gives the image the UEFI boot of Graviton. `ops image create -t aws` sets it for
	// an arm64 flavor; `ops build` of a release needs it in the file.
	Uefi bool `json:"Uefi"`
}

// amazonDNS is the address of the Amazon DNS server that every instance in a VPC reaches.
// Without a name server in its configuration, ops gives the image 8.8.8.8, which a network
// ACL that admits only HTTPS out of the VPC blocks. Network ACLs do not filter this address.
// gceDNS is the address of the metadata server of Compute Engine, which also answers DNS
// for each instance, also one without an external address.
const (
	amazonDNS = "169.254.169.253"
	gceDNS    = "169.254.169.254"
)

// imageName is the value of the tag Name of the machine image of a release. ops cuts an
// image name at its first dot, so the dots of the release become hyphens.
func (a AWS) imageName(release string) string {
	return "clanker-" + a.Env + "-" + strings.ReplaceAll(release, ".", "-")
}

// imageConfig is the configuration of the disk image of the core on AWS: the same for a
// release and for a build from a checkout, and the same in every account. It has no Env:
// the core reads the settings of its installation from the user data of its instance.
func imageConfig() opsConfig {
	return opsConfig{
		Args: []string{"up", "--cloud", "aws", instanceSettings, "--demo=false", "--addr",
			coreAddr, coreExitDelay},
		NameServers: []string{amazonDNS},
		Uefi:        true,
	}
}

// gcpImageConfig is the configuration of the disk image of the core on Google Cloud. An
// Arm instance of Compute Engine boots with UEFI; an x86-64 one boots the image the way ops
// makes it for Compute Engine, without UEFI. The core reads no setting yet: it reports what
// it finds and stands by.
func gcpImageConfig(arch string) opsConfig {
	return opsConfig{
		Args: []string{"up", "--cloud", "gcp", "--demo=false", "--addr", coreAddr,
			coreExitDelay},
		NameServers: []string{gceDNS},
		Uefi:        arch == "arm64",
	}
}

// ReleaseImageConfig returns the configuration file of ops for the disk image of the core of
// a release on a cloud, aws or gcp, for the architecture arm64 or amd64, which
// scripts/release/coreimage gives `ops build`. Only gcp has an amd64 image.
func ReleaseImageConfig(cloud, arch string) ([]byte, error) {
	var config opsConfig
	switch {
	case arch != "arm64" && arch != "amd64":
		return nil, fmt.Errorf("the architecture %q is not arm64 or amd64", arch)
	case cloud == "aws" && arch == "arm64":
		config = imageConfig()
	case cloud == "gcp":
		config = gcpImageConfig(arch)
	case cloud == "aws":
		return nil, errors.New("the disk image of the core on aws is for arm64 only")
	default:
		return nil, fmt.Errorf("a release has no disk image of the core for the cloud %q: use "+
			"aws or gcp", cloud)
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode the configuration of ops: %w", err)
	}
	return append(data, '\n'), nil
}

// opsConfig returns the configuration of ops for an image that ops uploads into the account:
// imageConfig with the zone, the flavor and the name of the image. ops puts the tags on the
// snapshot and on the image when it makes them, so a build that stops after the snapshot
// leaves one that carries the tag of the environment.
func (a AWS) opsConfig(build ImageBuild) opsConfig {
	config := imageConfig()
	config.CloudConfig = &opsCloudConfig{Zone: build.Zone, Flavor: coreFlavor,
		BucketName: build.Bucket, ImageName: a.imageName(build.Release),
		Tags: []opsTag{{Key: planTagKey, Value: a.Env}}}
	return config
}

func (a AWS) validateBuild(build ImageBuild) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if !releasePattern.MatchString(build.Release) {
		return fmt.Errorf("the release %q is not valid: use letters, digits, '.', '_' and "+
			"'-', for example v0.3.0", build.Release)
	}
	if !nanosVersionPattern.MatchString(build.Nanos) {
		return fmt.Errorf("the Nanos version %q is not valid: use the version of a release, "+
			"for example 0.1.55", build.Nanos)
	}
	zone := regexp.MustCompile(`^` + regexp.QuoteMeta(a.Region) + `[a-z]$`)
	if !zone.MatchString(build.Zone) {
		return fmt.Errorf("the zone %q is not an availability zone of %s: use a name such "+
			"as %sa", build.Zone, a.Region, a.Region)
	}
	if !bucketPattern.MatchString(build.Bucket) {
		return fmt.Errorf("the bucket name %q is not valid: use 3 to 63 lowercase letters, "+
			"digits, '.' or '-'", build.Bucket)
	}
	if build.Dir == "" {
		return errors.New("the directory for the configuration of ops is not set")
	}
	return CheckBinary(build.Binary, "arm64")
}

// CheckBinary fails unless the file is a 64-bit ELF program for arch, arm64 or amd64, the
// architecture of the instance type.
func CheckBinary(path, arch string) error {
	machine, ok := map[string]elf.Machine{"arm64": elf.EM_AARCH64, "amd64": elf.EM_X86_64}[arch]
	if !ok {
		return fmt.Errorf("the architecture %q is not arm64 or amd64", arch)
	}
	file, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("read the binary %s: %w. Build it with `make release` and give "+
			"dist/clanker-linux-%s", path, err, arch)
	}
	defer file.Close()
	if file.Class != elf.ELFCLASS64 || file.Machine != machine {
		return fmt.Errorf("the binary %s is for %s, not for %s: give dist/clanker-linux-%s",
			path, file.Machine, arch, arch)
	}
	return nil
}

// findOps returns the path of the ops program: the one in PATH, else the one that the
// installer of ops puts in ~/.ops/bin.
func findOps() (string, error) {
	if path, err := LookPath("ops"); err == nil {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err == nil {
		path := filepath.Join(home, ".ops", "bin", "ops")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", errors.New("ops is not in PATH or in ~/.ops/bin: install it from https://ops.city")
}

// BuildImage builds the machine image of the core with ops, from the release kernel of
// Nanos, tags the image and its snapshot with the environment and returns both. It refuses
// a release whose image exists already. When only the tag fails, the returned Image names
// what ops made, so that the caller can record it for the removal.
func (a AWS) BuildImage(ctx context.Context, build ImageBuild) (Image, error) {
	if err := a.validateBuild(build); err != nil {
		return Image{}, err
	}
	program, err := findOps()
	if err != nil {
		return Image{}, err
	}
	name := a.imageName(build.Release)
	existing, err := a.imagesNamed(ctx, name)
	if err != nil {
		return Image{}, err
	}
	if len(existing) > 0 {
		return Image{}, fmt.Errorf("the image %s exists already as %s: remove it, or build "+
			"another release", name, existing[0].ID)
	}
	output, err := a.runOps(ctx, program, build)
	if err != nil {
		return Image{}, err
	}
	image, err := a.findImage(ctx, name)
	if err != nil {
		// ops 0.1.47 can end with the status 0 after an error, so its output says why.
		return Image{}, fmt.Errorf("%w. The output of ops ends with: %s", err, output)
	}
	if err := a.tagImage(ctx, image); err != nil {
		return image, fmt.Errorf("tag the image %s and the snapshot %s: %w", image.ID,
			image.SnapshotID, err)
	}
	return image, nil
}

// tagImage gives an image and its snapshot the tag of the environment.
func (a AWS) tagImage(ctx context.Context, image Image) error {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return err
	}
	_, err = client.CreateTags(ctx, &ec2.CreateTagsInput{
		Resources: []string{image.ID, image.SnapshotID},
		Tags:      ec2Tags(map[string]string{planTagKey: a.Env})})
	return a.sdkFailure(err)
}

// runOps writes the configuration of ops into the directory of the build and runs ops
// image create with it. It returns the end of the output of ops. ops 0.1.47 ignores the
// ImageName of the configuration and names the image after the program, so the flag -i
// gives the name.
func (a AWS) runOps(ctx context.Context, program string, build ImageBuild) (string, error) {
	name := a.imageName(build.Release)
	config, err := json.MarshalIndent(a.opsConfig(build), "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode the configuration of ops: %w", err)
	}
	configPath := filepath.Join(build.Dir, name+".ops.json")
	if err := os.WriteFile(configPath, append(config, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("write the configuration of ops: %w", err)
	}
	args := []string{"image", "create", build.Binary, "-t", "aws", "-c", configPath,
		"-i", name, "--arch", "arm64", "--nanos-version", build.Nanos}
	env, err := a.environment(ctx, os.Environ())
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = env
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ops image create %s: %w: %s. A snapshot or an image can "+
			"remain: look for the tag %s=%s", name, err, lastPart(output.String()), planTagKey,
			a.Env)
	}
	return lastPart(output.String()), nil
}

// imagesNamed returns the images of the account in the region with the tag Name and the tag
// of the environment: made by ops, or by the installer from the disk image of a release.
func (a AWS) imagesNamed(ctx context.Context, name string) ([]Image, error) {
	found, err := a.ownImages(ctx, ec2Filter("tag:Name", name),
		ec2Filter("tag:"+planTagKey, a.Env))
	if err != nil {
		return nil, fmt.Errorf("look for the image %s: %w", name, err)
	}
	for index := range found {
		found[index].Name = name
	}
	return found, nil
}

// ownImages returns the images of this account in the region that pass the filters, each
// with its tag Name and the snapshot of its first block device.
func (a AWS) ownImages(ctx context.Context, filters ...ec2types.Filter) ([]Image, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	images := []Image{}
	pages := ec2.NewDescribeImagesPaginator(client, &ec2.DescribeImagesInput{
		Owners: []string{"self"}, Filters: filters})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, image := range page.Images {
			one := Image{ID: aws.ToString(image.ImageId), Name: tagsOf(image.Tags)["Name"]}
			if len(image.BlockDeviceMappings) > 0 && image.BlockDeviceMappings[0].Ebs != nil {
				one.SnapshotID = aws.ToString(image.BlockDeviceMappings[0].Ebs.SnapshotId)
			}
			images = append(images, one)
		}
	}
	return images, nil
}

// rootVolumeType returns the volume type of the first block device of an image, as the
// mapping of the image names it. A launch from the image gets that type unless the launch
// template names another one.
func (a AWS) rootVolumeType(ctx context.Context, id string) (ec2types.VolumeType, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return "", err
	}
	out, err := client.DescribeImages(ctx, &ec2.DescribeImagesInput{
		Owners: []string{"self"}, ImageIds: []string{id}})
	if err != nil {
		return "", a.sdkFailure(fmt.Errorf("look at the image %s: %w", id, err))
	}
	if len(out.Images) != 1 || len(out.Images[0].BlockDeviceMappings) == 0 ||
		out.Images[0].BlockDeviceMappings[0].Ebs == nil {
		return "", fmt.Errorf("the image %s has no root volume in its mapping", id)
	}
	return out.Images[0].BlockDeviceMappings[0].Ebs.VolumeType, nil
}

// findImage returns the image that ops made with the tag Name and its snapshot.
func (a AWS) findImage(ctx context.Context, name string) (Image, error) {
	images, err := a.imagesNamed(ctx, name)
	if err != nil {
		return Image{}, err
	}
	if len(images) != 1 {
		return Image{}, fmt.Errorf("ops finished, but %d images in %s have the tag Name=%s, "+
			"not one", len(images), a.Region, name)
	}
	image := images[0]
	if !imageIDPattern.MatchString(image.ID) || !snapshotIDPattern.MatchString(image.SnapshotID) {
		return Image{}, fmt.Errorf("the image %s has the ID %q and the snapshot %q, which "+
			"are not valid", name, image.ID, image.SnapshotID)
	}
	return image, nil
}

// RemoveImage deregisters the image and then deletes its snapshot. A part that is gone
// already is skipped, so a removal that stopped halfway can run again. It refuses an image
// whose tag Name is not the recorded one.
func (a AWS) RemoveImage(ctx context.Context, image Image) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if !imageIDPattern.MatchString(image.ID) || !snapshotIDPattern.MatchString(image.SnapshotID) {
		return fmt.Errorf("the record of the image is not valid: image %q, snapshot %q",
			image.ID, image.SnapshotID)
	}
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return err
	}
	if err := a.deregisterImage(ctx, client, image); err != nil {
		return err
	}
	snapshots := imageImport{ec2: client, fail: a.sdkFailure}
	refusal, err := snapshots.deleteSnapshot(ctx, image.SnapshotID)
	if err != nil {
		return fmt.Errorf("remove the image %s: %w", image.ID, err)
	}
	if refusal != "" {
		return fmt.Errorf("delete the snapshot %s of the image %s: %s", image.SnapshotID,
			image.ID, refusal)
	}
	return nil
}

// deregisterImage deregisters the image of a record when it exists. It refuses an image
// whose tag Name is not the recorded one.
func (a AWS) deregisterImage(ctx context.Context, client *ec2.Client, image Image) error {
	images, err := a.ownImages(ctx, ec2Filter("image-id", image.ID))
	if err != nil {
		return fmt.Errorf("look for the image %s: %w", image.ID, err)
	}
	if len(images) == 0 {
		return nil
	}
	if images[0].Name != image.Name {
		return fmt.Errorf("the image %s has the tag Name=%q, not %q: the record does not "+
			"match it, so nothing was removed", image.ID, images[0].Name, image.Name)
	}
	if _, err := client.DeregisterImage(ctx, &ec2.DeregisterImageInput{
		ImageId: aws.String(image.ID)}); err != nil {
		return fmt.Errorf("deregister the image %s: %w", image.ID, a.sdkFailure(err))
	}
	return nil
}
