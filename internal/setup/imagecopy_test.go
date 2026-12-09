package setup

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// testRegistry is a registry in memory on the loopback address. Its host is what an image
// reference names.
type testRegistry struct {
	server *httptest.Server
	host   string
	// writes counts the requests that change the registry.
	writes atomic.Int64
}

func newTestRegistry(t *testing.T, wrap func(http.Handler) http.Handler) *testRegistry {
	t.Helper()
	r := &testRegistry{}
	handler := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	counted := http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			r.writes.Add(1)
		}
		handler.ServeHTTP(w, request)
	})
	if wrap != nil {
		r.server = httptest.NewServer(wrap(counted))
	} else {
		r.server = httptest.NewServer(counted)
	}
	t.Cleanup(r.server.Close)
	r.host = strings.TrimPrefix(r.server.URL, "http://")
	return r
}

// pushImage writes a random image to repository:tag and returns it as an image of a
// release.
func (r *testRegistry) pushImage(t *testing.T, repository, tag string) release.Image {
	t.Helper()
	image, err := random.Image(256, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef(t, r.host+"/"+repository+":"+tag)
	if err := remote.Write(ref, image); err != nil {
		t.Fatal(err)
	}
	digest, err := image.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return release.Image{Repository: r.host + "/" + repository, Tag: tag, Digest: digest.String()}
}

// pushIndex writes a random index of two images to repository:tag, as buildx pushes an
// image with attestations.
func (r *testRegistry) pushIndex(t *testing.T, repository, tag string) release.Image {
	t.Helper()
	index, err := random.Index(256, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef(t, r.host+"/"+repository+":"+tag)
	if err := remote.WriteIndex(ref, index); err != nil {
		t.Fatal(err)
	}
	digest, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return release.Image{Repository: r.host + "/" + repository, Tag: tag, Digest: digest.String()}
}

// pushRunnerIndex writes an index of a linux/arm64 and a linux/amd64 image to repository:tag,
// as the release build pushes the runner, and returns the index and the arm64 image.
func (r *testRegistry) pushRunnerIndex(t *testing.T, repository, tag string,
) (release.Image, v1.Image) {
	t.Helper()
	index, images := r.pushPlatformIndex(t, repository, tag, "arm64", "amd64")
	return index, images["arm64"]
}

// pushPlatformIndex writes an index of a linux image for each architecture to repository:tag,
// and returns the index and its images by architecture.
func (r *testRegistry) pushPlatformIndex(t *testing.T, repository, tag string,
	architectures ...string) (release.Image, map[string]v1.Image) {
	t.Helper()
	var index v1.ImageIndex = mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	images := map[string]v1.Image{}
	for _, architecture := range architectures {
		image, err := random.Image(256, 1)
		if err != nil {
			t.Fatal(err)
		}
		images[architecture] = image
		index = mutate.AppendManifests(index, mutate.IndexAddendum{Add: image,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux",
				Architecture: architecture}}})
	}
	if err := remote.WriteIndex(testRef(t, r.host+"/"+repository+":"+tag), index); err != nil {
		t.Fatal(err)
	}
	digest, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return release.Image{Repository: r.host + "/" + repository, Tag: tag,
		Digest: digest.String()}, images
}

// digestOf returns the digest that a tag names in the registry.
func (r *testRegistry) digestOf(t *testing.T, repository, tag string) string {
	t.Helper()
	descriptor, err := remote.Head(testRef(t, r.host+"/"+repository+":"+tag))
	if err != nil {
		t.Fatalf("read %s:%s: %v", repository, tag, err)
	}
	return descriptor.Digest.String()
}

