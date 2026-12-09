package gcpimage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	compute "google.golang.org/api/compute/v1"
	storage "google.golang.org/api/storage/v1"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/release"
)

const (
	testBucket = "fixture-bucket"
	testImage  = "clanker-test-v0-5-0"
	testObject = testImage + ".tar.gz"
	testToken  = "fixture-access-token"
)

// writeAsset writes an asset of size bytes and returns it with the description of the
// release. The importer does not read inside the asset: its SHA-256 pins it.
func writeAsset(t *testing.T, size int) Asset {
	t.Helper()
	data := make([]byte, size)
	random := rand.New(rand.NewPCG(1, 2))
	for index := range data {
		data[index] = byte(random.Uint32())
	}
	path := filepath.Join(t.TempDir(), release.CoreImageGCPAsset)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return Asset{Path: path, Want: release.CoreImage{SHA256: hex.EncodeToString(sum[:]),
		Size: int64(size), DiskSize: release.GCPDiskUnit, Nanos: release.Nanos}}
}

func testTarget() Target {
	return Target{Project: gcptest.DefaultID, Bucket: testBucket, Image: testImage,
		Labels: map[string]string{"clanker_env": "test"}}
}

// newImporter starts a project, with the bucket testBucket unless it names its buckets, and
// returns an importer that reaches it with the token testToken.
func newImporter(t *testing.T, project *gcptest.Project) (*Importer, *gcptest.Project) {
	t.Helper()
	if project.Buckets == nil {
		project.Buckets = []string{testBucket}
	}
	gcptest.Start(t, project)
	tokens := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: testToken})
	return &Importer{compute: project.Compute(t, tokens), storage: project.Storage(t, tokens),
		chunkSize: 256 << 10}, project
}

// methods returns the methods of the calls of the project in their order.
func methods(project *gcptest.Project) []string {
	names := []string{}
	for _, call := range project.Calls("") {
		names = append(names, call.Method)
	}
	return names
}

func TestImportUploadsTheAssetAndMakesAnARM64Image(t *testing.T) {
	importer, project := newImporter(t, &gcptest.Project{Pending: 1})
	asset := writeAsset(t, 100<<10)
	image, err := importer.Import(context.Background(), asset, testTarget())
	if err != nil {
		t.Fatal(err)
	}
	if image.Name != testImage || image.ID == 0 || !strings.HasSuffix(image.SelfLink,
		"projects/"+gcptest.DefaultID+"/global/images/"+testImage) {
		t.Errorf("image = %+v", image)
	}
	want := []string{"storage.objects.insert", "compute.images.insert",
		"compute.globalOperations.wait", "compute.globalOperations.wait", "compute.images.get",
		"storage.objects.delete"}
	if got := methods(project); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	checkTokens(t, project)
	checkImageRequest(t, project, asset)
	if _, found := project.Object(testBucket, testObject); found {
		t.Error("the uploaded object stays after the import")
	}
}

// checkTokens checks that each call carried the token of the token source.
func checkTokens(t *testing.T, project *gcptest.Project) {
	t.Helper()
	for _, call := range project.Calls("") {
		if call.Token != testToken {
			t.Errorf("%s carried the token %q, want the token of the token source",
				call.Method, call.Token)
		}
	}
}

// imageRequest is what the test checks of the image that images.insert asked for.
type imageRequest struct {
	Architecture, Source, Env string
	Features                  []string
}

// checkImageRequest checks the image that images.insert asked for.
func checkImageRequest(t *testing.T, project *gcptest.Project, asset Asset) {
	t.Helper()
	var image compute.Image
	if err := json.Unmarshal(project.Calls("compute.images.insert")[0].Body, &image); err != nil {
		t.Fatal(err)
	}
	got := imageRequest{Architecture: image.Architecture, Env: image.Labels["clanker_env"],
		Features: []string{}}
	if image.RawDisk != nil {
		got.Source = image.RawDisk.Source
	}
	for _, feature := range image.GuestOsFeatures {
		got.Features = append(got.Features, feature.Type)
	}
	want := imageRequest{Architecture: "ARM64", Env: "test",
		Source:   "https://storage.googleapis.com/" + testBucket + "/" + testObject,
		Features: []string{"UEFI_COMPATIBLE", "GVNIC"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("images.insert got %+v, want %+v", got, want)
	}
	if !strings.Contains(image.Description, asset.Want.SHA256) {
		t.Errorf("the description %q does not name the SHA-256 of the asset", image.Description)
	}
}

// The x86-64 fallback of the boot check asks for an x86-64 image with no UEFI feature, and
// with GVNIC only when it is asked to.
func TestImportMakesAnX86ImageForVirtioOrGVNIC(t *testing.T) {
	for nic, features := range map[string][]string{"virtio": {}, "gvnic": {"GVNIC"}} {
		importer, project := newImporter(t, &gcptest.Project{})
		target := testTarget()
		target.Arch, target.NIC = "amd64", nic
		asset := writeAsset(t, 100<<10)
		if _, err := importer.Import(context.Background(), asset, target); err != nil {
			t.Fatal(err)
		}
		var image compute.Image
		body := project.Calls("compute.images.insert")[0].Body
		if err := json.Unmarshal(body, &image); err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, feature := range image.GuestOsFeatures {
			got = append(got, feature.Type)
		}
		if image.Architecture != "X86_64" || !slices.Equal(got, features) {
			t.Errorf("nic %s: architecture %q and features %q, want X86_64 and %q", nic,
				image.Architecture, got, features)
		}
	}
}

func TestImportRefusesAnArchitectureOrDriverThatCannotWork(t *testing.T) {
	importer, project := newImporter(t, &gcptest.Project{})
	for _, test := range []struct{ arch, nic, want string }{
		{"arm64", "virtio", "needs the network driver gvnic"},
		{"riscv64", "", "not arm64 or amd64"},
		{"amd64", "e1000", "not gvnic or virtio"},
	} {
		target := testTarget()
		target.Arch, target.NIC = test.arch, test.nic
		_, err := importer.Import(context.Background(), writeAsset(t, 1<<10), target)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s/%s: error = %v, want %q", test.arch, test.nic, err, test.want)
		}
	}
	if calls := methods(project); len(calls) != 0 {
		t.Errorf("Google was called: %q", calls)
	}
}

