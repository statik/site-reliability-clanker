package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/statik/site-reliability-clanker/internal/bundle"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/release"
)

// maxCoreBytes is the largest binary of the core that a download accepts. The binary of a
// release is about 100 MB.
const maxCoreBytes = 512 << 20

// preflightRelease prepares a run that deploys the release of this binary: the images of
// its manifest and the binary of the core that the manifest pins. Docker, make, git and
// pnpm are not needed.
func (r *installRun) preflightRelease() error {
	if r.Release == nil {
		return errors.New("this program is a development build and brings no release: give " +
			"a checkout of S.R.C. to build the images from (--source DIR, or the option " +
			"\"Build from a checkout of S.R.C. (development)\" of the wizard)")
	}
	if missing := Missing(InstallChecks(false, r.opentofu())); len(missing) > 0 {
		return fmt.Errorf("this machine lacks %s: `clanker setup` shows how to install each",
			strings.Join(missing, ", "))
	}
	files, err := r.files()
	if err != nil {
		return err
	}
	app, err := packOf(files)
	if err != nil {
		return err
	}
	r.manifest, r.release, r.app = r.Release, r.Release.Version, app
	r.vars.Application = app.Name
	r.log("This program is the release %s. The installer copies the runner image and the "+
		"images of the application of %s by their digests from %s.", r.release, r.release,
		registryOf(r.manifest.Runner.Repository))
	return r.checkKernel()
}

// checkKernel says how the run makes the machine image of the core of the release: from
// the disk image of the release with the AWS SDK, or with ops for another kernel.
func (r *installRun) checkKernel() error {
	kernel := r.manifest.CoreImage.Nanos
	if r.in.Nanos == "" || r.in.Nanos == kernel {
		r.log("The installer makes the machine image of the core from %s of the release, "+
			"with Nanos %s, with the AWS SDK.", release.CoreImageAsset, kernel)
		return nil
	}
	if missing := Missing([]Check{opsCheck()}); len(missing) > 0 {
		return fmt.Errorf("the release %s brings its image of the core with Nanos %s, and "+
			"this run chose Nanos %s: that image is made with ops, which this machine lacks. "+
			"Install ops from https://ops.city, or choose Nanos %s", r.release, kernel,
			r.in.Nanos, kernel)
	}
	r.log("The installer makes the machine image of the core with ops and Nanos %s from %s "+
		"of the release, because the release brings Nanos %s.", r.in.Nanos, release.CoreAsset,
		kernel)
	return nil
}

// files returns the files that this binary carries.
func (i *Installer) files() (fs.FS, error) {
	if i.Files != nil {
		return i.Files, nil
	}
	return bundle.FS()
}

// packOf reads the one application pack in the directory apps of the files.
func packOf(files fs.FS) (pack.Pack, error) {
	dir, err := pack.Discover(files, "apps")
	if err != nil {
		return pack.Pack{}, err
	}
	return pack.Load(files, dir)
}

// registryOf names the registry of a repository.
func registryOf(repository string) string {
	host, _, _ := strings.Cut(repository, "/")
	return host
}

// copier returns the copier of the images into the registry of the account, with a token
// of that registry.
func (r *installRun) copier(ctx context.Context) (imageCopier, error) {
	token, err := r.registryToken(ctx)
	if err != nil {
		return imageCopier{}, err
	}
	return imageCopier{target: &authn.Basic{Username: "AWS", Password: token},
		agent: r.userAgent(), log: r.log}, nil
}

func (r *installRun) userAgent() string {
	return "site-reliability-clanker/" + r.Version
}

// copyRunner copies the runner image of the release into the runner repository of the
// stack, with the version as its tag, and records its digest.
func (r *installRun) copyRunner(ctx context.Context) error {
	image := r.manifest.Runner
	copier, err := r.copier(ctx)
	if err != nil {
		return err
	}
	if err := copier.copy(ctx, image, r.record.Outputs.RunnerRepository, r.release); err != nil {
		return err
	}
	r.record.Runner.Release, r.record.Runner.Digest = r.release, image.Digest
	r.record.Runner.From = image.Reference()
	return r.save()
}

