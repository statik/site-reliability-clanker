package setup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ebs"
	ebstypes "github.com/aws/aws-sdk-go-v2/service/ebs/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
	"golang.org/x/sync/errgroup"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// The machine image of the core of a release is made with the AWS SDK only, as ops makes
// it: the installer streams the disk image of the release (release.CoreImageAsset) into an
// EBS snapshot with the EBS direct APIs and registers the snapshot as an arm64 image. It
// needs no program on this machine, no S3 bucket and no vmimport role.
const (
	// snapshotBlock is the size of a block of the EBS direct APIs.
	snapshotBlock = 512 << 10
	// parallelBlocks is the number of blocks that the upload writes at once.
	parallelBlocks = 8
	// rootDevice is the root device of the image, as ops names it.
	rootDevice = "/dev/sda1"
	// snapshotTries is how often the installer looks at a completed upload before it gives
	// up: 180 looks 10 seconds apart are 30 minutes.
	snapshotTries = 180
	// assetTimeout limits the download of the disk image, which runs as long as the upload.
	assetTimeout = time.Hour
	// snapshotTimeout is the timeout of StartSnapshot in minutes: AWS cancels an upload
	// that gets no block, or no CompleteSnapshot after its last block, for that long.
	snapshotTimeout = 60
)

// imageImport writes a disk image into an EBS snapshot and registers the snapshot as a
// machine image.
type imageImport struct {
	ebs  *ebs.Client
	ec2  *ec2.Client
	poll func(ctx context.Context, tries int, check func() (bool, error)) (bool, error)
	// fail marks an error whose sign-in ended (AWS.sdkFailure).
	fail func(error) error
}

// imageImport returns the clients of the import with the sign-in of the run.
func (r *installRun) imageImport(ctx context.Context) (imageImport, error) {
	volumes, err := sdkClient(ctx, r.aws, "", newEBS)
	if err != nil {
		return imageImport{}, err
	}
	images, err := sdkClient(ctx, r.aws, "", newEC2)
	if err != nil {
		return imageImport{}, err
	}
	return imageImport{ebs: volumes, ec2: images, poll: r.poll, fail: r.aws.sdkFailure}, nil
}

// importCore makes the machine image of the core from the disk image of the release. The
// snapshot is in the record from its start until the image is registered, so a run that
// stops on the way leaves it as unfinished, and the next run removes it and starts again.
func (r *installRun) importCore(ctx context.Context) error {
	disk := r.manifest.CoreImage
	images, err := r.imageImport(ctx)
	if err != nil {
		return err
	}
	body, err := r.openAsset(ctx, release.CoreImageAsset)
	if err != nil {
		return err
	}
	defer body.Close()
	name := r.aws.imageName(r.release)
	tags := r.imageTags(name)
	r.log("Writing the disk image of %s with Nanos %s into an EBS snapshot. This takes "+
		"some minutes.", r.release, disk.Nanos)
	snapshot, err := images.start(ctx, disk.DiskSize, tags)
	if err != nil {
		return err
	}
	r.record.UnfinishedSnapshots = append(r.record.UnfinishedSnapshots, snapshot)
	if err := r.save(); err != nil {
		return err
	}
	if err := images.write(ctx, snapshot, body, disk); err != nil {
		return errors.Join(err, r.removeUnfinishedSnapshots(ctx))
	}
	id, err := images.register(ctx, name, snapshot, tags)
	if err != nil {
		return fmt.Errorf("%w. The next run removes the snapshot %s and starts again", err,
			snapshot)
	}
	r.record.Images = append(r.record.Images, recordedImage{
		Image: Image{Name: name, ID: id, SnapshotID: snapshot}, Release: r.release,
		Nanos: disk.Nanos, Binary: r.coreSum()})
	r.record.UnfinishedSnapshots = slices.DeleteFunc(r.record.UnfinishedSnapshots,
		func(held string) bool { return held == snapshot })
	if err := r.save(); err != nil {
		return err
	}
	r.log("The image of the core is %s, with the snapshot %s.", id, snapshot)
	return nil
}

// imageTags are the tags of the snapshot and of the image of the core: the tags that the
// organization requires, Name and the tag of the environment.
func (r *installRun) imageTags(name string) map[string]string {
	tags := maps.Clone(r.vars.Tags)
	if tags == nil {
		tags = map[string]string{}
	}
	tags["Name"], tags[planTagKey] = name, r.in.Env
	return tags
}