// An asset larger than a chunk goes up in a resumable upload, chunk by chunk.
func TestImportUploadsALargeAssetInChunks(t *testing.T) {
	importer, project := newImporter(t, &gcptest.Project{})
	asset := writeAsset(t, 600<<10)
	if _, err := importer.Import(context.Background(), asset, testTarget()); err != nil {
		t.Fatal(err)
	}
	if uploads := project.Calls("storage.objects.insert"); len(uploads) != 4 {
		t.Errorf("%d calls of the upload, want the start and 3 chunks", len(uploads))
	}
	var metadata storage.Object
	if err := json.Unmarshal(project.Calls("storage.objects.insert")[0].Body,
		&metadata); err != nil || metadata.Name != testObject || metadata.Crc32c == "" {
		t.Errorf("the upload started with %+v: %v", metadata, err)
	}
}

// The importer checks the asset before it uploads anything: an asset of another release
// never reaches Google.
func TestImportRefusesAnAssetThatIsNotTheOneOfTheRelease(t *testing.T) {
	cases := map[string]func(*Asset){
		"another SHA-256": func(a *Asset) { a.Want.SHA256 = strings.Repeat("0", 64) },
		"another size":    func(a *Asset) { a.Want.Size++ },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			importer, project := newImporter(t, &gcptest.Project{})
			asset := writeAsset(t, 10<<10)
			change(&asset)
			_, err := importer.Import(context.Background(), asset, testTarget())
			if err == nil || !strings.Contains(err.Error(), "nothing was uploaded") {
				t.Fatalf("error = %v, want a refusal of the asset", err)
			}
			if calls := project.Calls(""); len(calls) != 0 {
				t.Errorf("the importer called Google: %q", methods(project))
			}
		})
	}
	importer, project := newImporter(t, &gcptest.Project{})
	asset := writeAsset(t, 10)
	asset.Path += ".missing"
	if _, err := importer.Import(context.Background(), asset, testTarget()); err == nil ||
		len(project.Calls("")) != 0 {
		t.Errorf("a missing asset: %v, calls %q", err, methods(project))
	}
}

func TestImportRefusesATargetThatIsNotValidBeforeAnyCall(t *testing.T) {
	cases := map[string]func(*Target){
		"project":     func(t *Target) { t.Project = "Fixture" },
		"bucket":      func(t *Target) { t.Bucket = "gs://bucket" },
		"image":       func(t *Target) { t.Image = "clanker_v0.5.0" },
		"label key":   func(t *Target) { t.Labels = map[string]string{"Env": "test"} },
		"label value": func(t *Target) { t.Labels = map[string]string{"env": "Test"} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			importer, project := newImporter(t, &gcptest.Project{})
			target := testTarget()
			change(&target)
			_, err := importer.Import(context.Background(), writeAsset(t, 10), target)
			if err == nil || !strings.Contains(err.Error(), "is not valid") ||
				len(project.Calls("")) != 0 {
				t.Errorf("error = %v, calls %q", err, methods(project))
			}
		})
	}
}

