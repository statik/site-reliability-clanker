package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	storage "google.golang.org/api/storage/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpimage"
	"github.com/statik/site-reliability-clanker/internal/release"
)

// The disk image of the core on Google Cloud is the x86-64 asset of the release, because the
// gVNIC driver of Nanos 0.1.55 brings up no network on Arm instances (nanovms/nanos#2209).
// It asks for virtio-net and boots without UEFI.
const (
	gcpCoreAsset = release.CoreImageGCPAMD64Asset
	gcpCoreArch  = "amd64"
	gcpCoreNIC   = "virtio"
)

// gcpImagesKept is how many images of the core the pruning keeps: the current one and the
// one before it, to go back to.
const gcpImagesKept = 2

// coreAsset is the disk image of the core of a run: of the release of this binary, or a file
// of scripts/release/coreimage for a development build.
type coreAsset struct {
	// release names the release of the image, "dev" for a development build.
	release string
	// path is the file of the asset, or "" for a release, whose asset is downloaded.
	path string
	want release.CoreImage
}

// chooseAsset chooses the disk image of the core: the one of the release, or for a
// development build the file of --core-image with its description in --core-image-info.
func (r *gcpRun) chooseAsset() error {
	given := r.CoreImage != "" || r.CoreImageInfo != ""
	switch {
	case r.Release != nil && given:
		return fmt.Errorf("this program is the release %s and brings its disk image of the "+
			"core: --core-image and --core-image-info are for a development build",
			r.Release.Version)
	case r.Release != nil:
		r.asset = coreAsset{release: r.Release.Version, want: r.Release.CoreImageGCPAMD64}
		r.log("The core is %s of the release %s, with Nanos %s.", gcpCoreAsset,
			r.Release.Version, r.asset.want.Nanos)
		return nil
	case r.CoreImage == "" || r.CoreImageInfo == "":
		return errors.New("this program is a development build and brings no release: give " +
			"the disk image of the core with --core-image FILE and --core-image-info FILE, " +
			"which go run ./scripts/release/coreimage -cloud gcp -arch amd64 writes with " +
			"-out and -info")
	}
	want, err := readCoreImageInfo(r.CoreImageInfo)
	if err != nil {
		return err
	}
	r.asset = coreAsset{release: "dev", path: r.CoreImage, want: want}
	r.log("The core is the disk image %s of a development build, with Nanos %s.",
		r.CoreImage, want.Nanos)
	return nil
}

// readCoreImageInfo reads the description of a disk image that scripts/release/coreimage
// wrote with -info: its SHA-256, its sizes and its kernel.
func readCoreImageInfo(path string) (release.CoreImage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return release.CoreImage{}, fmt.Errorf("read the description of the disk image: %w",
			err)
	}
	var info release.CoreImage
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&info); err != nil || !sha256Hex.MatchString(info.SHA256) {
		return release.CoreImage{}, fmt.Errorf("%s is not the JSON file of "+
			"scripts/release/coreimage -info: %v", path, cmpError(err,
			errors.New("it has no SHA-256")))
	}
	return info, nil
}

// sha256Hex matches a SHA-256 in hex.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// imageName is the name of the image of the core of the asset: the environment, the release
// and the start of the SHA-256 of the asset, so that each asset has its own image.
func (r *gcpRun) imageName() string {
	return fmt.Sprintf("%s-%s-%s", r.homePrefix(), identifierPart(r.asset.release),
		r.asset.want.SHA256[:12])
}

// imagePath is the path of an image of the project, the form of the input core_image.
func (r *gcpRun) imagePath(name string) string {
	return "projects/" + r.vars.Project + "/global/images/" + name
}

// makeImage makes the image of the core from the disk image of the run, unless the image is
// there already. It uploads the asset to the bucket of the home and has Compute Engine make
// the image, with the label of the environment.
func (r *gcpRun) makeImage(ctx context.Context) error {
	name := r.imageName()
	images, err := r.compute(ctx)
	if err != nil {
		return err
	}
	ready, err := r.imageReady(ctx, images, name)
	if err != nil || ready {
		return err
	}
	path, err := r.assetFile(ctx)
	if err != nil {
		return err
	}
	objects, err := storage.NewService(ctx, r.options("/storage/v1/")...)
	if err != nil {
		return fmt.Errorf("make the client of Cloud Storage: %w", err)
	}
	r.log("Uploading %s to gs://%s and making the image %s. This takes some minutes.", path,
		r.record.Outputs.ImageBucket, name)
	image, err := gcpimage.FromClients(images, objects).Import(ctx,
		gcpimage.Asset{Path: path, Want: r.asset.want},
		gcpimage.Target{Project: r.vars.Project, Bucket: r.record.Outputs.ImageBucket,
			Image: name, Labels: map[string]string{planTagKey: r.in.Env}, Arch: gcpCoreArch,
			NIC: gcpCoreNIC})
	if err != nil {
		return err
	}
	r.recordImage(name)
	r.log("The image of the core is %s (%d).", image.Name, image.ID)
	return r.save()
}

