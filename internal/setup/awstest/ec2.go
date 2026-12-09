package awstest

import (
	"cmp"
	"encoding/xml"
	"slices"
	"strings"
)

// VPC is a network of the account or one that another account shares with it.
type VPC struct {
	Region string
	ID     string
	CIDR   string
	// CIDRs are the other associated address ranges.
	CIDRs   []string
	Default bool
	// Owner is the account that owns the network, the account itself when empty.
	Owner string
	Tags  map[string]string
}

// Subnet is a subnet of a network.
type Subnet struct {
	Region string
	ID     string
	VPC    string
	CIDR   string
	Zone   string
	// Free is the number of free addresses.
	Free int
	Tags map[string]string
}

// RouteTable is a route table of a network with its default route.
type RouteTable struct {
	Region  string
	ID      string
	VPC     string
	Main    bool
	Subnets []string
	// Default is the route to 0.0.0.0/0, if the table has one.
	Default *Route
}

// Route is the target of a route: one of its IDs is set. State is active or blackhole.
type Route struct {
	Gateway     string
	NAT         string
	Transit     string
	Interface   string
	Instance    string
	Peering     string
	CoreNetwork string
	State       string
}

// Instance is an EC2 instance.
type Instance struct {
	Region string
	ID     string
	VPC    string
	// State is pending, running, stopping, stopped, shutting-down or terminated.
	State string
	// Reason and Message are the state reason, if EC2 gives one.
	Reason  string
	Message string
}

// Interface is a network interface.
type Interface struct {
	Region      string
	ID          string
	VPC         string
	Subnet      string
	IP          string
	Type        string
	Description string
	// Status is in-use or available.
	Status string
	Tags   map[string]string
}

// SecurityGroup is a security group of a network.
type SecurityGroup struct {
	Region string
	ID     string
	Name   string
	VPC    string
	// Owner is the account that owns the group, the account itself when empty.
	Owner string
	Tags  map[string]string
	// Ingress are the sources that its rules admit, each as an address range or a group
	// and its ports, such as "10.2.0.0/16 5432-5432".
	Ingress []string
}

func init() {
	register("ec2", map[string]handler{
		"DescribeRegions":           (*Account).describeRegions,
		"DescribeVpcs":              (*Account).describeVpcs,
		"DescribeSubnets":           (*Account).describeSubnets,
		"DescribeRouteTables":       (*Account).describeRouteTables,
		"DescribeInstances":         (*Account).describeInstances,
		"DescribeNetworkInterfaces": (*Account).describeNetworkInterfaces,
	})
}

type ec2Tag struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

