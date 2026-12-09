package setup

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// ourImage returns the image of the release v0.<n>.0 of the environment prod, as the
// installer registers it, with its snapshot.
func ourImage(n int) (awstest.Image, awstest.Snapshot) {
	name := fmt.Sprintf("clanker-prod-v0-%d-0", n)
	image := awstest.Image{ID: fmt.Sprintf("ami-0a%015d", n),
		Name: name + "-20261201T000000Z", SnapshotID: fmt.Sprintf("snap-0a%015d", n),
		Tags: map[string]string{"Name": name, planTagKey: "prod"}}
	return image, awstest.Snapshot{ID: image.SnapshotID, Tags: maps.Clone(image.Tags)}
}

// lookAlikes are images of a shared account that are not of the environment prod, each
// with its snapshot: one of the environment prod-eu, one with the name and no tag, one with
// the tag and another name, and one with the name and the tag that another account owns.
func lookAlikes() ([]awstest.Image, []awstest.Snapshot) {
	images := []awstest.Image{
		{ID: "ami-0b000000000000001", Name: "clanker-prod-eu-v0-1-0-20261201T000000Z",
			Tags: map[string]string{"Name": "clanker-prod-eu-v0-1-0", planTagKey: "prod-eu"}},
		{ID: "ami-0b000000000000002", Name: "clanker-prod-v0-0-9-20261101T000000Z",
			Tags: map[string]string{"Name": "clanker-prod-v0-0-9"}},
		{ID: "ami-0b000000000000003", Name: "team-base-image",
			Tags: map[string]string{"Name": "team-base-image", planTagKey: "prod"}},
		{ID: "ami-0b000000000000004", Name: "clanker-prod-v0-0-8-20261001T000000Z",
			Tags:  map[string]string{"Name": "clanker-prod-v0-0-8", planTagKey: "prod"},
			Owner: "444455556666"},
	}
	snapshots := []awstest.Snapshot{}
	for index := range images {
		images[index].SnapshotID = fmt.Sprintf("snap-0b%015d", index+1)
		snapshots = append(snapshots, awstest.Snapshot{ID: images[index].SnapshotID})
	}
	return images, snapshots
}

// pruneAccount starts an account with the images 1 to count of the environment prod and
// the look-alikes.
func pruneAccount(t *testing.T, count int) *awstest.Account {
	t.Helper()
	images, snapshots := lookAlikes()
	for n := 1; n <= count; n++ {
		image, snapshot := ourImage(n)
		images, snapshots = append(images, image), append(snapshots, snapshot)
	}
	return awstest.Start(t, &awstest.Account{Images: images, Snapshots: snapshots})
}

// pruneRun is a run of the environment prod after the health check of the core, which
// runs the image of release current. checked are the releases whose images passed the
// check before, the latest first. The record holds the images 1 to recorded.
func pruneRun(t *testing.T, current, recorded int, checked ...int) (*installRun, *[]string) {
	t.Helper()
	lines := []string{}
	run := &installRun{in: InstallInput{Env: "prod"}, home: stackHome{dir: t.TempDir()},
		aws: testAWS(), out: &lineWriter{send: func(line string) { lines = append(lines, line) }}}
	image, _ := ourImage(current)
	run.record.Applied.CoreImage = image.ID
	for _, n := range checked {
		image, _ := ourImage(n)
		run.record.CheckedImages = append(run.record.CheckedImages, image.ID)
	}
	for n := 1; n <= recorded; n++ {
		image, _ := ourImage(n)
		run.record.Images = append(run.record.Images, recordedImage{Image: Image{
			Name: image.Tags["Name"], ID: image.ID, SnapshotID: image.SnapshotID}})
	}
	return run, &lines
}

// prune runs the pruning, which never fails the run.
func prune(t *testing.T, run *installRun) {
	t.Helper()
	if err := run.pruneImages(context.Background()); err != nil {
		t.Fatalf("the pruning failed the run: %v", err)
	}
	run.out.Flush()
}

// heldIDs returns the IDs of the images and of the snapshots of the account.
func heldIDs(account *awstest.Account) ([]string, []string) {
	var images, snapshots []string
	account.Update(func(a *awstest.Account) {
		for _, image := range a.Images {
			images = append(images, image.ID)
		}
		for _, snapshot := range a.Snapshots {
			snapshots = append(snapshots, snapshot.ID)
		}
	})
	slices.Sort(images)
	slices.Sort(snapshots)
	return images, snapshots
}

