// Package gcpimage makes the image of the core on Google Cloud from the disk image of a
// release (release.CoreImageGCPAsset), with the REST APIs of Google only: no gcloud, no ops
// and no Docker. It checks the size and the SHA-256 of the asset against the release, uploads
// it to a bucket of Cloud Storage, has Compute Engine make an ARM64 image of it with
// images.insert, waits for the operation and deletes the uploaded object.
package gcpimage

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	storage "google.golang.org/api/storage/v1"

	"github.com/statik/site-reliability-clanker/internal/release"
)

const (
	// importTimeout limits the wait for the operation that makes the image. An import of a
	// raw disk of 1 GiB takes some minutes.
	importTimeout = 30 * time.Minute
	// waitPause is the pause between two waits for an operation that is not done. A wait
	// blocks on the side of Google for up to 2 minutes, so the pause only matters when
	// Google answers early.
	waitPause = 2 * time.Second
	// removeTimeout limits the deletion of the uploaded object.
	removeTimeout = time.Minute
	// contentType is the media type of the uploaded asset.
	contentType = "application/gzip"
)

var (
	projectPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	bucketPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,61}[a-z0-9]$`)
	namePattern    = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	labelKey       = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
	labelValue     = regexp.MustCompile(`^[a-z0-9_-]{0,63}$`)
)

// Importer makes images of the core with the APIs of one sign-in.
type Importer struct {
	compute *compute.Service
	storage *storage.Service
	// pause is the pause between two waits for an operation that is not done.
	pause time.Duration
	// chunkSize is the size of a chunk of an upload, a multiple of 256 KiB. An asset that is
	// larger is uploaded in chunks, each of which the client can send again.
	chunkSize int
}

// New returns an Importer that calls Google with the tokens of ts.
func New(ctx context.Context, ts oauth2.TokenSource) (*Importer, error) {
	images, err := compute.NewService(ctx, option.WithTokenSource(ts))
	if err != nil {
		return nil, fmt.Errorf("make the client of Compute Engine: %w", err)
	}
	objects, err := storage.NewService(ctx, option.WithTokenSource(ts))
	if err != nil {
		return nil, fmt.Errorf("make the client of Cloud Storage: %w", err)
	}
	return FromClients(images, objects), nil
}

// FromClients returns an Importer that calls Google through these clients, such as the
// clients of the installer, with the sign-in, the quota project and the endpoints of its run.
func FromClients(images *compute.Service, objects *storage.Service) *Importer {
	return &Importer{compute: images, storage: objects, pause: waitPause,
		chunkSize: googleapi.DefaultUploadChunkSize}
}

// Asset is the disk image of a release on this machine.
type Asset struct {
	// Path is the file of release.CoreImageGCPAsset.
	Path string
	// Want is the asset as the release describes it: its SHA-256, its size and its kernel.
	Want release.CoreImage
}

// Target is where the image goes.
type Target struct {
	Project string
	// Bucket is the bucket of Cloud Storage that holds the asset during the import.
	Bucket string
	// Image is the name of the new image. The object in the bucket is <Image>.tar.gz.
	Image string
	// Labels are the labels of the image, such as clanker_env.
	Labels map[string]string
	// Arch is the architecture of the image, arm64 or amd64. Empty means arm64.
	Arch string
	// NIC is the network driver that the image asks for, gvnic or virtio. Empty means gvnic.
	// An Arm instance needs gvnic. virtio is for the x86-64 fallback of the boot check.
	NIC string
}

// Image is an image that Compute Engine made.
type Image struct {
	Name     string
	ID       uint64
	SelfLink string
}

// Import checks the asset, uploads it, makes the image and waits until it is ready. It
// deletes the uploaded object when the operation ends, also after a failure; an object that
// it cannot delete is named in the error.
func (i *Importer) Import(ctx context.Context, asset Asset, target Target) (Image, error) {
	if err := target.validate(); err != nil {
		return Image{}, err
	}
	crc, err := verify(asset)
	if err != nil {
		return Image{}, err
	}
	object := target.Image + ".tar.gz"
	if err := i.upload(ctx, asset.Path, target.Bucket, object, crc); err != nil {
		return Image{}, err
	}
	image, err := i.makeImage(ctx, asset.Want, target, object)
	if removeErr := i.removeObject(ctx, target.Bucket, object); removeErr != nil {
		err = errors.Join(err, removeErr)
	}
	return image, err
}

// validate checks the names of the target before any call.
func (t Target) validate() error {
	switch {
	case !projectPattern.MatchString(t.Project):
		return fmt.Errorf("the project ID %q is not valid: use 6 to 30 lowercase letters, "+
			"digits or hyphens, starting with a letter", t.Project)
	case !bucketPattern.MatchString(t.Bucket):
		return fmt.Errorf("the bucket name %q is not valid: use 3 to 63 lowercase letters, "+
			"digits, '.', '_' or '-'", t.Bucket)
	case !namePattern.MatchString(t.Image):
		return fmt.Errorf("the image name %q is not valid: use 1 to 63 lowercase letters, "+
			"digits or hyphens, starting with a letter", t.Image)
	}
	if err := t.validateKind(); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(t.Labels)) {
		if !labelKey.MatchString(key) || !labelValue.MatchString(t.Labels[key]) {
			return fmt.Errorf("the label %s=%s is not valid: use lowercase letters, digits, "+
				"'_' and '-'", key, t.Labels[key])
		}
	}
	return nil
}

// validateKind checks the architecture and the network driver of the target.
func (t Target) validateKind() error {
	arch, nic := cmp.Or(t.Arch, "arm64"), cmp.Or(t.NIC, "gvnic")
	switch {
	case arch != "arm64" && arch != "amd64":
		return fmt.Errorf("the architecture %q is not arm64 or amd64", arch)
	case nic != "gvnic" && nic != "virtio":
		return fmt.Errorf("the network driver %q is not gvnic or virtio", nic)
	case arch == "arm64" && nic != "gvnic":
		return errors.New("an Arm image needs the network driver gvnic: Arm instances of " +
			"Compute Engine have no virtio-net")
	}
	return nil
}

// imageKind returns the architecture and the guest OS features of the image. An Arm image
// boots with UEFI; an x86-64 one boots the way ops makes it for Compute Engine.
func (t Target) imageKind() (string, []*compute.GuestOsFeature) {
	var features []*compute.GuestOsFeature
	architecture := "X86_64"
	if cmp.Or(t.Arch, "arm64") == "arm64" {
		architecture = "ARM64"
		features = append(features, &compute.GuestOsFeature{Type: "UEFI_COMPATIBLE"})
	}
	if cmp.Or(t.NIC, "gvnic") == "gvnic" {
		features = append(features, &compute.GuestOsFeature{Type: "GVNIC"})
	}
	return architecture, features
}

// verify reads the asset and checks its size and its SHA-256 against the release. It
// returns the CRC32C of the asset in the form of Cloud Storage, which checks the upload
// with it.
func verify(asset Asset) (string, error) {
	file, err := os.Open(asset.Path)
	if err != nil {
		return "", fmt.Errorf("open the disk image %s: %w", asset.Path, err)
	}
	defer file.Close()
	digest, crc := sha256.New(), crc32.New(crc32.MakeTable(crc32.Castagnoli))
	size, err := io.Copy(io.MultiWriter(digest, crc), file)
	if err != nil {
		return "", fmt.Errorf("read the disk image %s: %w", asset.Path, err)
	}
	want := asset.Want
	if got := hex.EncodeToString(digest.Sum(nil)); size != want.Size || got != want.SHA256 {
		return "", fmt.Errorf("%s has %d bytes and the SHA-256 %s, and the release says %d "+
			"bytes and %s: it is not the asset %s of the release, so nothing was uploaded",
			asset.Path, size, got, want.Size, want.SHA256, release.CoreImageGCPAsset)
	}
	sum := make([]byte, 4)
	binary.BigEndian.PutUint32(sum, crc.Sum32())
	return base64.StdEncoding.EncodeToString(sum), nil
}

// upload writes the asset into the bucket. Cloud Storage refuses the upload when its CRC32C
// is not crc, the checksum of the bytes that verify read.
func (i *Importer) upload(ctx context.Context, path, bucket, object, crc string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open the disk image %s: %w", path, err)
	}
	defer file.Close()
	_, err = i.storage.Objects.Insert(bucket, &storage.Object{Name: object,
		ContentType: contentType, Crc32c: crc}).
		Media(file, googleapi.ContentType(contentType), googleapi.ChunkSize(i.chunkSize)).
		Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("upload the disk image to gs://%s/%s: %w", bucket, object,
			explain(err))
	}
	return nil
}

// makeImage has Compute Engine make the image from the object and waits until it is ready.
func (i *Importer) makeImage(ctx context.Context, want release.CoreImage, target Target,
	object string) (Image, error) {
	source := "https://storage.googleapis.com/" + target.Bucket + "/" + object
	architecture, features := target.imageKind()
	op, err := i.compute.Images.Insert(target.Project, &compute.Image{
		Name:            target.Image,
		Architecture:    architecture,
		RawDisk:         &compute.ImageRawDisk{Source: source},
		GuestOsFeatures: features,
		Labels:          target.Labels,
		Description: fmt.Sprintf("The core of S.R.C. on Nanos %s, from %s with the "+
			"SHA-256 %s", want.Nanos, release.CoreImageGCPAsset, want.SHA256),
	}).Context(ctx).Do()
	if err != nil {
		return Image{}, fmt.Errorf("make the image %s from %s: %w", target.Image, source,
			explain(err))
	}
	if err := i.wait(ctx, target.Project, op); err != nil {
		return Image{}, fmt.Errorf("make the image %s from %s: %w", target.Image, source, err)
	}
	image, err := i.compute.Images.Get(target.Project, target.Image).Context(ctx).Do()
	if err != nil {
		return Image{}, fmt.Errorf("read the image %s: %w", target.Image, explain(err))
	}
	if image.Status != "READY" {
		return Image{}, fmt.Errorf("the operation of the image %s ended, and the image has "+
			"the status %s, not READY", target.Image, image.Status)
	}
	return Image{Name: image.Name, ID: image.Id, SelfLink: image.SelfLink}, nil
}

// wait waits until the operation is done, for up to importTimeout, and returns its error.
func (i *Importer) wait(ctx context.Context, project string, op *compute.Operation) error {
	ctx, cancel := context.WithTimeout(ctx, importTimeout)
	defer cancel()
	for first := true; op.Status != "DONE"; first = false {
		next, err := i.waitOnce(ctx, project, op.Name, first)
		if ctx.Err() != nil {
			return fmt.Errorf("the operation %s did not end: %w. Compute Engine gives an "+
				"import up to %s", op.Name, ctx.Err(), importTimeout)
		}
		if err != nil {
			return fmt.Errorf("wait for the operation %s: %w", op.Name, explain(err))
		}
		op = next
	}
	if op.Error == nil || len(op.Error.Errors) == 0 {
		return nil
	}
	reasons := []string{}
	for _, failure := range op.Error.Errors {
		reasons = append(reasons, failure.Code+": "+failure.Message)
	}
	return fmt.Errorf("the operation %s failed: %s", op.Name, strings.Join(reasons, "; "))
}

// waitOnce waits for the operation on the side of Google, which answers when the operation is
// done or after up to 2 minutes. A wait after the first pauses before it.
func (i *Importer) waitOnce(ctx context.Context, project, name string, first bool) (
	*compute.Operation, error) {
	if !first {
		if err := sleep(ctx, i.pause); err != nil {
			return nil, err
		}
	}
	return i.compute.GlobalOperations.Wait(project, name).Context(ctx).Do()
}

// sleep waits for d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// removeObject deletes the uploaded object. One that is gone counts as deleted. It also runs
// after ctx ended, such as after the wait for the operation ended.
func (i *Importer) removeObject(ctx context.Context, bucket, object string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	err := i.storage.Objects.Delete(bucket, object).Context(ctx).Do()
	if err == nil || status(err) == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("the object gs://%s/%s stays: delete it: %w", bucket, object,
		explain(err))
}

// status is the HTTP status of a refusal of Google, or 0 for another error.
func status(err error) int {
	var refusal *googleapi.Error
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return 0
}

// explain adds what to do to a refusal of Google whose cause is the sign-in or a missing
// right.
func explain(err error) error {
	switch status(err) {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w. Google did not accept the sign-in: sign in again", err)
	case http.StatusForbidden:
		return fmt.Errorf("%w. The account needs the right for this call in the project", err)
	}
	return err
}