// Each step can fail. A failure after the upload deletes the uploaded object.
func TestImportReportsTheFailureOfEachStep(t *testing.T) {
	cases := map[string]struct {
		project *gcptest.Project
		fail    string
		refusal gcptest.Error
		want    []string
		calls   []string
	}{
		"upload refused": {fail: "storage.objects.insert", refusal: gcptest.Error{Status: 403,
			Reason: "forbidden", Message: "no storage.objects.create"},
			want:  []string{"upload the disk image to gs://", "needs the right"},
			calls: []string{"storage.objects.insert"}},
		"no bucket": {project: &gcptest.Project{Buckets: []string{"other"}},
			want:  []string{"The specified bucket does not exist"},
			calls: []string{"storage.objects.insert"}},
		"insert refused": {fail: "compute.images.insert", refusal: gcptest.Error{Status: 409,
			Reason: "alreadyExists", Message: "the image exists"},
			want: []string{"make the image " + testImage, "the image exists"},
			calls: []string{"storage.objects.insert", "compute.images.insert",
				"storage.objects.delete"}},
		"operation failed": {project: &gcptest.Project{OperationError: gcptest.Error{
			Reason: "QUOTA_EXCEEDED", Message: "Quota 'IMAGES' exceeded"}},
			want: []string{"failed: QUOTA_EXCEEDED: Quota 'IMAGES' exceeded"},
			calls: []string{"storage.objects.insert", "compute.images.insert",
				"compute.globalOperations.wait", "storage.objects.delete"}},
		"wait refused": {fail: "compute.globalOperations.wait", refusal: gcptest.Error{
			Status: 401, Reason: "authError", Message: "expired"},
			want: []string{"wait for the operation", "sign in again"},
			calls: []string{"storage.objects.insert", "compute.images.insert",
				"compute.globalOperations.wait", "storage.objects.delete"}},
		"read refused": {fail: "compute.images.get", refusal: gcptest.Error{Status: 403,
			Reason: "forbidden", Message: "no compute.images.get"},
			want: []string{"read the image " + testImage},
			calls: []string{"storage.objects.insert", "compute.images.insert",
				"compute.globalOperations.wait", "compute.images.get",
				"storage.objects.delete"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if c.project == nil {
				c.project = &gcptest.Project{}
			}
			importer, project := newImporter(t, c.project)
			if c.fail != "" {
				project.FailOnce(c.fail, c.refusal)
			}
			_, err := importer.Import(context.Background(), writeAsset(t, 10<<10), testTarget())
			checkFailure(t, project, err, c.want, c.calls)
		})
	}
}

// checkFailure checks the error of a failed import, which must hold each text of want, the
// calls, and that the uploaded object is gone.
func checkFailure(t *testing.T, project *gcptest.Project, err error, want, calls []string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the import did not fail; calls %q", methods(project))
	}
	for _, text := range want {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("error = %v, want one with %q", err, text)
		}
	}
	if got := methods(project); !slices.Equal(got, calls) {
		t.Errorf("calls = %q, want %q", got, calls)
	}
	if _, found := project.Object(testBucket, testObject); found {
		t.Error("the uploaded object stays")
	}
}

// An operation that does not end stops the import when its context ends, during a pause or
// during a wait at Google, and the uploaded object is still deleted.
func TestImportStopsWaitingForAnOperationThatDoesNotEnd(t *testing.T) {
	for _, pause := range []time.Duration{0, 5 * time.Millisecond, time.Hour} {
		importer, project := newImporter(t, &gcptest.Project{Pending: 1 << 30})
		importer.pause = pause
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := importer.Import(ctx, writeAsset(t, 10<<10), testTarget())
		cancel()
		if err == nil || !strings.Contains(err.Error(), "did not end: context deadline") {
			t.Errorf("pause %s: error = %v, want the end of the wait", pause, err)
		}
		if _, found := project.Object(testBucket, testObject); found {
			t.Errorf("pause %s: the uploaded object stays after the wait ended", pause)
		}
	}
}

// An image that is ready with an object that stays is an error that names the object.
func TestImportNamesAnObjectThatItCannotDelete(t *testing.T) {
	importer, project := newImporter(t, &gcptest.Project{})
	project.Fail("storage.objects.delete", gcptest.Error{Status: 403, Reason: "forbidden",
		Message: "no storage.objects.delete"})
	image, err := importer.Import(context.Background(), writeAsset(t, 10<<10), testTarget())
	if err == nil || !strings.Contains(err.Error(), "gs://"+testBucket+"/"+testObject+
		" stays") || image.Name != testImage {
		t.Fatalf("image = %+v, error = %v", image, err)
	}
}

// Google refuses a token that it does not know; the importer says to sign in again.
func TestImportSaysToSignInAgainWhenGoogleRefusesTheToken(t *testing.T) {
	importer, project := newImporter(t, &gcptest.Project{Token: "another-token"})
	_, err := importer.Import(context.Background(), writeAsset(t, 10<<10), testTarget())
	if err == nil || !strings.Contains(err.Error(), "sign in again") {
		t.Fatalf("error = %v", err)
	}
	if got := methods(project); !slices.Equal(got, []string{"storage.objects.insert"}) {
		t.Errorf("calls = %q", got)
	}
}