// copyApplication copies the images of the application of the release into
// image_registry, each with the tag that the layer of the application names.
func (r *installRun) copyApplication(ctx context.Context) error {
	app := r.app
	if app.Deploy.Build == "" {
		r.log("The pack %s has no build program: its images are in a registry already.",
			app.Name)
		return nil
	}
	images := r.manifest.Applications[app.Name]
	if len(images) == 0 {
		return fmt.Errorf("the release %s brings no images of the application %s", r.release,
			app.Name)
	}
	copier, err := r.copier(ctx)
	if err != nil {
		return err
	}
	repository := r.record.Outputs.ImageRegistry + "/" + app.Name
	for _, image := range images {
		if err := copier.copy(ctx, image, repository, image.Tag); err != nil {
			return err
		}
	}
	r.record.Application = r.release
	return r.save()
}

// releaseCore returns the binary of the core of the release in dir: a file there with the
// SHA-256 of the manifest, or a download of the release asset, which must have it.
func (r *installRun) releaseCore(ctx context.Context, dir string) (string, error) {
	m := r.manifest
	path := filepath.Join(dir, release.CoreAsset+"-"+m.Version)
	if err := m.VerifyFile(release.CoreAsset, path); err == nil {
		r.log("%s is %s of %s, with the SHA-256 of the release.", path, release.CoreAsset,
			m.Version)
		return path, nil
	}
	address := r.downloads() + "/" + url.PathEscape(m.Version) + "/" + release.CoreAsset
	r.log("Downloading %s.", address)
	if err := r.download(ctx, address, path); err != nil {
		return "", err
	}
	if err := m.VerifyFile(release.CoreAsset, path); err != nil {
		if removeErr := os.Remove(path); removeErr != nil {
			return "", errors.Join(err, removeErr)
		}
		return "", fmt.Errorf("%w. The installer removed the file; run the installation "+
			"again to download it again", err)
	}
	r.log("%s has the SHA-256 %s of the release.", release.CoreAsset,
		m.Binaries[release.CoreAsset])
	return path, nil
}

func (r *installRun) downloads() string {
	if r.Downloads != "" {
		return strings.TrimSuffix(r.Downloads, "/")
	}
	return "https://github.com/" + release.Repo + "/releases/download"
}

// download writes the body of an address to path. A download that fails leaves no file.
func (r *installRun) download(ctx context.Context, address, path string) error {
	body, err := r.fetch(ctx, address, 15*time.Minute)
	if err != nil {
		return err
	}
	defer body.Close()
	if err := writeCapped(body, path); err != nil {
		return fmt.Errorf("download %s: %w", address, err)
	}
	return nil
}

// openAsset starts the download of an asset of the release.
func (r *installRun) openAsset(ctx context.Context, asset string) (io.ReadCloser, error) {
	address := r.downloads() + "/" + url.PathEscape(r.manifest.Version) + "/" + asset
	r.log("Downloading %s.", address)
	return r.fetch(ctx, address, assetTimeout)
}

// fetch starts a GET of an address with the User-Agent of this program and a time limit.
// The answer must be 200.
func (r *installRun) fetch(ctx context.Context, address string, limit time.Duration) (
	io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", r.userAgent())
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: limit}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", address, err)
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("download %s: HTTP %d", address, response.StatusCode)
	}
	return response.Body, nil
}

// writeCapped writes at most maxCoreBytes of a body to path, through a partial file that
// a failure removes.
func writeCapped(body io.Reader, path string) (err error) {
	partial := path + ".part"
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", partial, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(partial))
		}
	}()
	written, err := io.Copy(file, io.LimitReader(body, maxCoreBytes+1))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil && written > maxCoreBytes {
		err = fmt.Errorf("it is larger than %d bytes", maxCoreBytes)
	}
	if err != nil {
		return err
	}
	return os.Rename(partial, path)
}
