package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpimage"
	"github.com/statik/site-reliability-clanker/internal/release"
)

const gcpImportUsage = "usage: clanker gcp import-image --project ID --bucket NAME " +
	"--image NAME --env NAME --asset FILE --info FILE [--arch arm64|amd64] " +
	"[--nic gvnic|virtio]"

// gcpEnvLabel is the label of a resource of Google Cloud that names its environment, as the
// tag clanker_env does on AWS.
const gcpEnvLabel = "clanker_env"

// imageImporter makes an image of the core on Compute Engine (gcpimage.Importer).
type imageImporter interface {
	Import(ctx context.Context, asset gcpimage.Asset, target gcpimage.Target) (gcpimage.Image,
		error)
}

// runGCPImport is `clanker gcp import-image`: it makes an image of the core on Compute
// Engine from a disk image of scripts/release/coreimage -cloud gcp, without gcloud.
func runGCPImport(ctx context.Context, args []string, out io.Writer,
	newImporter func(context.Context) (imageImporter, error)) error {
	if len(args) == 0 || args[0] != "import-image" {
		return errors.New(gcpImportUsage)
	}
	asset, target, err := parseImageImport(args[1:])
	if err != nil {
		return err
	}
	importer, err := newImporter(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Checking %s, uploading it to gs://%s and making the image %s in the "+
		"project %s. This takes some minutes.\n", asset.Path, target.Bucket, target.Image,
		target.Project)
	image, err := importer.Import(ctx, asset, target)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "The image %s (%d) is ready: %s\n", image.Name, image.ID, image.SelfLink)
	return nil
}

// parseImageImport reads the flags of import-image and the description of the asset that
// scripts/release/coreimage wrote with -info.
func parseImageImport(args []string) (gcpimage.Asset, gcpimage.Target, error) {
	var target gcpimage.Target
	var env, info string
	var asset gcpimage.Asset
	flags := flag.NewFlagSet("clanker gcp import-image", flag.ContinueOnError)
	flags.StringVar(&target.Project, "project", "", "the ID of the Google Cloud project")
	flags.StringVar(&target.Bucket, "bucket", "", "a bucket of the project for the upload")
	flags.StringVar(&target.Image, "image", "", "the name of the new image")
	flags.StringVar(&env, "env", "", "the environment, the value of the label clanker_env")
	flags.StringVar(&asset.Path, "asset", "", "the file "+release.CoreImageGCPAsset)
	flags.StringVar(&target.Arch, "arch", "arm64", "the architecture of the image")
	flags.StringVar(&target.NIC, "nic", "gvnic", "the network driver the image asks for: "+
		"gvnic, or virtio for the x86-64 fallback of the boot check")
	flags.StringVar(&info, "info", "", "the JSON file of scripts/release/coreimage -info")
	if err := flags.Parse(args); err != nil {
		return asset, target, err
	}
	given := []string{target.Project, target.Bucket, target.Image, env, asset.Path, info}
	if slices.Contains(given, "") || flags.NArg() > 0 {
		return asset, target, errors.New(gcpImportUsage)
	}
	if !envNamePattern.MatchString(env) {
		return asset, target, fmt.Errorf("the environment %q is not 3 to 24 lowercase "+
			"letters, digits or hyphens", env)
	}
	target.Labels = map[string]string{gcpEnvLabel: env}
	want, err := readImageInfo(info)
	asset.Want = want
	return asset, target, err
}

// readImageInfo reads the description of a disk image: its SHA-256, its sizes and its kernel.
func readImageInfo(path string) (release.CoreImage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return release.CoreImage{}, fmt.Errorf("read the description of the disk image: %w",
			err)
	}
	var info release.CoreImage
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&info); err != nil {
		return release.CoreImage{}, fmt.Errorf("%s is not the JSON file of "+
			"scripts/release/coreimage -info: %w", path, err)
	}
	return info, nil
}

// newGCPImporter returns the importer with the credentials of this machine (gcpTokens).
func newGCPImporter(ctx context.Context) (imageImporter, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory for the Google credentials: %w", err)
	}
	tokens, err := gcpTokens(ctx, os.Getenv, home)
	if err != nil {
		return nil, err
	}
	return gcpimage.New(ctx, tokens)
}

// gcpTokens chooses the credentials of an import and of a survey: the access token of
// GOOGLE_OAUTH_ACCESS_TOKEN when a person sets it, else the sign-in of `clanker gcp login`,
// else the application-default credentials of gcloud (gcpimage.TokenSource). A sign-in
// whose OAuth client is not on this machine cannot renew, so it gives way to them too.
func gcpTokens(ctx context.Context, getenv func(string) string, home string) (
	oauth2.TokenSource, error) {
	if getenv(gcpimage.AccessTokenEnv) == "" {
		tokens, err := gcpauth.Stored(ctx, home)
		if !errors.Is(err, gcpauth.ErrNotSignedIn) && !errors.Is(err, gcpauth.ErrNoClient) {
			return tokens, err
		}
	}
	tokens, err := gcpimage.TokenSource(ctx, getenv, home)
	if err != nil {
		return nil, fmt.Errorf("%w. Or sign in with `clanker gcp login`", err)
	}
	return tokens, nil
}

// gcpMain runs `clanker gcp`: import-image, or a command of the sign-in (runGCP).
func gcpMain(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "import-image" {
		return runGCPImport(ctx, args, os.Stdout, newGCPImporter)
	}
	google, err := gcpauth.Default()
	if err != nil {
		return err
	}
	return runGCP(ctx, args, gcpCommand{google: google, open: openBrowser, out: os.Stdout})
}
