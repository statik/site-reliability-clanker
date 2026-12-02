package awstest

import (
	"encoding/xml"
	"slices"
	"strconv"
)

func init() {
	register("ec2", map[string]handler{
		"CreateSecurityGroup":           (*Account).createSecurityGroup,
		"AuthorizeSecurityGroupIngress": (*Account).authorizeIngress,
		"DeleteSecurityGroup":           (*Account).deleteSecurityGroup,
	})
}

// createSecurityGroup creates a security group in a network, with the tags of the call.
func (a *Account) createSecurityGroup(req *request) (any, error) {
	name := req.Params.Get("GroupName")
	for _, one := range a.SecurityGroups {
		if one.Name == name && one.VPC == req.Params.Get("VpcId") {
			return nil, &Error{Code: "InvalidGroup.Duplicate",
				Message: "The security group '" + name + "' already exists"}
		}
	}
	tags := map[string]string{}
	for index := 1; req.Params.Has("TagSpecification.1.Tag." + strconv.Itoa(index) + ".Key"); index++ {
		prefix := "TagSpecification.1.Tag." + strconv.Itoa(index)
		tags[req.Params.Get(prefix+".Key")] = req.Params.Get(prefix + ".Value")
	}
	id := "sg-0f1c7e" + strconv.Itoa(1000+len(a.SecurityGroups))
	a.SecurityGroups = append(a.SecurityGroups, SecurityGroup{Region: req.Region, ID: id,
		Name: name, VPC: req.Params.Get("VpcId"), Tags: tags})
	return struct {
		XMLName xml.Name `xml:"CreateSecurityGroupResponse"`
		ID      string   `xml:"groupId"`
	}{ID: id}, nil
}

// groupIndex returns the index of the security group of a call, or a refusal.
func (a *Account) groupIndex(req *request) (int, error) {
	id := req.Params.Get("GroupId")
	index := slices.IndexFunc(a.SecurityGroups, func(one SecurityGroup) bool {
		return one.ID == id
	})
	if index < 0 {
		return -1, &Error{Code: "InvalidGroup.NotFound",
			Message: "The security group '" + id + "' does not exist"}
	}
	return index, nil
}

// authorizeIngress records the address ranges and the groups that a rule of a group
// admits, each as its range or group and its ports.
func (a *Account) authorizeIngress(req *request) (any, error) {
	index, err := a.groupIndex(req)
	if err != nil {
		return nil, err
	}
	for rule := 1; req.Params.Has("IpPermissions." + strconv.Itoa(rule) + ".IpProtocol"); rule++ {
		prefix := "IpPermissions." + strconv.Itoa(rule)
		ports := req.Params.Get(prefix+".FromPort") + "-" + req.Params.Get(prefix+".ToPort")
		for _, source := range append(itemFields(req, prefix+".IpRanges", "CidrIp"),
			itemFields(req, prefix+".Groups", "GroupId")...) {
			a.SecurityGroups[index].Ingress = append(a.SecurityGroups[index].Ingress,
				source+" "+ports)
		}
	}
	return struct {
		XMLName xml.Name `xml:"AuthorizeSecurityGroupIngressResponse"`
		Return  bool     `xml:"return"`
	}{Return: true}, nil
}

// itemFields returns one field of each item of a list of the EC2 query protocol, such as
// IpRanges.1.CidrIp and IpRanges.2.CidrIp.
func itemFields(req *request, name, field string) []string {
	items := []string{}
	for index := 1; req.Params.Has(name + "." + strconv.Itoa(index) + "." + field); index++ {
		items = append(items, req.Params.Get(name+"."+strconv.Itoa(index)+"."+field))
	}
	return items
}

// deleteSecurityGroup deletes a security group.
func (a *Account) deleteSecurityGroup(req *request) (any, error) {
	index, err := a.groupIndex(req)
	if err != nil {
		return nil, err
	}
	a.SecurityGroups = slices.Delete(a.SecurityGroups, index, index+1)
	return struct {
		XMLName xml.Name `xml:"DeleteSecurityGroupResponse"`
		Return  bool     `xml:"return"`
	}{Return: true}, nil
}
