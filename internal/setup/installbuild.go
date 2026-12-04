package setup

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/release"
)

// The architecture of the core, the runners and the nodes on AWS.
const imagePlatform = "linux/arm64"

// checkout is a checkout of this repository, for development: the installer builds the
// runner image, the core and the application images from it instead of deploying the
// release of this binary.
type checkout struct{ dir string }

func openCheckout(dir string) (checkout, error) {
	if dir == "" {
		return checkout{}, errors.New("give a checkout of S.R.C. (--source DIR, or the " +
			"field of the wizard): the runner image, the core and the application images " +
			"are built from it")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return checkout{}, fmt.Errorf("resolve the checkout %s: %w", dir, err)
	}
	for _, name := range []string{"Makefile", "go.mod", "build/runner/Dockerfile", "apps"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			return checkout{}, fmt.Errorf("%s is not a checkout of S.R.C.: it has no %s. "+
				"Give a checkout (--source DIR, or the field of the wizard)", dir, name)
		}
	}
	return checkout{dir: dir}, nil
}

// pack reads the application pack of the checkout: the one pack in apps, which the core
// that the checkout builds carries.
func (c checkout) pack() (pack.Pack, error) {
	return packOf(os.DirFS(c.dir))
}

// release is the version of the checkout, as `make release` names it.
func (c checkout) release(ctx context.Context, p program) (string, error) {
	version, err := p.output(ctx, c.dir, "git", "describe", "--tags", "--always", "--dirty")
	if err != nil {
		return "", fmt.Errorf("name the release of the checkout %s: %w", c.dir, err)
	}
	if !releasePattern.MatchString(version) {
		return "", fmt.Errorf("the checkout %s has the release %q, which is not a valid name",
			c.dir, version)
	}
	return version, nil
}

func (r *installRun) source() checkout {
	dir, _ := filepath.Abs(r.in.Source)
	return checkout{dir: dir}
}

// repository splits the URL of a repository into the host of the registry and the name.
func repository(url string) (string, string) {
	host, name, _ := strings.Cut(url, "/")
	return host, name
}

// registryToken returns a token of the registry of the account, for the user AWS: ECR
// gives "AWS:" and the token in base64.
func (r *installRun) registryToken(ctx context.Context) (string, error) {
	client, err := sdkClient(ctx, r.aws, "", newECR)
	if err != nil {
		return "", err
	}
	answer, err := client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return "", fmt.Errorf("get a token of the registry: %w", r.aws.sdkFailure(err))
	}
	if len(answer.AuthorizationData) == 0 {
		return "", errors.New("get a token of the registry: ECR gave none")
	}
	decoded, err := base64.StdEncoding.DecodeString(aws.ToString(
		answer.AuthorizationData[0].AuthorizationToken))
	token, isAWS := strings.CutPrefix(string(decoded), "AWS:")
	if err != nil || !isAWS || token == "" {
		return "", errors.New("get a token of the registry: ECR gave a token that is not " +
			"for the user AWS")
	}
	return token, nil
}

// login gives Docker a token of the registry of the account.
func (r *installRun) login(ctx context.Context, host string) error {
	token, err := r.registryToken(ctx)
	if err != nil {
		return err
	}
	return r.program.run(ctx, "", nil, strings.NewReader(token), "docker", "login",
		"--username", "AWS", "--password-stdin", host)
}

// heldDigest returns the digest of an image in a repository, or "" when it has no such
// image. The image is an image ID such as imageTag=v1 or imageDigest=sha256:...
func (r *installRun) heldDigest(ctx context.Context, name, image string) (string, error) {
	client, err := sdkClient(ctx, r.aws, "", newECR)
	if err != nil {
		return "", err
	}
	id := ecrtypes.ImageIdentifier{}
	if digest, found := strings.CutPrefix(image, "imageDigest="); found {
		id.ImageDigest = aws.String(digest)
	} else {
		id.ImageTag = aws.String(strings.TrimPrefix(image, "imageTag="))
	}
	answer, err := client.DescribeImages(ctx, &ecr.DescribeImagesInput{
		RepositoryName: aws.String(name), ImageIds: []ecrtypes.ImageIdentifier{id}})
	switch {
	case apiCode(err) == "ImageNotFoundException":
		return "", nil
	case err != nil:
		return "", r.aws.sdkFailure(err)
	case len(answer.ImageDetails) == 0:
		return "", nil
	}
	return aws.ToString(answer.ImageDetails[0].ImageDigest), nil
}

// countImages counts the images of a repository.
func (r *installRun) countImages(ctx context.Context, name string) (int, error) {
	client, err := sdkClient(ctx, r.aws, "", newECR)
	if err != nil {
		return 0, err
	}
	count := 0
	pages := ecr.NewListImagesPaginator(client, &ecr.ListImagesInput{
		RepositoryName: aws.String(name)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return 0, r.aws.sdkFailure(err)
		}
		count += len(page.ImageIds)
	}
	return count, nil
}

