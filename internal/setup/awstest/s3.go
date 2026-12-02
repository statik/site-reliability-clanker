package awstest

import (
	"encoding/xml"
	"net/http"
	"regexp"
	"slices"
)

// Bucket is an S3 bucket. Buckets have one namespace for all accounts.
type Bucket struct {
	Name   string
	Region string
	// Foreign says that another account owns the bucket, so each call is refused.
	Foreign bool
	// Tags are the tags of the bucket; nil is a bucket without a tag set.
	Tags map[string]string
	// Objects are the keys of the objects of the bucket.
	Objects []string
}

// s3Routes are the calls of S3 in the path style, which the SDK uses at an endpoint of the
// environment.
var s3Routes = []route{
	{method: http.MethodHead, path: regexp.MustCompile(`^/(?P<Bucket>[a-z0-9.-]+)/?$`),
		service: "s3", operation: "HeadBucket"},
	{method: http.MethodGet, path: regexp.MustCompile(`^/(?P<Bucket>[a-z0-9.-]+)/?$`),
		query: "tagging", service: "s3", operation: "GetBucketTagging"},
	{method: http.MethodHead, path: regexp.MustCompile(`^/(?P<Bucket>[a-z0-9.-]+)/(?P<Key>.+)$`),
		service: "s3", operation: "HeadObject"},
}

func init() {
	register("s3", map[string]handler{
		"HeadBucket":       (*Account).headBucket,
		"GetBucketTagging": (*Account).getBucketTagging,
		"HeadObject":       (*Account).headObject,
	})
}

// bucket finds a bucket that a call may use in its region: a bucket of another account is
// refused, and a bucket of another region answers with its region.
func (a *Account) bucket(req *request) (Bucket, error) {
	name := req.Params.Get("Bucket")
	for _, bucket := range a.Buckets {
		switch {
		case bucket.Name != name:
			continue
		case bucket.Foreign:
			return bucket, &Error{Status: http.StatusForbidden, Code: "AccessDenied",
				Message: "Access Denied"}
		case !inRegion(bucket.Region, req.Region):
			return bucket, &Error{Status: http.StatusMovedPermanently,
				Code: "PermanentRedirect", Message: "The bucket is in another region",
				Header: map[string]string{"X-Amz-Bucket-Region": bucket.Region}}
		}
		return bucket, nil
	}
	return Bucket{}, &Error{Status: http.StatusNotFound, Code: "NoSuchBucket",
		Message: "The specified bucket does not exist"}
}

func (a *Account) headBucket(req *request) (any, error) {
	bucket, err := a.bucket(req)
	if err != nil {
		return nil, err
	}
	return headers{"X-Amz-Bucket-Region": bucket.Region}, nil
}

func (a *Account) getBucketTagging(req *request) (any, error) {
	bucket, err := a.bucket(req)
	if err != nil {
		return nil, err
	}
	if bucket.Tags == nil {
		return nil, &Error{Status: http.StatusNotFound, Code: "NoSuchTagSet",
			Message: "The TagSet does not exist"}
	}
	type tag struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	}
	tags := []tag{}
	for _, key := range sortedKeys(bucket.Tags) {
		tags = append(tags, tag{Key: key, Value: bucket.Tags[key]})
	}
	return struct {
		XMLName xml.Name `xml:"Tagging"`
		Tags    []tag    `xml:"TagSet>Tag"`
	}{Tags: tags}, nil
}

func (a *Account) headObject(req *request) (any, error) {
	bucket, err := a.bucket(req)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(bucket.Objects, req.Params.Get("Key")) {
		return nil, &Error{Status: http.StatusNotFound, Code: "NotFound", Message: "Not Found"}
	}
	return headers{"Content-Length": "0"}, nil
}