// imageReady reports whether the image is there and ready, and records it. An image that
// failed is deleted, so that the import makes it again.
func (r *gcpRun) imageReady(ctx context.Context, images *compute.Service, name string) (bool,
	error) {
	image, err := images.Images.Get(r.vars.Project, name).Context(ctx).Do()
	switch {
	case googleStatus(err) == http.StatusNotFound:
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the image %s: %w", name, err)
	case image.Status == "READY":
		r.recordImage(name)
		r.log("The image %s of this disk image is there already.", name)
		return true, r.save()
	case image.Status == "FAILED":
		r.log("The image %s failed in an earlier run: the installer deletes it and makes it "+
			"again.", name)
		return false, r.deleteImage(ctx, images, name)
	}
	return false, fmt.Errorf("the image %s is %s: an import of an earlier run goes on. Run "+
		"the installation again in some minutes", name, image.Status)
}

// recordImage adds the image of the asset to the record, once.
func (r *gcpRun) recordImage(name string) {
	if slices.ContainsFunc(r.record.Images, func(image gcpImage) bool {
		return image.Name == name
	}) {
		return
	}
	r.record.Images = append(r.record.Images, gcpImage{Name: name, Release: r.asset.release,
		SHA256: r.asset.want.SHA256})
}

// assetFile returns the file of the disk image: the file of a development build, or the
// asset of the release in the directory of the environment, which a run downloads once.
// The importer checks its size and its SHA-256 before it uploads anything.
func (r *gcpRun) assetFile(ctx context.Context) (string, error) {
	if r.asset.path != "" {
		return r.asset.path, nil
	}
	path := filepath.Join(r.home.build(), gcpCoreAsset+"-"+r.asset.release)
	if sum, err := release.FileSHA256(path); err == nil && sum == r.asset.want.SHA256 {
		return path, nil
	}
	if err := os.MkdirAll(r.home.build(), 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", r.home.build(), err)
	}
	address := r.downloads() + "/" + url.PathEscape(r.asset.release) + "/" + gcpCoreAsset
	r.log("Downloading %s.", address)
	if err := r.download(ctx, address, path); err != nil {
		return "", err
	}
	return path, nil
}

func (r *gcpRun) downloads() string {
	if r.Downloads != "" {
		return strings.TrimSuffix(r.Downloads, "/")
	}
	return "https://github.com/" + release.Repo + "/releases/download"
}

// download writes the body of an address to path, through a partial file that a failure
// removes.
func (r *gcpRun) download(ctx context.Context, address, path string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, assetTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "site-reliability-clanker/"+r.asset.release)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("download %s: %w", address, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", address, response.StatusCode)
	}
	partial := path + ".part"
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", partial, err)
	}
	_, err = io.Copy(file, io.LimitReader(response.Body, r.asset.want.Size+1))
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(fmt.Errorf("download %s: %w", address, err), os.Remove(partial))
	}
	return os.Rename(partial, path)
}

// deleteImage deletes an image of the core and waits until it is gone.
func (r *gcpRun) deleteImage(ctx context.Context, images *compute.Service, name string) error {
	op, err := images.Images.Delete(r.vars.Project, name).Context(ctx).Do()
	if googleStatus(err) == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete the image %s: %w", name, err)
	}
	for op.Status != "DONE" {
		if op, err = images.GlobalOperations.Wait(r.vars.Project, op.Name).Context(ctx).
			Do(); err != nil {
			return fmt.Errorf("wait for the deletion of the image %s: %w", name, err)
		}
	}
	if op.Error != nil && len(op.Error.Errors) > 0 {
		return fmt.Errorf("delete the image %s: %s", name, op.Error.Errors[0].Message)
	}
	return nil
}

// googleStatus is the HTTP status of a refusal of Google, or 0.
func googleStatus(err error) int {
	var refusal *googleapi.Error
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return 0
}

