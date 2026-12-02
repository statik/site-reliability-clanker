package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// stage serves a zip with a program tofu for each platform of the app, and returns a pin
// with the SHA-256 of each.
func stage(t *testing.T) (*httptest.Server, tofu.Pin) {
	t.Helper()
	pin := tofu.Pin{Version: "9.8.7", Sums: map[string]string{}}
	zips := map[string][]byte{}
	for _, platform := range appPlatforms {
		var archive bytes.Buffer
		writer := zip.NewWriter(&archive)
		for name, text := range map[string]string{"tofu": "program for " + platform,
			"LICENSE": "Mozilla Public License Version 2.0"} {
			file, err := writer.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write([]byte(text)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(archive.Bytes())
		pin.Sums[platform] = hex.EncodeToString(sum[:])
		zips["/v9.8.7/"+pin.Archive(platform)] = archive.Bytes()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {
		body, found := zips[r.URL.Path]
		if !found {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server, pin
}

func TestTheAppGetsTheCheckedReleaseOfEachProcessorType(t *testing.T) {
	server, pin := stage(t)
	out := filepath.Join(t.TempDir(), "opentofu")
	if err := fetchAll(context.Background(), pin, server.Client(), server.URL, out); err != nil {
		t.Fatal(err)
	}
	for _, platform := range appPlatforms {
		program, err := os.ReadFile(filepath.Join(out, platform, "tofu"))
		if err != nil || string(program) != "program for "+platform {
			t.Errorf("%s: tofu is %q, %v", platform, program, err)
		}
		if _, err := os.Stat(filepath.Join(out, platform, "LICENSE")); err != nil {
			t.Errorf("%s: no licence: %v", platform, err)
		}
	}
	if err := fetchAll(context.Background(), pin, server.Client(), server.URL,
		out); err == nil || !strings.Contains(err.Error(), "remove it first") {
		t.Errorf("a second download into the same directory: %v", err)
	}
}

func TestTheAppGetsNoReleaseWithAnotherChecksum(t *testing.T) {
	server, pin := stage(t)
	pin.Sums["darwin_amd64"] = strings.Repeat("0", 64)
	out := filepath.Join(t.TempDir(), "opentofu")
	err := fetchAll(context.Background(), pin, server.Client(), server.URL, out)
	if err == nil || !strings.Contains(err.Error(), "tofu_9.8.7_darwin_amd64.zip has the "+
		"SHA-256") {
		t.Fatalf("fetchAll = %v, want a refusal of the checksum of darwin_amd64", err)
	}
	if _, err := os.Stat(filepath.Join(out, "darwin_amd64")); !os.IsNotExist(err) {
		t.Errorf("the refused release is in %s: %v", out, err)
	}
}

func TestTheAppPinsBothProcessorTypes(t *testing.T) {
	for _, platform := range appPlatforms {
		if _, found := tofu.Pinned().Sums[platform]; !found {
			t.Errorf("internal/tofu/opentofu.sums has no SHA-256 for %s", platform)
		}
	}
}
