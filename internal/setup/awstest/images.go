package awstest

import (
	"cmp"
	"encoding/xml"
	"maps"
	"slices"
	"strconv"
)

// Image is a machine image of the account with the snapshot of its root volume. Owner is
// the account that owns it, when another account shares it with this one: a call with the
// owner self does not see it.
type Image struct {
	Region     string
	ID         string
	Name       string
	SnapshotID string
	// VolumeType is the type of the root volume in the mapping of the image. Empty means gp3.
	VolumeType string
	Tags       map[string]string
	Owner      string
}

// Snapshot is an EBS snapshot of the account.
type Snapshot struct {
	Region string
	ID     string
	Tags   map[string]string
}

func init() {
	register("ec2", map[string]handler{
		"DescribeImages":    (*Account).describeImages,
		"DescribeSnapshots": (*Account).describeSnapshots,
		"CreateTags":        (*Account).createTags,
		"DeregisterImage":   (*Account).deregisterImage,
		"DeleteSnapshot":    (*Account).deleteSnapshot,
	})
}

// describeImages answers the images that the account owns or that another account shares
// with it. The owner self of a call leaves out the shared ones.
func (a *Account) describeImages(req *request) (any, error) {
	given := filters(req.Params)
	if err := checkFilters(given, "image-id", "name", "tag:", "tag-key"); err != nil {
		return nil, err
	}
	ids, owners := list(req.Params, "ImageId"), list(req.Params, "Owner")
	type image struct {
		ID       string   `xml:"imageId"`
		Name     string   `xml:"name"`
		State    string   `xml:"imageState"`
		Snapshot string   `xml:"blockDeviceMapping>item>ebs>snapshotId"`
		Volume   string   `xml:"blockDeviceMapping>item>ebs>volumeType"`
		Tags     []ec2Tag `xml:"tagSet>item"`
	}
	found := []image{}
	for _, one := range a.Images {
		if !inRegion(one.Region, req.Region) || !imageMatches(one, given, ids, owners) {
			continue
		}
		volume := cmp.Or(one.VolumeType, "gp3")
		found = append(found, image{ID: one.ID, Name: one.Name, State: "available",
			Snapshot: one.SnapshotID, Volume: volume, Tags: ec2Tags(one.Tags)})
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"DescribeImagesResponse"`
		Images    []image  `xml:"imagesSet>item"`
		NextToken string   `xml:"nextToken,omitempty"`
	}{Images: items, NextToken: next}, err
}

// imageMatches reports whether an image passes the filters, the IDs and the owners of a
// call.
func imageMatches(one Image, given map[string][]string, ids, owners []string) bool {
	return pass(given, "image-id", one.ID) && pass(given, "name", one.Name) &&
		passTags(given, one.Tags) && (len(ids) == 0 || slices.Contains(ids, one.ID)) &&
		ownedBy(one, owners)
}

// ownedBy reports whether an image has one of the owners of a call: self or an account ID.
// A call without an owner sees every image.
func ownedBy(one Image, owners []string) bool {
	if len(owners) == 0 {
		return true
	}
	if one.Owner == "" {
		return slices.Contains(owners, "self")
	}
	return slices.Contains(owners, one.Owner)
}

// describeSnapshots answers the snapshots of the account.
func (a *Account) describeSnapshots(req *request) (any, error) {
	given := filters(req.Params)
	if err := checkFilters(given, "snapshot-id", "tag:", "tag-key"); err != nil {
		return nil, err
	}
	ids := list(req.Params, "SnapshotId")
	type snapshot struct {
		ID    string   `xml:"snapshotId"`
		State string   `xml:"status"`
		Tags  []ec2Tag `xml:"tagSet>item"`
	}
	found := []snapshot{}
	for _, one := range a.Snapshots {
		if !inRegion(one.Region, req.Region) || !pass(given, "snapshot-id", one.ID) ||
			!passTags(given, one.Tags) || (len(ids) > 0 && !slices.Contains(ids, one.ID)) {
			continue
		}
		found = append(found, snapshot{ID: one.ID, State: "completed",
			Tags: ec2Tags(one.Tags)})
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name   `xml:"DescribeSnapshotsResponse"`
		Snapshots []snapshot `xml:"snapshotSet>item"`
		NextToken string     `xml:"nextToken,omitempty"`
	}{Snapshots: items, NextToken: next}, err
}

// createTags gives images and snapshots of the region the tags of the call. It refuses
// the call when one of them does not exist, and then tags nothing.
func (a *Account) createTags(req *request) (any, error) {
	tags := map[string]string{}
	for index := 1; ; index++ {
		prefix := "Tag." + strconv.Itoa(index)
		key, found := req.Params[prefix+".Key"]
		if !found {
			break
		}
		tags[key[0]] = req.Params.Get(prefix + ".Value")
	}
	targets := []map[string]string{}
	for _, id := range list(req.Params, "ResourceId") {
		target, found := a.tagsOf(id, req.Region)
		if !found {
			return nil, &Error{Code: "InvalidID", Message: "The ID '" + id + "' is not valid"}
		}
		targets = append(targets, target)
	}
	for _, target := range targets {
		maps.Copy(target, tags)
	}
	return done("CreateTagsResponse"), nil
}

// tagsOf returns the tags of an image or a snapshot of the region, which it makes when the
// resource has none.
func (a *Account) tagsOf(id, region string) (map[string]string, bool) {
	for index := range a.Images {
		if one := &a.Images[index]; one.ID == id && inRegion(one.Region, region) {
			return tagMap(&one.Tags), true
		}
	}
	for index := range a.Snapshots {
		if one := &a.Snapshots[index]; one.ID == id && inRegion(one.Region, region) {
			return tagMap(&one.Tags), true
		}
	}
	return nil, false
}

// tagMap returns the tags of a resource, which it makes when the resource has none.
func tagMap(tags *map[string]string) map[string]string {
	if *tags == nil {
		*tags = map[string]string{}
	}
	return *tags
}

func (a *Account) deregisterImage(req *request) (any, error) {
	id := req.Params.Get("ImageId")
	at := slices.IndexFunc(a.Images, func(one Image) bool {
		return one.ID == id && inRegion(one.Region, req.Region)
	})
	if at < 0 {
		return nil, &Error{Code: "InvalidAMIID.NotFound",
			Message: "The image id '[" + id + "]' does not exist"}
	}
	a.Images = slices.Delete(a.Images, at, at+1)
	return done("DeregisterImageResponse"), nil
}

func (a *Account) deleteSnapshot(req *request) (any, error) {
	id := req.Params.Get("SnapshotId")
	at := slices.IndexFunc(a.Snapshots, func(one Snapshot) bool {
		return one.ID == id && inRegion(one.Region, req.Region)
	})
	if at < 0 {
		return nil, &Error{Code: "InvalidSnapshot.NotFound",
			Message: "The snapshot '" + id + "' does not exist."}
	}
	a.Snapshots = slices.Delete(a.Snapshots, at, at+1)
	return done("DeleteSnapshotResponse"), nil
}

// done is the answer of an EC2 call that changes something and returns no data.
func done(name string) any {
	return struct {
		XMLName xml.Name
		Return  bool `xml:"return"`
	}{XMLName: xml.Name{Local: name}, Return: true}
}