// testRef parses an image reference of a test.
func testRef(t *testing.T, text string) name.Reference {
	t.Helper()
	ref, err := name.ParseReference(text)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func testCopier(lines *[]string) imageCopier {
	return imageCopier{target: &authn.Basic{Username: "AWS", Password: "token"},
		agent: "site-reliability-clanker/test", log: func(format string, args ...any) {
			*lines = append(*lines, fmt.Sprintf(format, args...))
		}}
}

func TestTheCopyOfTheRunnerIndexHoldsTheArm64ImageForFargate(t *testing.T) {
	source, target := newTestRegistry(t, nil), newTestRegistry(t, nil)
	index, arm64 := source.pushRunnerIndex(t, "release/runner", "v0.5.0")
	lines := []string{}
	if err := testCopier(&lines).copy(context.Background(), index,
		target.host+"/clanker-test-env/runner", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	if got := target.digestOf(t, "clanker-test-env/runner", "v0.5.0"); got != index.Digest {
		t.Fatalf("the runner tag names %s, want the index %s", got, index.Digest)
	}
	ref := testRef(t, target.host+"/clanker-test-env/runner@"+index.Digest)
	for _, architecture := range []string{"arm64", "amd64"} {
		image, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux",
			Architecture: architecture}))
		if err != nil {
			t.Fatalf("read the %s image of the copied index: %v", architecture, err)
		}
		if _, err := image.Layers(); err != nil {
			t.Fatalf("the %s image of the copied index has no layers: %v", architecture, err)
		}
		if architecture != "arm64" {
			continue
		}
		got, err := image.Digest()
		want, wantErr := arm64.Digest()
		if err != nil || wantErr != nil || got != want {
			t.Errorf("the arm64 image of the copy is %v, want %v", got, want)
		}
	}
}

func TestTheCopyKeepsTheDigestOfAnImageAndOfAnIndex(t *testing.T) {
	source, target := newTestRegistry(t, nil), newTestRegistry(t, nil)
	image := source.pushImage(t, "release/runner", "v0.5.0")
	index := source.pushIndex(t, "release/paperboat", "1.0.0")
	lines := []string{}
	copier := testCopier(&lines)
	ctx := context.Background()
	if err := copier.copy(ctx, image, target.host+"/clanker-test-env/runner", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	if err := copier.copy(ctx, index, target.host+"/clanker-test-env/paperboat", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if got := target.digestOf(t, "clanker-test-env/runner", "v0.5.0"); got != image.Digest {
		t.Errorf("the runner tag names %s, want %s", got, image.Digest)
	}
	if got := target.digestOf(t, "clanker-test-env/paperboat", "1.0.0"); got != index.Digest {
		t.Errorf("the application tag names %s, want %s", got, index.Digest)
	}
	writes := target.writes.Load()
	if err := copier.copy(ctx, image, target.host+"/clanker-test-env/runner", "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	if target.writes.Load() != writes {
		t.Error("a second copy wrote to the registry, although the tag names the digest")
	}
	if last := lines[len(lines)-1]; !strings.Contains(last, "holds "+image.Digest) {
		t.Errorf("the second copy says %q", last)
	}
}

func TestTheCopyRefusesAManifestWithAnotherDigest(t *testing.T) {
	var swap atomic.Pointer[release.Image]
	var source *testRegistry
	// The registry of the release answers the digest of the release with the manifest of
	// another image, as a registry that someone changed would.
	source = newTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			other := swap.Load()
			if other != nil && strings.Contains(r.URL.Path, "/manifests/sha256:") {
				r.URL.Path = r.URL.Path[:strings.Index(r.URL.Path, "/manifests/")] +
					"/manifests/" + other.Digest
			}
			next.ServeHTTP(w, r)
		})
	})
	target := newTestRegistry(t, nil)
	image := source.pushImage(t, "release/runner", "v0.5.0")
	other := source.pushImage(t, "release/runner", "other")
	swap.Store(&other)
	lines := []string{}
	err := testCopier(&lines).copy(context.Background(), image,
		target.host+"/clanker-test-env/runner", "v0.5.0")
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("error = %v, want a refusal of the manifest", err)
	}
	if _, err := remote.Head(testRef(t, target.host+
		"/clanker-test-env/runner:v0.5.0")); err == nil {
		t.Error("the tag exists after a refused copy")
	}
}

