package awstest

import (
	"cmp"
	"encoding/xml"
	"slices"
	"strconv"
)

func init() {
	register("ec2", map[string]handler{
		"DescribeSecurityGroups": (*Account).describeSecurityGroups,
		"RunInstances":           (*Account).runInstances,
	})
}

func (a *Account) describeSecurityGroups(req *request) (any, error) {
	given := filters(req.Params)
	if err := checkFilters(given, "vpc-id", "owner-id", "tag:", "tag-key"); err != nil {
		return nil, err
	}
	ids := list(req.Params, "GroupId")
	type group struct {
		ID    string   `xml:"groupId"`
		Name  string   `xml:"groupName"`
		VPC   string   `xml:"vpcId"`
		Owner string   `xml:"ownerId"`
		Tags  []ec2Tag `xml:"tagSet>item"`
	}
	found := []group{}
	for _, one := range a.SecurityGroups {
		owner := cmp.Or(one.Owner, a.accountID())
		if !inRegion(one.Region, req.Region) || !pass(given, "vpc-id", one.VPC) ||
			!pass(given, "owner-id", owner) || !passTags(given, one.Tags) ||
			(len(ids) > 0 && !slices.Contains(ids, one.ID)) {
			continue
		}
		found = append(found, group{ID: one.ID, Name: one.Name, VPC: one.VPC, Owner: owner,
			Tags: ec2Tags(one.Tags)})
	}
	if len(found) < len(ids) {
		return nil, &Error{Code: "InvalidGroup.NotFound",
			Message: "The security group does not exist"}
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"DescribeSecurityGroupsResponse"`
		Groups    []group  `xml:"securityGroupInfo>item"`
		NextToken string   `xml:"nextToken,omitempty"`
	}{Groups: items, NextToken: next}, err
}

// runInstances answers a dry run of a launch. It starts nothing: a launch that is not a
// dry run is refused.
func (a *Account) runInstances(req *request) (any, error) {
	if req.Params.Get("DryRun") != "true" {
		return nil, &Error{Code: "UnsupportedOperation",
			Message: "the stand-in launches nothing: use a dry run"}
	}
	if err := a.launchPlace(req); err != nil {
		return nil, err
	}
	for _, key := range a.RequiredTags {
		if !taggedOnLaunch(req, "instance", key) || !taggedOnLaunch(req, "volume", key) {
			return nil, &Error{Status: 403, Code: "UnauthorizedOperation", Message: "You are " +
				"not authorized to perform this operation. User: arn:aws:sts::" +
				a.accountID() + ":assumed-role/Operator/fixture is not authorized to " +
				"perform: ec2:RunInstances with an explicit deny in a service control " +
				"policy. Encoded authorization failure message: " + a.EncodedRefusal}
		}
	}
	return nil, &Error{Status: 412, Code: "DryRunOperation",
		Message: "Request would have succeeded, but DryRun flag is set."}
}

// launchPlace refuses a launch that has no place: no subnet and no default network
// (NoDefaultVPC), or a subnet of a network of another account without a group of this account,
// whose default group belongs to its owner.
func (a *Account) launchPlace(req *request) error {
	subnet := req.Params.Get("SubnetId")
	if subnet == "" && a.NoDefaultVPC {
		return &Error{Code: "VPCIdNotSpecified", Message: "No default VPC for this user"}
	}
	if subnet == "" {
		return nil
	}
	for _, one := range a.Subnets {
		if one.ID != subnet {
			continue
		}
		vpc := a.vpc(one.VPC)
		if vpc.Owner != "" && vpc.Owner != a.accountID() &&
			len(list(req.Params, "SecurityGroupId")) == 0 {
			return &Error{Code: "InvalidParameterCombination", Message: "You do not have " +
				"access to a default security group in VPC " + vpc.ID}
		}
		return nil
	}
	return &Error{Code: "InvalidSubnetID.NotFound", Message: "The subnet ID '" + subnet +
		"' does not exist"}
}

// vpc returns the network of the account with an ID, or one with that ID alone.
func (a *Account) vpc(id string) VPC {
	for _, one := range a.VPCs {
		if one.ID == id {
			return one
		}
	}
	return VPC{ID: id}
}

// taggedOnLaunch reports whether a launch gives a resource type a tag with a key.
func taggedOnLaunch(req *request, resource, key string) bool {
	for index := 1; ; index++ {
		prefix := "TagSpecification." + strconv.Itoa(index)
		kind := req.Params.Get(prefix + ".ResourceType")
		if kind == "" {
			return false
		}
		if kind != resource {
			continue
		}
		for tag := 1; req.Params.Has(prefix + ".Tag." + strconv.Itoa(tag) + ".Key"); tag++ {
			if req.Params.Get(prefix+".Tag."+strconv.Itoa(tag)+".Key") == key {
				return true
			}
		}
	}
}
