package awstest

import (
	"encoding/xml"
	"slices"
)

// Image is a machine image of the account with the snapshot of its root volume.
type Image struct {
	Region     string
	ID         string
	Name       string
	SnapshotID string
	Tags       map[string]string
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
	})
}

// describeImages answers the images of the account. Each one is of the account, so the
// owner of a call does not filter.
func (a *Account) describeImages(req *request) (any, error) {
	given := filters(req.Params)
	if err := checkFilters(given, "image-id", "name", "tag:", "tag-key"); err != nil {
		return nil, err
	}
	ids := list(req.Params, "ImageId")
	type image struct {
		ID       string   `xml:"imageId"`
		Name     string   `xml:"name"`
		State    string   `xml:"imageState"`
		Snapshot string   `xml:"blockDeviceMapping>item>ebs>snapshotId"`
		Tags     []ec2Tag `xml:"tagSet>item"`
	}
	found := []image{}
	for _, one := range a.Images {
		if !inRegion(one.Region, req.Region) || !pass(given, "image-id", one.ID) ||
			!pass(given, "name", one.Name) || !passTags(given, one.Tags) ||
			(len(ids) > 0 && !slices.Contains(ids, one.ID)) {
			continue
		}
		found = append(found, image{ID: one.ID, Name: one.Name, State: "available",
			Snapshot: one.SnapshotID, Tags: ec2Tags(one.Tags)})
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"DescribeImagesResponse"`
		Images    []image  `xml:"imagesSet>item"`
		NextToken string   `xml:"nextToken,omitempty"`
	}{Images: items, NextToken: next}, err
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