func TestTheCopyChecksTheDigestThatTheTargetHolds(t *testing.T) {
	source := newTestRegistry(t, nil)
	var written atomic.Bool
	// The registry of the account names another digest after the write.
	target := newTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") {
				written.Store(true)
			}
			if r.Method == http.MethodHead && written.Load() {
				w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("0", 64))
				w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				w.Header().Set("Content-Length", "2")
				w.WriteHeader(http.StatusOK)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	image := source.pushImage(t, "release/runner", "v0.5.0")
	lines := []string{}
	err := testCopier(&lines).copy(context.Background(), image,
		target.host+"/clanker-test-env/runner", "v0.5.0")
	want := "not " + image.Digest + ", the digest of the release"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want a refusal of the digest after the copy", err)
	}
}

func TestTheCopySaysThatAPrivatePackageMustBePublic(t *testing.T) {
	source := newTestRegistry(t, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":[{"code":"DENIED","message":"denied"}]}`)
		})
	})
	target := newTestRegistry(t, nil)
	image := release.Image{Repository: source.host + "/release/runner", Tag: "v0.5.0",
		Digest: "sha256:" + strings.Repeat("1", 64)}
	lines := []string{}
	err := testCopier(&lines).copy(context.Background(), image,
		target.host+"/clanker-test-env/runner", "v0.5.0")
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") ||
		!strings.Contains(err.Error(), "packages of a release must be public") {
		t.Fatalf("error = %v, want the advice about a private package", err)
	}
}

// A copier with a platform refuses an index or an image of another platform before it writes
// anything, and also when the target holds it already.
func TestTheCopyRefusesAnImageOfAnotherPlatform(t *testing.T) {
	source, target := newTestRegistry(t, nil), newTestRegistry(t, nil)
	arm64, _ := source.pushPlatformIndex(t, "release/runner", "arm64", "arm64")
	image := source.pushImage(t, "release/runner", "plain")
	lines := []string{}
	copier := testCopier(&lines)
	copier.platform = "linux/amd64"
	ctx := context.Background()
	repository := target.host + "/clanker-test-env/runner"
	cases := map[string]struct {
		image release.Image
		want  string
	}{
		"an index without linux/amd64": {arm64, "is for linux/arm64 and not for linux/amd64"},
		"an image without a platform":  {image, "is for no platform and not for linux/amd64"},
	}
	for name, c := range cases {
		err := copier.copy(ctx, c.image, repository, "v0.5.0")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", name, err, c.want)
		}
	}
	if writes := target.writes.Load(); writes != 0 {
		t.Fatalf("the refused copies wrote %d times to the target", writes)
	}
	both, _ := source.pushRunnerIndex(t, "release/runner", "both")
	if err := copier.copy(ctx, both, repository, "v0.6.0"); err != nil {
		t.Errorf("the copy of an index with linux/amd64: %v", err)
	}
}

func TestTheCopyChecksThePlatformOfAnImageThatTheTargetHolds(t *testing.T) {
	source, target := newTestRegistry(t, nil), newTestRegistry(t, nil)
	arm64, _ := source.pushPlatformIndex(t, "release/runner", "arm64", "arm64")
	lines := []string{}
	ctx := context.Background()
	repository := target.host + "/clanker-test-env/runner"
	if err := testCopier(&lines).copy(ctx, arm64, repository, "v0.5.0"); err != nil {
		t.Fatal(err)
	}
	copier := testCopier(&lines)
	copier.platform = "linux/amd64"
	err := copier.copy(ctx, arm64, repository, "v0.5.0")
	if err == nil || !strings.Contains(err.Error(), "is for linux/arm64 and not for linux/amd64") {
		t.Errorf("the copy of an index that the target holds: %v", err)
	}
}
