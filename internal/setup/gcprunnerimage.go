package setup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	artifactregistry "google.golang.org/api/artifactregistry/v1"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// gcpRunnerPlatform is the platform of the runner image that Cloud Run runs: "the manifest
// list must include linux/amd64" (https://cloud.google.com/run/docs/container-contract).
const gcpRunnerPlatform = "linux/amd64"

// gcpRunnerImage is the runner image in the repository runner of the image registry of the
// home: its tag, which is the release or dev-<start of the digest>, its digest, and the image
// that the installer copied, by its digest.
type gcpRunnerImage struct {
	Tag    string `json:"tag"`
	Digest string `json:"digest"`
	From   string `json:"from"`
}

// chooseRunner chooses the runner image: the one of the release, or for a development build
// the image of --runner-image, by its digest. The tag of the copy names the release, or the
// digest of a development build.
func (r *gcpRun) chooseRunner() error {
	switch {
	case r.Release != nil && r.RunnerImage != "":
		return fmt.Errorf("this program is the release %s and brings its runner image: "+
			"--runner-image is for a development build", r.Release.Version)
	case r.Release != nil:
		r.runner = r.Release.Runner
		r.log("The runner is the image %s of the release %s.", r.runner.Reference(),
			r.Release.Version)
		return nil
	case r.RunnerImage == "":
		return errors.New("this program is a development build and brings no release: give " +
			"the runner image with --runner-image REPOSITORY@sha256:DIGEST, an index with " +
			"linux/amd64 that its registry gives without a sign-in, such as the runner that " +
			"scripts/release/push-images.sh pushes")
	}
	digest, err := name.NewDigest(r.RunnerImage)
	if err != nil {
		return fmt.Errorf("--runner-image %s is not an image by its digest, "+
			"REPOSITORY@sha256:DIGEST: %w", r.RunnerImage, err)
	}
	hex, found := strings.CutPrefix(digest.DigestStr(), "sha256:")
	if !found || !sha256Hex.MatchString(hex) {
		return fmt.Errorf("--runner-image %s has no SHA-256 digest", r.RunnerImage)
	}
	r.runner = release.Image{Repository: digest.Context().Name(), Tag: "dev-" + hex[:12],
		Digest: digest.DigestStr()}
	r.log("The runner is the image %s of a development build.", r.runner.Reference())
	return nil
}

// copyRunner copies the runner image into <image_registry>/runner with the token of the
// sign-in of the person, and records its digest, which phase 2 gives the jobs of the runners.
// The copy keeps each platform of the index, so the digest stays the same, and it refuses an
// image without linux/amd64 before it writes anything. Nothing on this machine runs but this
// program.
func (r *gcpRun) copyRunner(ctx context.Context) error {
	registry := r.record.Outputs.ImageRegistry
	if registry == "" {
		return errors.New("the home stack has no image_registry in its outputs: run the " +
			"installation from its first step")
	}
	token, err := r.Tokens.Token()
	if err != nil {
		return fmt.Errorf("get an access token of the Google Cloud sign-in for Artifact "+
			"Registry: %w", err)
	}
	copier := imageCopier{
		target: &authn.Basic{Username: "oauth2accesstoken", Password: token.AccessToken},
		agent:  "site-reliability-clanker/" + r.asset.release, log: r.log,
		platform: gcpRunnerPlatform}
	if err := copier.copy(ctx, r.runner, registry+"/runner", r.runner.Tag); err != nil {
		return fmt.Errorf("copy the runner image, which Cloud Run runs as %s: %w",
			gcpRunnerPlatform, err)
	}
	r.record.Runner = gcpRunnerImage{Tag: r.runner.Tag, Digest: r.runner.Digest,
		From: r.runner.Reference()}
	r.log("Phase 2 gives the jobs of the runners %s/runner@%s.", registry, r.runner.Digest)
	return r.save()
}

// runnerDeletionTime is how long the removal waits for Artifact Registry to delete the
// runner images.
const runnerDeletionTime = 10 * time.Minute

// deleteRunnerImages deletes the runner images that the installer copied. They are in the
// repository of the home, which the destroy deletes with each image in it; when the
// repository is still there, the removal deletes its package runner, with each tag.
func (r *gcpRun) deleteRunnerImages(ctx context.Context) error {
	service, err := artifactregistry.NewService(ctx, r.options("/artifactregistry/")...)
	if err != nil {
		return fmt.Errorf("make the client of Artifact Registry: %w", err)
	}
	repository := r.location() + "/repositories/" + r.homePrefix()
	_, err = service.Projects.Locations.Repositories.Get(repository).Context(ctx).Do()
	switch {
	case googleStatus(err) == http.StatusNotFound:
		r.log("The runner images went with the repository %s.", repository)
		return nil
	case err != nil:
		return fmt.Errorf("read the repository %s: %w", repository, err)
	}
	operation, err := service.Projects.Locations.Repositories.Packages.Delete(
		repository + "/packages/runner").Context(ctx).Do()
	switch {
	case googleStatus(err) == http.StatusNotFound:
		r.log("The repository %s holds no runner image.", repository)
		return nil
	case err != nil:
		return fmt.Errorf("delete the runner images in %s: %w", repository, err)
	}
	if err := r.awaitRegistry(ctx, service, operation); err != nil {
		return fmt.Errorf("delete the runner images in %s: %w", repository, err)
	}
	r.log("Deleted the runner images in %s.", repository)
	return nil
}

// awaitRegistry waits until an operation of Artifact Registry is done, and returns its
// error.
func (r *gcpRun) awaitRegistry(ctx context.Context, service *artifactregistry.Service,
	operation *artifactregistry.Operation) error {
	var readErr error
	done, err := r.poll(ctx, int(runnerDeletionTime/r.wait())+1, func(int) bool {
		if operation.Done {
			return true
		}
		operation, readErr = service.Projects.Locations.Operations.Get(operation.Name).
			Context(ctx).Do()
		return readErr != nil || operation.Done
	})
	switch {
	case err != nil:
		return err
	case readErr != nil:
		return fmt.Errorf("read the operation: %w", readErr)
	case !done:
		return fmt.Errorf("the operation %s did not end in %s: run the removal again",
			operation.Name, runnerDeletionTime)
	case operation.Error != nil:
		return errors.New(operation.Error.Message)
	}
	return nil
}