// pushRunner puts the runner image of the release into the repository of the stack: a copy
// of the image of the release, or a build from the checkout.
func (r *installRun) pushRunner(ctx context.Context) error {
	if r.manifest != nil {
		return r.copyRunner(ctx)
	}
	return r.buildRunner(ctx)
}

// buildRunner builds the runner image of the checkout for ARM64, pushes it to the
// repository of the stack and records its digest.
func (r *installRun) buildRunner(ctx context.Context) error {
	url := r.record.Outputs.RunnerRepository
	host, name := repository(url)
	if r.record.Runner.Release == r.release && r.record.Runner.Digest != "" {
		held, err := r.heldDigest(ctx, name, "imageDigest="+r.record.Runner.Digest)
		if err != nil {
			return err
		}
		if held != "" {
			r.log("The repository holds the runner image of %s: %s.", r.release, held)
			return nil
		}
	}
	source := r.source()
	if err := r.program.run(ctx, source.dir, nil, nil, "make", "bundle"); err != nil {
		return err
	}
	tag := url + ":" + r.release
	if err := r.program.run(ctx, source.dir, nil, nil, "docker", "buildx", "build",
		"--platform", imagePlatform, "--build-arg", "VERSION="+r.release, "--file",
		"build/runner/Dockerfile", "--tag", tag, "--load", "."); err != nil {
		return err
	}
	if err := r.login(ctx, host); err != nil {
		return err
	}
	if err := r.program.run(ctx, "", nil, nil, "docker", "push", tag); err != nil {
		return err
	}
	digest, err := r.heldDigest(ctx, name, "imageTag="+r.release)
	if err != nil {
		return err
	}
	if !digestPattern.MatchString(digest) {
		return fmt.Errorf("the repository %s has no image %s after the push", name, r.release)
	}
	r.record.Runner.Release, r.record.Runner.Digest, r.record.Runner.From = r.release, digest, ""
	r.log("The runner image of %s is %s@%s.", r.release, url, digest)
	return r.save()
}

// pushApplication puts the images of the application into image_registry: copies of the
// images of the release, or a build from the checkout. The core on a cloud does not
// publish images.
func (r *installRun) pushApplication(ctx context.Context) error {
	if r.manifest != nil {
		return r.copyApplication(ctx)
	}
	return r.buildApplication(ctx)
}

// buildApplication builds the images of every release of the application for ARM64 with
// the build program of its pack in the checkout, and pushes them to image_registry.
func (r *installRun) buildApplication(ctx context.Context) error {
	source, app := r.source(), r.app
	if app.Deploy.Build == "" {
		r.log("The pack %s has no build program: its images are in a registry already.",
			app.Name)
		return nil
	}
	registry := r.record.Outputs.ImageRegistry
	host, prefix := repository(registry)
	name := prefix + "/" + app.Name
	if r.record.Application == r.release {
		count, err := r.countImages(ctx, name)
		if err != nil {
			return err
		}
		if count > 0 {
			r.log("The repository %s holds the images of the application of %s.", name,
				r.release)
			return nil
		}
	}
	if err := r.login(ctx, host); err != nil {
		return err
	}
	packDir := filepath.Join(source.dir, filepath.FromSlash(app.Dir()))
	build := filepath.Join(packDir, filepath.FromSlash(app.Deploy.Build))
	if err := r.program.run(ctx, packDir, nil, nil, build, "--platform", imagePlatform,
		registry); err != nil {
		return err
	}
	r.record.Application = r.release
	return r.save()
}

// currentImage returns the recorded image of the core for the release and the kernel. For
// a release it must hold the binary of the core that the manifest pins.
func (r *installRun) currentImage() (recordedImage, bool) {
	return recordedImageOf(r.record.Images, r.release, r.in.Nanos, r.coreSum())
}

// coreSum is the SHA-256 of the binary of the core of the release, or "" for a build from
// a checkout, whose binary is known only after the build.
func (r *installRun) coreSum() string {
	if r.manifest == nil {
		return ""
	}
	return r.manifest.Binaries[release.CoreAsset]
}

// buildCore makes the machine image of the core: from the disk image of the release with
// the AWS SDK, or with ops when the run builds from a checkout or chose another kernel than
// the one of the release. It first removes an image of the release that is not the recorded
// one, then the snapshots of uploads that did not finish: a run that stopped after the
// registration of its image left both.
func (r *installRun) buildCore(ctx context.Context) error {
	exists, err := r.currentImageExists(ctx)
	if err != nil {
		return err
	}
	if !exists {
		if err := r.removeImageOfRelease(ctx); err != nil {
			return err
		}
	}
	if err := r.removeUnfinishedSnapshots(ctx); err != nil || exists {
		return err
	}
	if r.releaseKernel() {
		return r.importCore(ctx)
	}
	return r.opsCore(ctx)
}

