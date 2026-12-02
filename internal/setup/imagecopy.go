package setup

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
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
		return nil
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
	switch {
	case descriptor.MediaType.IsIndex():
		index, err := descriptor.ImageIndex()
		if err != nil {
			return fmt.Errorf("read the index %s: %w", source, err)
		}
		if err := remote.WriteIndex(target, index, options...); err != nil {
			return fmt.Errorf("copy %s to %s: %w", source, target, err)
		}
	case descriptor.MediaType.IsImage():
		image, err := descriptor.Image()
		if err != nil {
			return fmt.Errorf("read the image %s: %w", source, err)
		}
		if err := remote.Write(target, image, options...); err != nil {
			return fmt.Errorf("copy %s to %s: %w", source, target, err)
		}
	default:
		return fmt.Errorf("%s has the media type %s, which is not an image or an index",
			source, descriptor.MediaType)
	}
	return nil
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
