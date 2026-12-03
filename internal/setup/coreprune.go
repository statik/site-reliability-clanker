package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// keptImageCount is the number of machine images of the core that the pruning keeps: the
// image that runs and the image that passed the health check before it, for a rollback.
const keptImageCount = 2

// envImage is a machine image of the core of the environment in the account: Name is its
// tag Name, AMI the name that EC2 registered.
type envImage struct {
	Image
	AMI string
}

// imageOfEnv reports whether an image of this account is one that the installer registered
// for the environment env: its name starts with clanker-<env>- and its tag clanker_env is
// env. The tag tells the environment prod apart from prod-eu, whose images also start with
// clanker-prod-.
func imageOfEnv(amiName string, tags map[string]string, env string) bool {
	return strings.HasPrefix(amiName, "clanker-"+env+"-") && tags[planTagKey] == env
}

// environmentImages returns the machine images of the core of the environment: the images
// that this account owns, with the name clanker-<env>- and the tag of the environment.
func (a AWS) environmentImages(ctx context.Context, client *ec2.Client) ([]envImage,
	error) {
	found := []envImage{}
	pages := ec2.NewDescribeImagesPaginator(client, &ec2.DescribeImagesInput{
		Owners: []string{"self"}, Filters: []ec2types.Filter{
			ec2Filter("name", "clanker-"+a.Env+"-*"), ec2Filter("tag:"+planTagKey, a.Env)}})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("look for the images of %s: %w", a.Env, a.sdkFailure(err))
		}
		for _, image := range page.Images {
			name, tags := aws.ToString(image.Name), tagsOf(image.Tags)
			if !imageOfEnv(name, tags, a.Env) {
				continue
			}
			one := envImage{Image: Image{ID: aws.ToString(image.ImageId), Name: tags["Name"]},
				AMI: name}
			if len(image.BlockDeviceMappings) > 0 && image.BlockDeviceMappings[0].Ebs != nil {
				one.SnapshotID = aws.ToString(image.BlockDeviceMappings[0].Ebs.SnapshotId)
			}
			found = append(found, one)
		}
	}
	return found, nil
}

// keptImages returns the images that the pruning keeps: current, then the images of
// checked that the account still holds, the latest first, keptImageCount in all.
func keptImages(current string, checked []string, held map[string]bool) []string {
	kept := []string{current}
	for _, id := range checked {
		if len(kept) == keptImageCount {
			break
		}
		if id != current && held[id] && !slices.Contains(kept, id) {
			kept = append(kept, id)
		}
	}
	return kept
}

// pruneImages runs after the core passed its health check. It keeps the image of the core
// that runs and the image that passed the check before it, for a rollback, and removes the
// older images of the environment with their snapshots. It touches no image of another
// environment or of another owner. A failure only warns: the core runs, and the next run
// or the removal tries again.
func (r *installRun) pruneImages(ctx context.Context) error {
	current := r.record.Applied.CoreImage
	if current == "" {
		r.log("The record names no image of the core that runs, so the installer removes " +
			"no image.")
		return nil
	}
	client, images, err := r.imagesToPrune(ctx)
	if err != nil {
		r.log("The old images of the core were not removed: %v. The run goes on; the next "+
			"run tries again.", err)
		return nil
	}
	held := map[string]bool{}
	for _, image := range images {
		held[image.ID] = true
	}
	if !held[current] {
		r.log("The image %s of the core that runs is not among the images of %s with its "+
			"name and its tag, so the installer removes no image.", current, r.in.Env)
		return nil
	}
	kept := keptImages(current, r.record.CheckedImages, held)
	r.record.CheckedImages = kept
	if err := r.save(); err != nil {
		return err
	}
	if len(kept) < keptImageCount {
		r.log("The image %s of the core runs. No earlier image of %s passed the health "+
			"check, so the installer removes no image.", current, r.in.Env)
		return nil
	}
	return r.removeOldImages(ctx, client, images, kept)
}

