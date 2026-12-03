package gcptest

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	storage "google.golang.org/api/storage/v1"
)

var tokens = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-token"})

// code returns the HTTP status of a refusal that a client got.
func code(t *testing.T, err error) int {
	t.Helper()
	var refusal *googleapi.Error
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want a refusal of Google", err)
	}
	return refusal.Code
}

// Cloud Storage refuses an upload whose content does not have the CRC32C of its metadata.
func TestAnUploadWithAnotherCRC32CIsRefused(t *testing.T) {
	project := Start(t, &Project{Buckets: []string{"b"}})
	objects := project.Storage(t, tokens)
	_, err := objects.Objects.Insert("b", &storage.Object{Name: "o", Crc32c: "AAAAAA=="}).
		Media(strings.NewReader("disk")).Do()
	if code(t, err) != http.StatusBadRequest || !strings.Contains(err.Error(),
		"doesn't match calculated CRC32C") {
		t.Fatalf("error = %v", err)
	}
	if _, found := project.Object("b", "o"); found {
		t.Fatal("the refused object was stored")
	}
	if _, err := objects.Objects.Insert("b", &storage.Object{Name: "o"}).
		Media(strings.NewReader("disk")).Do(); err != nil {
		t.Fatal(err)
	}
	if data, _ := project.Object("b", "o"); !bytes.Equal(data, []byte("disk")) {
		t.Fatalf("object = %q", data)
	}
}

// An image needs a new name and an object of the project for its raw disk.
func TestAnImageNeedsANewNameAndItsObject(t *testing.T) {
	project := Start(t, &Project{Objects: map[string][]byte{"b/disk.tar.gz": []byte("disk")},
		Images: map[string]*compute.Image{"taken": {Name: "taken"}}})
	images := project.Compute(t, tokens)
	_, err := images.Images.Insert(DefaultID, &compute.Image{Name: "taken"}).Do()
	if code(t, err) != http.StatusConflict {
		t.Fatalf("error = %v", err)
	}
	op, err := images.Images.Insert(DefaultID, &compute.Image{Name: "other",
		RawDisk: &compute.ImageRawDisk{Source: "https://storage.googleapis.com/b/gone"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	op, err = images.GlobalOperations.Wait(DefaultID, op.Name).Do()
	if err != nil || op.Status != "DONE" || op.Error == nil ||
		op.Error.Errors[0].Code != "INVALID_IMAGE_FILE" {
		t.Fatalf("operation = %+v, %v", op, err)
	}
	if _, err := images.Images.Get(DefaultID, "other").Do(); code(t, err) != 404 {
		t.Fatalf("the image of a failed import exists: %v", err)
	}
}

// Fail fails every call of a method, FailOnce the next one only.
func TestFailOnceFailsOneCallAndFailEach(t *testing.T) {
	project := Start(t, &Project{Images: map[string]*compute.Image{"i": {Name: "i"}}})
	images := project.Compute(t, tokens)
	project.FailOnce("compute.images.get", Error{Status: 503, Reason: "backendError"})
	if _, err := images.Images.Get(DefaultID, "i").Do(); code(t, err) != 503 {
		t.Fatalf("error = %v", err)
	}
	if _, err := images.Images.Get(DefaultID, "i").Do(); err != nil {
		t.Fatalf("the second call failed: %v", err)
	}
	project.Fail("compute.images.get", Error{Status: 403, Reason: "forbidden"})
	for range 2 {
		if _, err := images.Images.Get(DefaultID, "i").Do(); code(t, err) != 403 {
			t.Fatalf("error = %v", err)
		}
	}
	if calls := project.Calls("compute.images.get"); len(calls) != 4 ||
		calls[0].Token != "fixture-token" {
		t.Fatalf("calls = %+v", calls)
	}
}

// A call to another project or to a method that the stand-in does not know is refused.
func TestACallOutsideTheProjectIsRefused(t *testing.T) {
	project := Start(t, &Project{Images: map[string]*compute.Image{"i": {Name: "i"}}})
	images := project.Compute(t, tokens)
	if _, err := images.Images.Get("another-project", "i").Do(); code(t, err) != 404 {
		t.Fatalf("a call to another project: %v", err)
	}
	if _, err := images.Instances.Get(DefaultID, "zone-a", "vm").Do(); code(t, err) !=
		http.StatusNotImplemented {
		t.Fatalf("a method that the stand-in does not know: %v", err)
	}
}