// ec2Tags returns tags in the order of their keys.
func ec2Tags(tags map[string]string) []ec2Tag {
	keys := make([]string, 0, len(tags))
	for key := range tags {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	items := make([]ec2Tag, 0, len(keys))
	for _, key := range keys {
		items = append(items, ec2Tag{Key: key, Value: tags[key]})
	}
	return items
}

func (a *Account) describeRegions(req *request) (any, error) {
	type region struct {
		Name   string `xml:"regionName"`
		OptIn  string `xml:"optInStatus"`
		Domain string `xml:"regionEndpoint"`
	}
	answer := struct {
		XMLName xml.Name `xml:"DescribeRegionsResponse"`
		Regions []region `xml:"regionInfo>item"`
	}{}
	for _, name := range a.Regions {
		answer.Regions = append(answer.Regions, region{Name: name,
			OptIn: "opt-in-not-required", Domain: "ec2." + name + ".amazonaws.com"})
	}
	return answer, nil
}

func (a *Account) describeVpcs(req *request) (any, error) {
	given := filters(req.Params)
	if err := checkFilters(given, "vpc-id"); err != nil {
		return nil, err
	}
	type association struct {
		CIDR  string `xml:"cidrBlock"`
		State string `xml:"cidrBlockState>state"`
	}
	type vpc struct {
		ID           string        `xml:"vpcId"`
		Owner        string        `xml:"ownerId"`
		CIDR         string        `xml:"cidrBlock"`
		Default      bool          `xml:"isDefault"`
		Tags         []ec2Tag      `xml:"tagSet>item"`
		Associations []association `xml:"cidrBlockAssociationSet>item"`
	}
	found := []vpc{}
	for _, one := range a.VPCs {
		if !inRegion(one.Region, req.Region) || !pass(given, "vpc-id", one.ID) {
			continue
		}
		item := vpc{ID: one.ID, Owner: cmp.Or(one.Owner, a.accountID()), CIDR: one.CIDR,
			Default: one.Default, Tags: ec2Tags(one.Tags),
			Associations: []association{{CIDR: one.CIDR, State: "associated"}}}
		for _, cidr := range one.CIDRs {
			item.Associations = append(item.Associations, association{CIDR: cidr,
				State: "associated"})
		}
		found = append(found, item)
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"DescribeVpcsResponse"`
		VPCs      []vpc    `xml:"vpcSet>item"`
		NextToken string   `xml:"nextToken,omitempty"`
	}{VPCs: items, NextToken: next}, err
}

func (a *Account) describeSubnets(req *request) (any, error) {
	given := filters(req.Params)
	if err := checkFilters(given, "vpc-id"); err != nil {
		return nil, err
	}
	ids := list(req.Params, "SubnetId")
	type subnet struct {
		ID   string   `xml:"subnetId"`
		VPC  string   `xml:"vpcId"`
		CIDR string   `xml:"cidrBlock"`
		Zone string   `xml:"availabilityZone"`
		Free int      `xml:"availableIpAddressCount"`
		Tags []ec2Tag `xml:"tagSet>item"`
	}
	found := []subnet{}
	for _, one := range a.Subnets {
		if !inRegion(one.Region, req.Region) || !pass(given, "vpc-id", one.VPC) ||
			(len(ids) > 0 && !slices.Contains(ids, one.ID)) {
			continue
		}
		found = append(found, subnet{ID: one.ID, VPC: one.VPC, CIDR: one.CIDR,
			Zone: one.Zone, Free: one.Free, Tags: ec2Tags(one.Tags)})
	}
	if len(found) < len(ids) {
		return nil, &Error{Code: "InvalidSubnetID.NotFound",
			Message: "The subnet ID does not exist"}
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"DescribeSubnetsResponse"`
		Subnets   []subnet `xml:"subnetSet>item"`
		NextToken string   `xml:"nextToken,omitempty"`
	}{Subnets: items, NextToken: next}, err
}

type ec2Route struct {
	Destination string `xml:"destinationCidrBlock"`
	Gateway     string `xml:"gatewayId,omitempty"`
	NAT         string `xml:"natGatewayId,omitempty"`
	Transit     string `xml:"transitGatewayId,omitempty"`
	Interface   string `xml:"networkInterfaceId,omitempty"`
	Instance    string `xml:"instanceId,omitempty"`
	Peering     string `xml:"vpcPeeringConnectionId,omitempty"`
	CoreNetwork string `xml:"coreNetworkArn,omitempty"`
	State       string `xml:"state"`
}

// routes returns the routes of a table: the local route and its default route.
func (t RouteTable) routes(cidr string) []ec2Route {
	routes := []ec2Route{{Destination: cidr, Gateway: "local", State: "active"}}
	if t.Default != nil {
		route := *t.Default
		routes = append(routes, ec2Route{Destination: "0.0.0.0/0", Gateway: route.Gateway,
			NAT: route.NAT, Transit: route.Transit, Interface: route.Interface,
			Instance: route.Instance, Peering: route.Peering, CoreNetwork: route.CoreNetwork,
			State: cmp.Or(route.State, "active")})
	}
	return routes
}

func (a *Account) describeRouteTables(req *request) (any, error) {
	if err := checkFilters(filters(req.Params)); err != nil {
		return nil, err
	}
	type association struct {
		Main   bool   `xml:"main"`
		Subnet string `xml:"subnetId,omitempty"`
	}
	type table struct {
		ID           string        `xml:"routeTableId"`
		VPC          string        `xml:"vpcId"`
		Associations []association `xml:"associationSet>item"`
		Routes       []ec2Route    `xml:"routeSet>item"`
	}
	found := []table{}
	for _, one := range a.RouteTables {
		if !inRegion(one.Region, req.Region) {
			continue
		}
		item := table{ID: one.ID, VPC: one.VPC, Routes: one.routes(a.cidrOf(one.VPC))}
		if one.Main {
			item.Associations = append(item.Associations, association{Main: true})
		}
		for _, subnet := range one.Subnets {
			item.Associations = append(item.Associations, association{Subnet: subnet})
		}
		found = append(found, item)
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name `xml:"DescribeRouteTablesResponse"`
		Tables    []table  `xml:"routeTableSet>item"`
		NextToken string   `xml:"nextToken,omitempty"`
	}{Tables: items, NextToken: next}, err
}

// cidrOf returns the address range of a network of the account, or "".
func (a *Account) cidrOf(vpc string) string {
	for _, one := range a.VPCs {
		if one.ID == vpc {
			return one.CIDR
		}
	}
	return ""
}

func (a *Account) describeInstances(req *request) (any, error) {
	given := filters(req.Params)
	if err := checkFilters(given, "instance-state-name"); err != nil {
		return nil, err
	}
	ids := list(req.Params, "InstanceId")
	type instance struct {
		ID      string `xml:"instanceId"`
		VPC     string `xml:"vpcId,omitempty"`
		State   string `xml:"instanceState>name"`
		Reason  string `xml:"stateReason>code,omitempty"`
		Message string `xml:"stateReason>message,omitempty"`
	}
	type reservation struct {
		Instances []instance `xml:"instancesSet>item"`
	}
	found := []reservation{}
	for _, one := range a.Instances {
		if !inRegion(one.Region, req.Region) || !pass(given, "instance-state-name", one.State) ||
			(len(ids) > 0 && !slices.Contains(ids, one.ID)) {
			continue
		}
		found = append(found, reservation{Instances: []instance{{ID: one.ID, VPC: one.VPC,
			State: one.State, Reason: one.Reason, Message: one.Message}}})
	}
	if len(found) < len(ids) {
		return nil, &Error{Code: "InvalidInstanceID.NotFound",
			Message: "The instance IDs do not all exist"}
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName      xml.Name      `xml:"DescribeInstancesResponse"`
		Reservations []reservation `xml:"reservationSet>item"`
		NextToken    string        `xml:"nextToken,omitempty"`
	}{Reservations: items, NextToken: next}, err
}

func (a *Account) describeNetworkInterfaces(req *request) (any, error) {
	given := filters(req.Params)
	err := checkFilters(given, "vpc-id", "status", "tag:", "tag-key", "description")
	if err != nil {
		return nil, err
	}
	type networkInterface struct {
		ID          string   `xml:"networkInterfaceId"`
		VPC         string   `xml:"vpcId"`
		Subnet      string   `xml:"subnetId"`
		IP          string   `xml:"privateIpAddress"`
		Type        string   `xml:"interfaceType"`
		Description string   `xml:"description"`
		Status      string   `xml:"status"`
		Tags        []ec2Tag `xml:"tagSet>item"`
	}
	found := []networkInterface{}
	for _, one := range a.Interfaces {
		if !inRegion(one.Region, req.Region) || !pass(given, "vpc-id", one.VPC) ||
			!pass(given, "status", one.Status) || !pass(given, "description", one.Description) ||
			!passTags(given, one.Tags) {
			continue
		}
		found = append(found, networkInterface{ID: one.ID, VPC: one.VPC, Subnet: one.Subnet,
			IP: one.IP, Type: one.Type, Description: one.Description, Status: one.Status,
			Tags: ec2Tags(one.Tags)})
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName    xml.Name           `xml:"DescribeNetworkInterfacesResponse"`
		Interfaces []networkInterface `xml:"networkInterfaceSet>item"`
		NextToken  string             `xml:"nextToken,omitempty"`
	}{Interfaces: items, NextToken: next}, err
}

// passTags reports whether tags pass the filters tag:KEY and tag-key.
func passTags(given map[string][]string, tags map[string]string) bool {
	for name, values := range given {
		switch {
		case name == "tag-key":
			if !slices.ContainsFunc(values, func(key string) bool {
				_, found := tags[key]
				return found
			}) {
				return false
			}
		case strings.HasPrefix(name, "tag:"):
			value, found := tags[strings.TrimPrefix(name, "tag:")]
			if !found || !pass(given, name, value) {
				return false
			}
		}
	}
	return true
}