// imagesToPrune deletes the snapshots that an earlier pruning left, and returns the client
// of EC2 and the images of the environment.
func (r *installRun) imagesToPrune(ctx context.Context) (*ec2.Client, []envImage, error) {
	client, err := sdkClient(ctx, r.aws, "", newEC2)
	if err != nil {
		return nil, nil, err
	}
	if err := r.retryPrunedSnapshots(ctx, client); err != nil {
		return nil, nil, err
	}
	images, err := r.aws.environmentImages(ctx, client)
	return client, images, err
}

// removeOldImages removes each image that kept does not name, and prints what it removed.
func (r *installRun) removeOldImages(ctx context.Context, client *ec2.Client,
	images []envImage, kept []string) error {
	r.log("The image %s of the core runs, and %s ran before it: both stay, for a rollback.",
		kept[0], kept[1])
	removed, failed := 0, 0
	for _, image := range images {
		if slices.Contains(kept, image.ID) {
			continue
		}
		err := r.removeOldImage(ctx, client, image)
		if saveErr := r.save(); saveErr != nil {
			return saveErr
		}
		if err != nil {
			failed++
			r.log("The image %s (%s) was not removed: %v. The run goes on; the next run or "+
				"the removal tries again.", image.ID, image.AMI, err)
			continue
		}
		removed++
		r.log("Removed the image %s (%s) and its snapshot %s.", image.ID, image.AMI,
			image.SnapshotID)
	}
	r.log("Removed %d older images of the core of %s with their snapshots; %d failed.",
		removed, r.in.Env, failed)
	return nil
}

// removeOldImage deregisters an image and deletes its snapshot, and drops the image from
// the record. A snapshot that is not deleted goes into the record as a pruned snapshot,
// which the next run and the removal delete.
func (r *installRun) removeOldImage(ctx context.Context, client *ec2.Client,
	image envImage) error {
	if !imageIDPattern.MatchString(image.ID) || !snapshotIDPattern.MatchString(image.SnapshotID) {
		return fmt.Errorf("the image has the ID %q and the snapshot %q, which are not valid",
			image.ID, image.SnapshotID)
	}
	if err := r.aws.deregisterImage(ctx, client, image.Image); err != nil {
		return err
	}
	r.record.Images = slices.DeleteFunc(r.record.Images, func(held recordedImage) bool {
		return held.ID == image.ID
	})
	snapshots := imageImport{ec2: client, fail: r.aws.sdkFailure}
	refusal, err := snapshots.deleteSnapshot(ctx, image.SnapshotID)
	if err == nil && refusal == "" {
		return nil
	}
	r.record.PrunedSnapshots = append(r.record.PrunedSnapshots, image.SnapshotID)
	if err == nil {
		err = errors.New(refusal)
	}
	return fmt.Errorf("the image is deregistered, and its snapshot %s is not deleted: %w",
		image.SnapshotID, err)
}

// retryPrunedSnapshots deletes the snapshots that an earlier pruning left. A snapshot that
// AWS does not delete again only warns, and stays in the record.
func (r *installRun) retryPrunedSnapshots(ctx context.Context, client *ec2.Client) error {
	kept, err := r.deletePrunedSnapshots(ctx, client)
	if len(kept) > 0 && err == nil {
		r.log("The snapshots %s of removed images of the core stay, for the reason in the "+
			"log. The next run tries again.", strings.Join(kept, ", "))
	}
	return err
}

// deletePrunedSnapshots deletes the pruned snapshots of the record, and returns the ones
// that AWS did not delete. An error is a failure of the sign-in, of a call or of the
// record.
func (r *installRun) deletePrunedSnapshots(ctx context.Context, client *ec2.Client) (
	[]string, error) {
	if len(r.record.PrunedSnapshots) == 0 {
		return nil, nil
	}
	snapshots := imageImport{ec2: client, fail: r.aws.sdkFailure}
	kept := []string{}
	for _, id := range r.record.PrunedSnapshots {
		refusal, err := snapshots.deleteSnapshot(ctx, id)
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			r.log("AWS did not delete the snapshot %s of a removed image of the core: %s.", id,
				refusal)
			kept = append(kept, id)
			continue
		}
		r.log("Deleted the snapshot %s of a removed image of the core.", id)
	}
	r.record.PrunedSnapshots = kept
	return kept, r.save()
}