// wantHeld checks that the account holds the look-alikes and the images of the releases
// kept, each with its snapshot, and nothing else.
func wantHeld(t *testing.T, account *awstest.Account, kept ...int) {
	t.Helper()
	images, snapshots := lookAlikes()
	wantImages, wantSnapshots := []string{}, []string{}
	for index := range images {
		wantImages = append(wantImages, images[index].ID)
		wantSnapshots = append(wantSnapshots, snapshots[index].ID)
	}
	for _, n := range kept {
		image, snapshot := ourImage(n)
		wantImages, wantSnapshots = append(wantImages, image.ID), append(wantSnapshots,
			snapshot.ID)
	}
	slices.Sort(wantImages)
	slices.Sort(wantSnapshots)
	heldImages, heldSnapshots := heldIDs(account)
	if !slices.Equal(heldImages, wantImages) || !slices.Equal(heldSnapshots, wantSnapshots) {
		t.Errorf("the account holds the images %q and the snapshots %q, want %q and %q",
			heldImages, heldSnapshots, wantImages, wantSnapshots)
	}
}

func checkList(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// imageIDs returns the IDs of the images of releases.
func imageIDs(releases ...int) []string {
	ids := []string{}
	for _, n := range releases {
		image, _ := ourImage(n)
		ids = append(ids, image.ID)
	}
	return ids
}

func TestPruningKeepsTheImageThatRunsAndTheOneBeforeIt(t *testing.T) {
	account := pruneAccount(t, 5)
	run, lines := pruneRun(t, 5, 5, 4)
	prune(t, run)
	wantHeld(t, account, 4, 5)
	checkList(t, "the images that passed the check", run.record.CheckedImages, imageIDs(5, 4))
	recorded := []string{}
	for _, image := range run.record.Images {
		recorded = append(recorded, image.ID)
	}
	checkList(t, "the recorded images", recorded, imageIDs(4, 5))
	log := strings.Join(*lines, "\n")
	for n := 1; n <= 3; n++ {
		image, snapshot := ourImage(n)
		checkText(t, "the log", log, fmt.Sprintf("Removed the image %s (%s) and its "+
			"snapshot %s.", image.ID, image.Name, snapshot.ID))
	}
	checkText(t, "the log", log, "Removed 3 older images of the core of prod with their "+
		"snapshots; 0 failed.", "The image "+imageIDs(5)[0]+" of the core runs, and "+
		imageIDs(4)[0]+" ran before it")
	for _, call := range account.Calls("ec2 DescribeImages") {
		if call.Params.Get("ImageId.1") == "" && call.Params.Get("Owner.1") != "self" {
			t.Errorf("a list of the images without the owner self: %v", call.Params)
		}
	}
	for _, call := range account.Calls("ec2 DeregisterImage", "ec2 DeleteSnapshot") {
		id := call.Params.Get("ImageId") + call.Params.Get("SnapshotId")
		if !strings.HasPrefix(id, "ami-0a") && !strings.HasPrefix(id, "snap-0a") {
			t.Errorf("the pruning touched %s, which is not of the environment", id)
		}
	}
}

// After a downgrade the image that runs is older than the image before it. Both stay.
func TestPruningAfterADowngradeKeepsTheNewerImageForTheWayBack(t *testing.T) {
	account := pruneAccount(t, 5)
	run, _ := pruneRun(t, 2, 0, 5, 4)
	prune(t, run)
	wantHeld(t, account, 2, 5)
	checkList(t, "the images that passed the check", run.record.CheckedImages, imageIDs(2, 5))
}

// Without an image that passed the check before, nothing tells which image a rollback
// needs, so every image stays.
func TestPruningKeepsEveryImageWithoutAnImageBefore(t *testing.T) {
	for name, checked := range map[string][]int{"none": nil, "gone": {7},
		"only the one that runs": {5}} {
		t.Run(name, func(t *testing.T) {
			account := pruneAccount(t, 5)
			run, lines := pruneRun(t, 5, 0, checked...)
			prune(t, run)
			wantHeld(t, account, 1, 2, 3, 4, 5)
			checkList(t, "the images that passed the check", run.record.CheckedImages,
				imageIDs(5))
			checkText(t, "the log", strings.Join(*lines, "\n"), "No earlier image of prod "+
				"passed the health check, so the installer removes no image.")
		})
	}
}

func TestPruningRemovesNothingWhenTheImageThatRunsIsNotOfTheEnvironment(t *testing.T) {
	account := pruneAccount(t, 3)
	run, lines := pruneRun(t, 9, 0, 3)
	prune(t, run)
	wantHeld(t, account, 1, 2, 3)
	if account.Called("ec2 DeregisterImage") {
		t.Error("the pruning deregistered an image")
	}
	checkText(t, "the log", strings.Join(*lines, "\n"), "is not among the images of prod "+
		"with its name and its tag, so the installer removes no image.")
}

// A failed call warns and the run goes on. A snapshot whose image is deregistered stays in
// the record, and the next run deletes it.
func TestAFailedRemovalWarnsAndTheNextRunFinishesIt(t *testing.T) {
	account := pruneAccount(t, 5)
	stuck, _ := ourImage(2)
	denied, _ := ourImage(3)
	account.Update(func(a *awstest.Account) {
		a.OnCall = func(call awstest.Call) error {
			switch {
			case call.Operation == "ec2 DeleteSnapshot" &&
				call.Params.Get("SnapshotId") == stuck.SnapshotID:
				return &awstest.Error{Code: "InvalidSnapshot.InUse",
					Message: "The snapshot is in use by another image"}
			case call.Operation == "ec2 DeregisterImage" &&
				call.Params.Get("ImageId") == denied.ID:
				return &awstest.Error{Status: 403, Code: "UnauthorizedOperation",
					Message: "You are not authorized to perform this operation."}
			}
			return nil
		}
	})
	run, lines := pruneRun(t, 5, 5, 4)
	prune(t, run)
	images, snapshots := heldIDs(account)
	if slices.Contains(images, stuck.ID) || !slices.Contains(snapshots, stuck.SnapshotID) ||
		!slices.Contains(images, denied.ID) || !slices.Contains(snapshots, denied.SnapshotID) {
		t.Errorf("the account holds %q and %q", images, snapshots)
	}
	checkList(t, "the pruned snapshots", run.record.PrunedSnapshots, []string{stuck.SnapshotID})
	checkText(t, "the log", strings.Join(*lines, "\n"), "The image "+stuck.ID+" ("+stuck.Name+
		") was not removed: the image is deregistered, and its snapshot "+stuck.SnapshotID+
		" is not deleted: InvalidSnapshot.InUse", "The image "+denied.ID+" ("+denied.Name+
		") was not removed: deregister the image "+denied.ID, "Removed 1 older images of "+
		"the core of prod with their snapshots; 2 failed.")
	account.Update(func(a *awstest.Account) { a.OnCall = nil })
	*lines = nil
	prune(t, run)
	wantHeld(t, account, 4, 5)
	checkSame(t, "the pruned snapshots", len(run.record.PrunedSnapshots), 0)
	checkText(t, "the log", strings.Join(*lines, "\n"), "Deleted the snapshot "+
		stuck.SnapshotID+" of a removed image of the core.")
}

func TestAPruningThatCannotListTheImagesWarnsAndRemovesNothing(t *testing.T) {
	account := pruneAccount(t, 3)
	account.Fail("ec2 DescribeImages", awstest.Error{Code: "UnauthorizedOperation", Status: 403,
		Message: "You are not authorized to perform this operation."})
	run, lines := pruneRun(t, 3, 0, 2)
	prune(t, run)
	wantHeld(t, account, 1, 2, 3)
	checkText(t, "the log", strings.Join(*lines, "\n"), "The old images of the core were "+
		"not removed: look for the images of prod")
}

func TestImageOfEnvNeedsTheNameAndTheTagOfTheEnvironment(t *testing.T) {
	tagged := map[string]string{planTagKey: "prod"}
	cases := []struct {
		name string
		tags map[string]string
		want bool
	}{
		{"clanker-prod-v0-5-0-20261201T000000Z", tagged, true},
		{"clanker-prod-eu-v0-5-0", map[string]string{planTagKey: "prod-eu"}, false},
		{"clanker-prod-v0-5-0", map[string]string{}, false},
		{"clanker-prod-v0-5-0", map[string]string{planTagKey: "prod-eu"}, false},
		{"team-clanker-prod-v0-5-0", tagged, false},
		{"clanker-production-v1", tagged, false},
		{"clanker-prod", tagged, false},
	}
	for _, c := range cases {
		if got := imageOfEnv(c.name, c.tags, "prod"); got != c.want {
			t.Errorf("imageOfEnv(%q, %v) = %v, want %v", c.name, c.tags, got, c.want)
		}
	}
}

// The removal deletes the snapshots that a pruning left, and fails when one stays.
func TestTheRemovalDeletesTheSnapshotsThatAPruningLeft(t *testing.T) {
	_, gone := ourImage(1)
	_, kept := ourImage(2)
	account := awstest.Start(t, &awstest.Account{Snapshots: []awstest.Snapshot{gone, kept}})
	account.Update(func(a *awstest.Account) {
		a.OnCall = func(call awstest.Call) error {
			if call.Params.Get("SnapshotId") == kept.ID {
				return &awstest.Error{Code: "InvalidSnapshot.InUse", Message: "in use"}
			}
			return nil
		}
	})
	run, _ := pruneRun(t, 3, 0)
	run.record.PrunedSnapshots = []string{gone.ID, kept.ID}
	err := run.removePrunedSnapshots(context.Background())
	if err == nil || !strings.Contains(err.Error(), "AWS did not delete the snapshots "+
		kept.ID+" of removed images") {
		t.Fatalf("err = %v, want the snapshot that stays", err)
	}
	checkList(t, "the pruned snapshots", run.record.PrunedSnapshots, []string{kept.ID})
	account.Update(func(a *awstest.Account) { a.OnCall = nil })
	if err := run.removePrunedSnapshots(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, snapshots := heldIDs(account); len(snapshots) != 0 {
		t.Errorf("the account holds the snapshots %q", snapshots)
	}
}