// phaseOneArgs are the inputs of phase 1. On an installation it keeps the core: the image
// of the last phase 2 that passed, the runner image of its jobs, and a group that takes a new
// template only when Compute Engine recreates its VM, so that phase 2 replaces the core once.
func (r *gcpRun) phaseOneArgs() []string {
	if r.record.CoreImage == "" {
		return nil
	}
	args := []string{"-var=core_image=" + r.record.CoreImage,
		"-var=core_update_type=OPPORTUNISTIC"}
	if r.record.RunnerDigest != "" {
		args = append(args, "-var=runner_image_digest="+r.record.RunnerDigest)
	}
	return args
}

// phaseTwo applies the home stack with the image of the core and the runner image of its
// jobs, while a watch reads the group and the serial port of each new VM. The step ends when
// the group reports the new core healthy on /livez. The record keeps both images only then,
// so a run after a failed phase 2 returns the group and the jobs to the images that passed.
func (r *gcpRun) phaseTwo(ctx context.Context) error {
	name := r.imageName()
	if !slices.ContainsFunc(r.record.Images, func(image gcpImage) bool {
		return image.Name == name
	}) || r.record.Runner.Digest != r.runner.Digest {
		return errors.New("the image of the core or the runner image is missing: run the " +
			"installation from its first step")
	}
	image := r.imagePath(name)
	watch, err := r.coreWatch(ctx)
	if err != nil {
		return err
	}
	if err := watch.during(ctx, func(ctx context.Context) error {
		return r.stack.guarded(ctx, "phase 2", []string{"-var=core_image=" + image,
			"-var=runner_image_digest=" + r.runner.Digest})
	}); err != nil {
		return err
	}
	r.record.CoreImage, r.record.RunnerDigest = image, r.runner.Digest
	r.record.CheckedImages = append(slices.DeleteFunc(r.record.CheckedImages,
		func(checked string) bool { return checked == name }), name)
	if err := r.save(); err != nil {
		return err
	}
	return r.readOutputs(ctx)
}

// readOutputs reads the outputs of the home stack into the record.
func (r *gcpRun) readOutputs(ctx context.Context) error {
	var outputs GCPHomeOutputs
	if err := r.stack.publicOutputs(ctx, &outputs); err != nil {
		return err
	}
	if outputs.OIDCIssuer == "" || outputs.Certificate == "" || len(outputs.NameServers) == 0 ||
		outputs.ImageBucket == "" {
		return errors.New("the home stack has no oidc_issuer, certificate, name_servers or " +
			"image_bucket in its outputs")
	}
	r.record.Outputs = outputs
	return r.save()
}

// pruneImages deletes the images of the core of the environment except the current one and
// the one before it, after the core of the current one was healthy.
func (r *gcpRun) pruneImages(ctx context.Context) error {
	keep := r.record.CheckedImages[max(0, len(r.record.CheckedImages)-gcpImagesKept):]
	if current := path.Base(r.record.CoreImage); !slices.Contains(keep, current) {
		return fmt.Errorf("the record has no core that passed among %v, so the installer "+
			"deletes no image: run the installation again", keep)
	}
	images, err := r.compute(ctx)
	if err != nil {
		return err
	}
	names, err := r.environmentImages(ctx, images)
	if err != nil {
		return err
	}
	removed := 0
	for _, name := range names {
		if slices.Contains(keep, name) {
			continue
		}
		if err := r.deleteImage(ctx, images, name); err != nil {
			return err
		}
		r.log("Removed the old image %s.", name)
		removed++
	}
	r.record.Images = slices.DeleteFunc(r.record.Images, func(image gcpImage) bool {
		return !slices.Contains(keep, image.Name)
	})
	r.record.CheckedImages = slices.Clone(keep)
	r.log("The images %s stay: the current one and the one before it. %d older ones were "+
		"removed.", strings.Join(keep, " and "), removed)
	return r.save()
}

// environmentImages lists the images of the core of the environment: the label of the
// environment and a name of the home.
func (r *gcpRun) environmentImages(ctx context.Context, images *compute.Service) ([]string,
	error) {
	names := []string{}
	collect := func(page *compute.ImageList) error {
		for _, image := range page.Items {
			if image.Labels[planTagKey] == r.in.Env &&
				strings.HasPrefix(image.Name, r.homePrefix()+"-") {
				names = append(names, image.Name)
			}
		}
		return nil
	}
	filter := "labels." + planTagKey + "=" + r.in.Env
	if err := images.Images.List(r.vars.Project).Filter(filter).Pages(ctx, collect); err != nil {
		return nil, fmt.Errorf("list the images of the environment %s: %w", r.in.Env, err)
	}
	return names, nil
}
