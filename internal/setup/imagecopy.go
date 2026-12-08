package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// imageCopier copies the images of a release from the registry of the release into a
// repository of the account. It reads the registry of the release without a sign-in, and
// never with the Docker configuration or a credential helper of this machine: the packages
// of a release are public. It writes with the token of the registry of the account.
type imageCopier struct {
	target authn.Authenticator
	agent  string
	log    func(format string, args ...any)
	// platform, such as linux/amd64, is the platform that each image of the copier must
	// run on, or "" for any: an index must list it, and an image must be of it.
	platform string
}

// copy copies an image by its digest to repository:tag and checks that the tag then names
// that digest. A tag that names the digest already is kept. An image index is copied with
// each image that it lists, so the digest stays the same.
func (c imageCopier) copy(ctx context.Context, image release.Image, repository,
	tag string) error {
	source, err := name.NewDigest(image.Reference())
	if err != nil {
		return fmt.Errorf("the image %s of the release is not valid: %w", image.Reference(), err)
	}
	target, err := name.NewTag(repository + ":" + tag)
	if err != nil {
		return fmt.Errorf("the repository %s with the tag %s is not valid: %w", repository,
			tag, err)
	}
	options := []remote.Option{remote.WithContext(ctx), remote.WithAuth(c.target),
		remote.WithUserAgent(c.agent)}
	held, err := heldDigest(target, options)
	if err != nil {
		return err
	}
	if held == image.Digest {
		c.log("%s holds %s of the release.", target, image.Digest)
		return c.checkHeld(target.Context().Digest(held), options)
	}
	c.log("Copying %s to %s.", source, target)
	if err := c.write(ctx, source, target, options); err != nil {
		return err
	}
	if held, err = heldDigest(target, options); err != nil {
		return err
	}
	if held != image.Digest {
		return fmt.Errorf("after the copy, %s names %q and not %s, the digest of the release",
			target, held, image.Digest)
	}
	c.log("%s is %s, the digest of the release.", target, held)
	return nil
}

// write reads the image of the release by its digest and writes it to the target. The
// library checks the digest of each manifest and of each layer that it reads.
func (c imageCopier) write(ctx context.Context, source name.Digest, target name.Tag,
	options []remote.Option) error {
	descriptor, err := remote.Get(source, remote.WithContext(ctx),
		remote.WithAuth(authn.Anonymous), remote.WithUserAgent(c.agent))
	if err != nil {
		return explainSource(source, err)
	}
	if err := c.checkPlatform(source, descriptor); err != nil {
		return err
	}
	if err := writeDescriptor(descriptor, target, options); err != nil {
		return fmt.Errorf("copy %s to %s: %w", source, target, err)
	}
	return nil
}

// writeDescriptor writes the index or the image of a descriptor to the target, an index with
// each image that it lists.
func writeDescriptor(descriptor *remote.Descriptor, target name.Tag,
	options []remote.Option) error {
	switch {
	case descriptor.MediaType.IsIndex():
		index, err := descriptor.ImageIndex()
		if err != nil {
			return fmt.Errorf("read the index: %w", err)
		}
		return remote.WriteIndex(target, index, options...)
	case descriptor.MediaType.IsImage():
		image, err := descriptor.Image()
		if err != nil {
			return fmt.Errorf("read the image: %w", err)
		}
		return remote.Write(target, image, options...)
	}
	return fmt.Errorf("the source has the media type %s, which is not an image or an index",
		descriptor.MediaType)
}

// checkHeld checks the platform of the image that the target holds already.
func (c imageCopier) checkHeld(held name.Digest, options []remote.Option) error {
	if c.platform == "" {
		return nil
	}
	descriptor, err := remote.Get(held, options...)
	if err != nil {
		return fmt.Errorf("read %s: %w", held, err)
	}
	return c.checkPlatform(held, descriptor)
}

// checkPlatform refuses an image that does not run on the platform of the copier: an index
// that does not list it, or an image of another platform.
func (c imageCopier) checkPlatform(ref name.Reference, descriptor *remote.Descriptor) error {
	if c.platform == "" {
		return nil
	}
	want, err := v1.ParsePlatform(c.platform)
	if err != nil {
		return fmt.Errorf("the platform %q is not valid: %w", c.platform, err)
	}
	platforms, err := platformsOf(descriptor)
	if err != nil {
		return fmt.Errorf("read the platforms of %s: %w", ref, err)
	}
	for _, platform := range platforms {
		if platform.Satisfies(*want) {
			return nil
		}
	}
	names := []string{}
	for _, platform := range platforms {
		names = append(names, platform.String())
	}
	return fmt.Errorf("%s is for %s and not for %s, and the installer copies nothing of it",
		ref, cmp.Or(strings.Join(names, " and "), "no platform"), c.platform)
}

// platformsOf returns the platforms that an index lists, or the platform of an image.
func platformsOf(descriptor *remote.Descriptor) ([]v1.Platform, error) {
	switch {
	case descriptor.MediaType.IsIndex():
		return indexPlatforms(descriptor)
	case descriptor.MediaType.IsImage():
		return configPlatform(descriptor)
	}
	return nil, fmt.Errorf("it has the media type %s, which is not an image or an index",
		descriptor.MediaType)
}

// indexPlatforms returns the platforms that an index lists.
func indexPlatforms(descriptor *remote.Descriptor) ([]v1.Platform, error) {
	index, err := descriptor.ImageIndex()
	if err != nil {
		return nil, err
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		return nil, err
	}
	platforms := []v1.Platform{}
	for _, entry := range manifest.Manifests {
		if entry.Platform != nil {
			platforms = append(platforms, *entry.Platform)
		}
	}
	return platforms, nil
}

// configPlatform returns the platform in the configuration of an image, or none.
func configPlatform(descriptor *remote.Descriptor) ([]v1.Platform, error) {
	image, err := descriptor.Image()
	if err != nil {
		return nil, err
	}
	config, err := image.ConfigFile()
	if err != nil {
		return nil, err
	}
	if platform := config.Platform(); platform != nil {
		return []v1.Platform{*platform}, nil
	}
	return nil, nil
}

// heldDigest returns the digest that a tag names in its repository, or "" when the
// repository has no such tag.
func heldDigest(target name.Tag, options []remote.Option) (string, error) {
	descriptor, err := remote.Head(target, options...)
	var refused *transport.Error
	if errors.As(err, &refused) && refused.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", target, err)
	}
	return descriptor.Digest.String(), nil
}

// explainSource says why the registry of the release did not give an image.
func explainSource(source name.Digest, err error) error {
	var refused *transport.Error
	if errors.As(err, &refused) {
		switch refused.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return fmt.Errorf("the registry did not give %s without a sign-in (HTTP %d): "+
				"the package of the image is private, or the image is gone. The packages of "+
				"a release must be public; report it at https://github.com/%s/issues: %w",
				source, refused.StatusCode, release.Repo, err)
		}
	}
	return fmt.Errorf("read the image %s of the release: %w", source, err)
}
