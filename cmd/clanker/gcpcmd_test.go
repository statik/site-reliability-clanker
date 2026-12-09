package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcpauth/gcpauthtest"
	"github.com/statik/site-reliability-clanker/internal/gcpimage"
	"github.com/statik/site-reliability-clanker/internal/release"
)

// recordingImporter records the import that the command asks for.
type recordingImporter struct {
	asset  gcpimage.Asset
	target gcpimage.Target
	err    error
}

func (r *recordingImporter) Import(_ context.Context, asset gcpimage.Asset,
	target gcpimage.Target) (gcpimage.Image, error) {
	r.asset, r.target = asset, target
	if r.err != nil {
		return gcpimage.Image{}, r.err
	}
	return gcpimage.Image{Name: target.Image, ID: 42, SelfLink: "https://compute/images/" +
		target.Image}, nil
}

func imageInfo(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gcp.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const testImageInfo = `{"sha256": "` + testSum + `", "size": 41, ` +
	`"disk_size": 1073741824, "nanos": "0.1.55"}`

const testSum = "5ee9fe8a1fa8b5d8d2fb4d0d3c2d0e6f1d6c4d7ab6d1e0a7e1e5c3b9b0a4f2e1"

func importArgs(info string) []string {
	return []string{"import-image", "--project", "fixture-project", "--bucket", "b",
		"--image", "clanker-check", "--env", "test", "--asset", "disk.tar.gz", "--info", info}
}

func TestGCPImportImageImportsTheAssetOfTheDescription(t *testing.T) {
	importer := &recordingImporter{}
	var out bytes.Buffer
	err := runGCPImport(context.Background(), importArgs(imageInfo(t, testImageInfo)), &out,
		func(context.Context) (imageImporter, error) { return importer, nil })
	if err != nil {
		t.Fatal(err)
	}
	want := gcpimage.Asset{Path: "disk.tar.gz", Want: release.CoreImage{SHA256: testSum,
		Size: 41, DiskSize: release.GCPDiskUnit, Nanos: "0.1.55"}}
	if importer.asset != want {
		t.Errorf("asset = %+v, want %+v", importer.asset, want)
	}
	wantTarget := gcpimage.Target{Project: "fixture-project", Bucket: "b",
		Image: "clanker-check", Labels: map[string]string{"clanker_env": "test"},
		Arch: "arm64", NIC: "gvnic"}
	if !reflect.DeepEqual(importer.target, wantTarget) {
		t.Errorf("target = %+v, want %+v", importer.target, wantTarget)
	}
	if !strings.Contains(out.String(), "The image clanker-check (42) is ready") {
		t.Errorf("output = %q", out.String())
	}
}

func TestGCPImportImageTakesTheArchitectureAndTheDriverOfTheFallback(t *testing.T) {
	importer := &recordingImporter{}
	args := append(importArgs(imageInfo(t, testImageInfo)), "--arch", "amd64", "--nic", "virtio")
	err := runGCPImport(context.Background(), args, &bytes.Buffer{},
		func(context.Context) (imageImporter, error) { return importer, nil })
	if err != nil {
		t.Fatal(err)
	}
	if importer.target.Arch != "amd64" || importer.target.NIC != "virtio" {
		t.Errorf("target = %+v, want amd64 and virtio", importer.target)
	}
}

func TestGCPImportImageRefusesMissingOrWrongInputsBeforeItSignsIn(t *testing.T) {
	good := imageInfo(t, testImageInfo)
	cases := map[string]struct {
		args []string
		want string
	}{
		"no command":      {nil, "usage: clanker gcp import-image"},
		"another command": {[]string{"login"}, "usage: clanker gcp import-image"},
		"no project":      {importArgs(good)[:1], "usage: clanker gcp import-image"},
		"capital env":     {append(importArgs(good), "--env", "Test"), "not 3 to 24"},
		"no info file": {importArgs(filepath.Join(t.TempDir(), "gone")),
			"read the description"},
		"unknown field":    {importArgs(imageInfo(t, `{"sha": "x"}`)), "unknown field"},
		"an extra operand": {append(importArgs(good), "extra"), "usage: clanker gcp"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := runGCPImport(context.Background(), c.args, &bytes.Buffer{},
				func(context.Context) (imageImporter, error) {
					t.Fatal("the command signed in before it checked its inputs")
					return nil, nil
				})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestGCPImportImageReturnsTheErrorOfTheSignInAndOfTheImport(t *testing.T) {
	info := imageInfo(t, testImageInfo)
	err := runGCPImport(context.Background(), importArgs(info), &bytes.Buffer{},
		func(context.Context) (imageImporter, error) { return nil, errors.New("no credentials") })
	if err == nil || err.Error() != "no credentials" {
		t.Errorf("error = %v", err)
	}
	failing := &recordingImporter{err: errors.New("the operation failed")}
	err = runGCPImport(context.Background(), importArgs(info), &bytes.Buffer{},
		func(context.Context) (imageImporter, error) { return failing, nil })
	if err == nil || err.Error() != "the operation failed" {
		t.Errorf("error = %v", err)
	}
}

// tokenOf returns the access token of the credentials that gcpTokens chooses.
func tokenOf(ctx context.Context, t *testing.T, getenv func(string) string,
	home string) string {
	t.Helper()
	tokens, err := gcpTokens(ctx, getenv, home)
	if err != nil {
		t.Fatal(err)
	}
	token, err := tokens.Token()
	if err != nil {
		t.Fatal(err)
	}
	return token.AccessToken
}

// The import signs in with the token that a person sets, else with the sign-in of `clanker
// gcp login`, else with the application-default credentials of gcloud.
func TestTheImportChoosesTheTokenOfThePersonThenTheSignInThenGcloud(t *testing.T) {
	command, _, _ := gcpCommandFor(t)
	ctx := context.Background()
	home := os.Getenv("HOME")
	noVariables := func(string) string { return "" }
	_, err := gcpTokens(ctx, noVariables, home)
	if err == nil || !strings.Contains(err.Error(), "no Google credentials") ||
		!strings.Contains(err.Error(), "clanker gcp login") {
		t.Fatalf("without any credentials: %v", err)
	}
	if err := runGCP(ctx, []string{"login"}, command); err != nil {
		t.Fatal(err)
	}
	if token := tokenOf(ctx, t, noVariables, home); !strings.HasPrefix(token,
		gcpauthtest.TokenPrefix) {
		t.Errorf("with a sign-in the import used %q", token)
	}
	set := func(name string) string {
		if name == gcpimage.AccessTokenEnv {
			return "from-the-person"
		}
		return ""
	}
	if token := tokenOf(ctx, t, set, home); token != "from-the-person" {
		t.Errorf("with GOOGLE_OAUTH_ACCESS_TOKEN the import used %q", token)
	}
}