// removeUnfinishedSnapshots deletes the snapshots of uploads that did not finish. A snapshot
// whose deletion AWS refuses, for example while its upload is pending or while an image
// uses it, stays in the record for a later run or the removal of the installation.
func (r *installRun) removeUnfinishedSnapshots(ctx context.Context) error {
	if len(r.record.UnfinishedSnapshots) == 0 {
		return nil
	}
	images, err := r.imageImport(ctx)
	if err != nil {
		return err
	}
	kept := []string{}
	for _, id := range r.record.UnfinishedSnapshots {
		refusal, err := images.deleteSnapshot(ctx, id)
		if err != nil {
			return err
		}
		if refusal != "" {
			r.log("AWS did not delete the snapshot %s of an upload that did not finish: %s. "+
				"A later run tries again.", id, refusal)
			kept = append(kept, id)
			continue
		}
		r.log("Removed the snapshot %s of an upload of the image of the core that did not "+
			"finish.", id)
	}
	r.record.UnfinishedSnapshots = kept
	return r.save()
}

// start starts a snapshot for a disk with the tags.
func (i imageImport) start(ctx context.Context, diskSize int64,
	tags map[string]string) (string, error) {
	out, err := i.ebs.StartSnapshot(ctx, &ebs.StartSnapshotInput{
		VolumeSize:  aws.Int64((diskSize + 1<<30 - 1) >> 30),
		Description: aws.String("The disk image of the core " + tags["Name"]),
		Tags:        ebsTags(tags),
		Timeout:     aws.Int32(snapshotTimeout),
	})
	if err != nil {
		return "", i.fail(fmt.Errorf("start an EBS snapshot: %w", err))
	}
	id := aws.ToString(out.SnapshotId)
	if !snapshotIDPattern.MatchString(id) {
		return "", fmt.Errorf("AWS started the snapshot %q, which is not a snapshot ID", id)
	}
	return id, nil
}

// write streams the asset into the snapshot. It completes the snapshot only when the asset
// has the size and the SHA-256 of the release, and the disk in it the size of the release.
func (i imageImport) write(ctx context.Context, snapshot string, asset io.Reader,
	want release.CoreImage) error {
	digest := sha256.New()
	counted := &countingReader{reader: io.TeeReader(io.LimitReader(asset, want.Size+1),
		digest)}
	disk, err := gzip.NewReader(counted)
	if err != nil {
		return fmt.Errorf("the download of %s is not a gzip file: %w", release.CoreImageAsset,
			err)
	}
	// The asset is one gzip member. Bytes after it count against its size and SHA-256.
	disk.Multistream(false)
	blocks, err := i.putBlocks(ctx, snapshot, disk, want.DiskSize)
	if err := checkAsset(counted, digest, want, err); err != nil {
		return err
	}
	if err := i.complete(ctx, snapshot, blocks); err != nil {
		return err
	}
	return i.waitCompleted(ctx, snapshot)
}