// releaseKernel reports whether the run deploys the release of this binary with the kernel
// of its disk image, which needs no ops.
func (r *installRun) releaseKernel() bool {
	return r.manifest != nil && r.in.Nanos == r.manifest.CoreImage.Nanos
}

// opsCore makes the machine image of the core with ops from the binary of the core: the
// asset of the release, or a build in the build of the runner image of the checkout.
func (r *installRun) opsCore(ctx context.Context) error {
	build := r.home.build()
	if err := os.MkdirAll(build, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", build, err)
	}
	binary, err := r.coreBinary(ctx, build)
	if err != nil {
		return err
	}
	sum, err := release.FileSHA256(binary)
	if err != nil {
		return err
	}
	r.log("Making the image with ops and the kernel of Nanos %s. This takes some minutes.",
		r.in.Nanos)
	image, err := r.aws.BuildImage(ctx, ImageBuild{Binary: binary, Release: r.release,
		Nanos: r.in.Nanos, Zone: r.zone, Bucket: "clanker-" + r.in.Env + "-ops", Dir: build})
	if image.ID != "" {
		r.record.Images = append(r.record.Images, recordedImage{Image: image, Release: r.release,
			Nanos: r.in.Nanos, Binary: sum})
		if saveErr := r.save(); saveErr != nil {
			return errors.Join(err, saveErr)
		}
	}
	if err != nil {
		return err
	}
	r.log("The image of the core is %s, with the snapshot %s.", image.ID, image.SnapshotID)
	return nil
}

// currentImageExists reports whether the recorded image of the core for the release and
// the kernel exists in the account.
func (r *installRun) currentImageExists(ctx context.Context) (bool, error) {
	image, found := r.currentImage()
	if !found {
		return false, nil
	}
	held, err := r.aws.imagesNamed(ctx, image.Name)
	if err != nil || len(held) != 1 || held[0].ID != image.ID {
		return false, err
	}
	if r.releaseKernel() {
		if replace, err := r.replaceNotGP3(ctx, image); err != nil || replace {
			return false, err
		}
	}
	r.log("The image %s of %s with Nanos %s exists: %s.", image.Name, r.release, r.in.Nanos,
		image.ID)
	return true, nil
}

// replaceNotGP3 reports whether a recorded image that the installer registered from the disk
// image of a release must be replaced because its root volume is not gp3: an image of an
// older installer, which registered gp2. An image that ops made is not checked: ops gives
// gp2, and the launch template of the core names gp3 for the root volume.
func (r *installRun) replaceNotGP3(ctx context.Context, image recordedImage) (bool, error) {
	volume, err := r.aws.rootVolumeType(ctx, image.ID)
	if err != nil || volume == ec2types.VolumeTypeGp3 {
		return false, err
	}
	r.log("The image %s of %s has a %s root volume, not gp3. It is replaced.", image.ID,
		r.release, volume)
	return true, nil
}

// coreBinary returns the binary of the core in the directory of the build: the asset of
// the release, or the binary of the build of the runner image of the checkout.
func (r *installRun) coreBinary(ctx context.Context, build string) (string, error) {
	if r.manifest != nil {
		return r.releaseCore(ctx, build)
	}
	if err := r.program.run(ctx, r.source().dir, nil, nil, "docker", "buildx", "build",
		"--platform", imagePlatform, "--build-arg", "VERSION="+r.release, "--file",
		"build/runner/Dockerfile", "--target", "core", "--output",
		"type=local,dest="+build, "."); err != nil {
		return "", err
	}
	return filepath.Join(build, "clanker"), nil
}

// removeImageOfRelease removes an image with the name of the release, which the build would
// refuse: one with another kernel, or one of a run that stopped before it was recorded.
func (r *installRun) removeImageOfRelease(ctx context.Context) error {
	name := r.aws.imageName(r.release)
	held, err := r.aws.imagesNamed(ctx, name)
	if err != nil {
		return err
	}
	for _, image := range held {
		r.log("Removing the image %s (%s) of an earlier build, so that the image of Nanos "+
			"%s can take its name.", image.ID, name, r.in.Nanos)
		if err := r.aws.RemoveImage(ctx, image); err != nil {
			return err
		}
	}
	kept := r.record.Images[:0]
	for _, image := range r.record.Images {
		if image.Name != name {
			kept = append(kept, image)
		}
	}
	r.record.Images = kept
	return r.save()
}
