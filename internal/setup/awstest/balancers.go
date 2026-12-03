package awstest

import (
	"encoding/xml"
	"fmt"
	"maps"
	"slices"
)

// TargetGroup is a target group of Elastic Load Balancing as DescribeTargetGroups lists it.
type TargetGroup struct {
	Region string
	ARN    string
	VPC    string
	Tags   map[string]string
}

func (a *Account) describeTargetGroups(req *request) (any, error) {
	type group struct {
		ARN string `xml:"TargetGroupArn"`
		VPC string `xml:"VpcId"`
	}
	found := []group{}
	for _, one := range a.TargetGroupList {
		if inRegion(one.Region, req.Region) {
			found = append(found, group{ARN: one.ARN, VPC: one.VPC})
		}
	}
	items, next, err := page(found, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName xml.Name `xml:"DescribeTargetGroupsResponse"`
		Groups  []group  `xml:"DescribeTargetGroupsResult>TargetGroups>member"`
		Next    string   `xml:"DescribeTargetGroupsResult>NextMarker,omitempty"`
	}{Groups: items, Next: next}, err
}

// describeBalancerTags answers the tags of load balancers and target groups by their ARNs.
func (a *Account) describeBalancerTags(req *request) (any, error) {
	tags := map[string]map[string]string{}
	for _, one := range a.LoadBalancers {
		tags[one.ARN] = one.Tags
	}
	for _, one := range a.TargetGroupList {
		tags[one.ARN] = one.Tags
	}
	type tag struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	}
	type description struct {
		ARN  string `xml:"ResourceArn"`
		Tags []tag  `xml:"Tags>member"`
	}
	answer := []description{}
	for index := 1; ; index++ {
		arn := req.Params.Get(fmt.Sprintf("ResourceArns.member.%d", index))
		if arn == "" {
			break
		}
		values, found := tags[arn]
		if !found {
			return nil, &Error{Code: "LoadBalancerNotFound", Message: arn + " not found"}
		}
		one := description{ARN: arn}
		for _, key := range slices.Sorted(maps.Keys(values)) {
			one.Tags = append(one.Tags, tag{Key: key, Value: values[key]})
		}
		answer = append(answer, one)
	}
	return struct {
		XMLName      xml.Name      `xml:"DescribeTagsResponse"`
		Descriptions []description `xml:"DescribeTagsResult>TagDescriptions>member"`
	}{Descriptions: answer}, nil
}