// checkAsset reads the rest of the asset after an upload without an error, and checks its
// size and its SHA-256 against the manifest. A download that is too large is refused for
// its size before the error of the upload, which it caused.
func checkAsset(counted *countingReader, digest hash.Hash, want release.CoreImage,
	err error) error {
	if err == nil {
		if _, err = io.Copy(io.Discard, counted); err != nil {
			err = fmt.Errorf("download %s: %w", release.CoreImageAsset, err)
		}
	}
	if counted.read > want.Size {
		return fmt.Errorf("the download of %s is larger than the %d bytes of the release "+
			"manifest: it is not the asset of the release", release.CoreImageAsset, want.Size)
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(digest.Sum(nil)); counted.read != want.Size ||
		got != want.SHA256 {
		return fmt.Errorf("the download of %s has %d bytes and the SHA-256 %s, and the "+
			"release manifest says %d bytes and %s: it is not the asset of the release",
			release.CoreImageAsset, counted.read, got, want.Size, want.SHA256)
	}
	return nil
}

// countingReader counts the bytes that it reads.
type countingReader struct {
	reader io.Reader
	read   int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	c.read += int64(n)
	return n, err
}

// writtenBlocks is what an upload wrote: the number of blocks, and the checksum of the
// snapshot, the SHA-256 of the SHA-256 of each block in the order of the blocks.
type writtenBlocks struct {
	count    int32
	checksum string
}

// putBlocks writes each block of the disk that is not all zeros, parallelBlocks at once.
// An EBS snapshot reads a block that was never written as zeros. The disk must have size
// bytes; the last block is padded with zeros.
func (i imageImport) putBlocks(ctx context.Context, snapshot string, disk io.Reader,
	size int64) (writtenBlocks, error) {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(parallelBlocks)
	sums := make([][]byte, (size+snapshotBlock-1)/snapshotBlock)
	read, err := readBlocks(ctx, disk, size, func(index int32, block []byte) {
		sum := sha256.Sum256(block)
		sums[index] = sum[:]
		group.Go(func() error { return i.putBlock(ctx, snapshot, index, block, sum) })
	})
	if waitErr := group.Wait(); waitErr != nil {
		return writtenBlocks{}, waitErr
	}
	if err != nil {
		return writtenBlocks{}, err
	}
	if read != size {
		return writtenBlocks{}, fmt.Errorf("the disk image in %s has %d bytes, and the release "+
			"manifest says %d", release.CoreImageAsset, read, size)
	}
	digest := sha256.New()
	var count int32
	for _, sum := range sums {
		if sum != nil {
			digest.Write(sum)
			count++
		}
	}
	return writtenBlocks{count: count,
		checksum: base64.StdEncoding.EncodeToString(digest.Sum(nil))}, nil
}

// readBlocks reads the disk block by block and gives each block that is not all zeros to
// put, with its index. It stops at the end of the disk, after more than size bytes, or when
// ctx ends. It returns the number of bytes of the disk.
func readBlocks(ctx context.Context, disk io.Reader, size int64,
	put func(index int32, block []byte)) (int64, error) {
	var read int64
	for index := int32(0); ctx.Err() == nil; index++ {
		block := make([]byte, snapshotBlock)
		n, err := io.ReadFull(disk, block)
		read += int64(n)
		if end, err := endOfDisk(n, err); end || err != nil {
			return read, err
		}
		if read > size {
			return read, fmt.Errorf("the disk image in %s is larger than the %d bytes of the "+
				"release manifest", release.CoreImageAsset, size)
		}
		if slices.ContainsFunc(block, func(b byte) bool { return b != 0 }) {
			put(index, block)
		}
	}
	return read, ctx.Err()
}

// endOfDisk reads the answer of a read of a block: the end of the disk, a failure, or a
// block. A short block is the last one; a cut download fails at the next read.
func endOfDisk(n int, err error) (bool, error) {
	switch {
	case n == 0 && errors.Is(err, io.EOF):
		return true, nil
	case n == 0 || (err != nil && !errors.Is(err, io.ErrUnexpectedEOF)):
		return false, fmt.Errorf("read the disk image in %s: %w", release.CoreImageAsset, err)
	}
	return false, nil
}

// putBlock writes one block with its SHA-256, which EBS checks.
func (i imageImport) putBlock(ctx context.Context, snapshot string, index int32,
	block []byte, sum [sha256.Size]byte) error {
	_, err := i.ebs.PutSnapshotBlock(ctx, &ebs.PutSnapshotBlockInput{
		SnapshotId:        aws.String(snapshot),
		BlockIndex:        aws.Int32(index),
		BlockData:         bytes.NewReader(block),
		DataLength:        aws.Int32(snapshotBlock),
		Checksum:          aws.String(base64.StdEncoding.EncodeToString(sum[:])),
		ChecksumAlgorithm: ebstypes.ChecksumAlgorithmChecksumAlgorithmSha256,
	})
	if err != nil {
		return i.fail(fmt.Errorf("write block %d of the snapshot %s: %w", index, snapshot, err))
	}
	return nil
}

// complete ends the upload. EBS checks the checksum of the snapshot against its blocks.
func (i imageImport) complete(ctx context.Context, snapshot string,
	blocks writtenBlocks) error {
	_, err := i.ebs.CompleteSnapshot(ctx, &ebs.CompleteSnapshotInput{
		SnapshotId:                aws.String(snapshot),
		ChangedBlocksCount:        aws.Int32(blocks.count),
		Checksum:                  aws.String(blocks.checksum),
		ChecksumAlgorithm:         ebstypes.ChecksumAlgorithmChecksumAlgorithmSha256,
		ChecksumAggregationMethod: ebstypes.ChecksumAggregationMethodChecksumAggregationLinear,
	})
	if err != nil {
		return i.fail(fmt.Errorf("complete the snapshot %s: %w", snapshot, err))
	}
	return nil
}

// waitCompleted waits until EC2 reports the snapshot as completed: an image can only be
// registered from a completed snapshot.
func (i imageImport) waitCompleted(ctx context.Context, snapshot string) error {
	done, err := i.poll(ctx, snapshotTries, func() (bool, error) {
		out, err := i.ec2.DescribeSnapshots(ctx, &ec2.DescribeSnapshotsInput{
			SnapshotIds: []string{snapshot}})
		if err != nil {
			return false, i.fail(fmt.Errorf("look at the snapshot %s: %w", snapshot, err))
		}
		if len(out.Snapshots) != 1 {
			return false, fmt.Errorf("EC2 gave %d snapshots for %s, not one", len(out.Snapshots),
				snapshot)
		}
		state := out.Snapshots[0].State
		if state == ec2types.SnapshotStateError {
			return false, fmt.Errorf("AWS put the snapshot %s in the state error: %s", snapshot,
				aws.ToString(out.Snapshots[0].StateMessage))
		}
		return state == ec2types.SnapshotStateCompleted, nil
	})
	if err != nil {
		return err
	}
	if !done {
		return fmt.Errorf("the snapshot %s is not completed after 30 minutes", snapshot)
	}
	return nil
}

// register registers the snapshot as an arm64 image with the tags, as ops does, but with
// gp3 where ops gives gp2: the root device /dev/sda1 of gp3, deleted with the instance, and
// ENA. An arm64 image boots with UEFI. The launch template of the core also names gp3 for
// /dev/sda1, so an image that ops made gives the core a gp3 volume too.
func (i imageImport) register(ctx context.Context, name, snapshot string,
	tags map[string]string) (string, error) {
	out, err := i.ec2.RegisterImage(ctx, &ec2.RegisterImageInput{
		Name:         aws.String(name + "-" + time.Now().UTC().Format("20060102T150405Z")),
		Architecture: ec2types.ArchitectureValuesArm64,
		BlockDeviceMappings: []ec2types.BlockDeviceMapping{{
			DeviceName: aws.String(rootDevice),
			Ebs: &ec2types.EbsBlockDevice{DeleteOnTermination: aws.Bool(true),
				SnapshotId: aws.String(snapshot), VolumeType: ec2types.VolumeTypeGp3},
		}},
		Description:        aws.String("nanos image " + name),
		RootDeviceName:     aws.String(rootDevice),
		VirtualizationType: aws.String("hvm"),
		EnaSupport:         aws.Bool(true),
		TagSpecifications: []ec2types.TagSpecification{{ResourceType: ec2types.ResourceTypeImage,
			Tags: ec2Tags(tags)}},
	})
	if err != nil {
		return "", i.fail(fmt.Errorf("register the image %s of the snapshot %s: %w", name,
			snapshot, err))
	}
	id := aws.ToString(out.ImageId)
	if !imageIDPattern.MatchString(id) {
		return "", fmt.Errorf("EC2 registered the image %q, which is not an image ID", id)
	}
	return id, nil
}

// deleteSnapshot deletes a snapshot. A snapshot that is gone counts as deleted. When AWS
// refuses the deletion, it returns the answer of AWS and keeps the snapshot. A failure of
// the call itself, or of the sign-in, is an error.
func (i imageImport) deleteSnapshot(ctx context.Context, id string) (string, error) {
	_, err := i.ec2.DeleteSnapshot(ctx, &ec2.DeleteSnapshotInput{SnapshotId: aws.String(id)})
	if err == nil || apiCode(err) == "InvalidSnapshot.NotFound" {
		return "", nil
	}
	if failure := i.fail(err); errors.Is(failure, ErrNeedsLogin) || apiCode(err) == "" {
		return "", fmt.Errorf("delete the snapshot %s: %w", id, failure)
	}
	var refusal smithy.APIError
	errors.As(err, &refusal)
	return refusal.ErrorCode() + ", " + refusal.ErrorMessage(), nil
}

func ebsTags(tags map[string]string) []ebstypes.Tag {
	list := []ebstypes.Tag{}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		list = append(list, ebstypes.Tag{Key: aws.String(key), Value: aws.String(tags[key])})
	}
	return list
}

func ec2Tags(tags map[string]string) []ec2types.Tag {
	list := []ec2types.Tag{}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		list = append(list, ec2types.Tag{Key: aws.String(key), Value: aws.String(tags[key])})
	}
	return list
}
