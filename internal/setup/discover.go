package setup

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Discovery is what the wizard finds in an AWS account before it proposes where to
// install the control plane. Every call that makes it only reads.
type Discovery struct {
	Identity Identity `json:"identity"`
	// Regions are the enabled regions of the account. Those that hold something come
	// first, the most used first; the others follow in the order of their names.
	Regions []RegionUse `json:"regions"`
	// Region is the region of Networks and Placement.
	Region    string    `json:"region"`
	Networks  []Network `json:"networks"`
	Placement Placement `json:"placement"`
	// NewNetworkCIDR is the address range that a new network would get, for a person who
	// does not want a network that exists. It is empty when no range is free.
	NewNetworkCIDR string  `json:"new_network_cidr"`
	Rights         []Right `json:"rights"`
	// RightsError says why the rights are not known. The rest of the discovery stands.
	RightsError string `json:"rights_error,omitempty"`
}

// RegionUse counts what runs in one region.
type RegionUse struct {
	Name      string `json:"name"`
	Instances int    `json:"instances"`
	// Networks counts the VPCs that are not the default VPC of the region.
	Networks int `json:"networks"`
}

// Subnet is one subnet of a network. Outbound says where its default route goes: "nat" to
// a NAT gateway; "routed" to an equivalent, such as a transit gateway, a NAT instance, a
// virtual private gateway or a firewall endpoint; "internet" to an internet gateway, which
// makes it public; "none" nowhere; and "unknown" when this account sees no route table of
// the network, as in a network that another account shares. Route is the target of the
// default route, for example tgw-0123.
type Subnet struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	CIDR     string `json:"cidr"`
	Zone     string `json:"zone"`
	Outbound string `json:"outbound"`
	Route    string `json:"route,omitempty"`
}

// private reports whether the subnet has no public route and may have outbound access.
func (s Subnet) private() bool {
	return s.Outbound == outboundNAT || s.Outbound == outboundRouted ||
		s.Outbound == outboundUnknown
}

// Router is a Tailscale subnet router that runs in a network.
type Router struct {
	Service string   `json:"service"`
	Routes  []string `json:"routes"`
	// Covers is true when the routes hold the whole address range of the network.
	Covers bool `json:"covers"`
	// SecurityGroup is the first security group of the service. The load balancer of the
	// control plane admits it.
	SecurityGroup string `json:"security_group,omitempty"`
}

// Network is one VPC with what decides whether the control plane fits in it. CIDRs are all
// its associated address ranges, the first one too. Shared says that another account owns
// it and shares its subnets with this account. Router is a hint: a Tailscale subnet router
// that the survey found in it. The control plane does not need one.
type Network struct {
	ID        string            `json:"id"`
	Name      string            `json:"name,omitempty"`
	CIDR      string            `json:"cidr"`
	CIDRs     []string          `json:"cidrs,omitempty"`
	Default   bool              `json:"default"`
	Shared    bool              `json:"shared"`
	Tags      map[string]string `json:"tags,omitempty"`
	Subnets   []Subnet          `json:"subnets"`
	Instances int               `json:"instances"`
	Router    *Router           `json:"router,omitempty"`
	// owner is the account that owns the network. It is not shown.
	owner string
}

// privateZones returns the availability zones in which the network has a private subnet
// that may have outbound access.
func (n Network) privateZones() []string {
	seen := map[string]bool{}
	for _, subnet := range n.Subnets {
		if subnet.private() {
			seen[subnet.Zone] = true
		}
	}
	zones := make([]string, 0, len(seen))
	for zone := range seen {
		zones = append(zones, zone)
	}
	sort.Strings(zones)
	return zones
}

const (
	outboundNAT      = "nat"
	outboundRouted   = "routed"
	outboundInternet = "internet"
	outboundNone     = "none"
	outboundUnknown  = "unknown"
	// The managed database needs subnets in two availability zones.
	zonesNeeded = 2
)

// query runs a read call of the AWS CLI in a region and decodes its JSON answer.
func (a AWS) query(ctx context.Context, region string, out any, args ...string) error {
	env, err := a.cliEnvironment(ctx)
	if err != nil {
		return err
	}
	full := append(append(args, a.profileArgs()...), "--region", region, "--output", "json")
	raw, err := a.Run(ctx, env, full...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode the answer of aws %s %s: %w", args[0], args[1], err)
	}
	return nil
}

// regionUse counts the running instances and the VPCs of one region.
func (a AWS) regionUse(ctx context.Context, region string) (RegionUse, error) {
	use := RegionUse{Name: region}
	if err := a.query(ctx, region, &use.Instances, "ec2", "describe-instances", "--filters",
		"Name=instance-state-name,Values=running",
		"--query", "length(Reservations[].Instances[])"); err != nil {
		return use, err
	}
	err := a.query(ctx, region, &use.Networks, "ec2", "describe-vpcs",
		"--query", "length(Vpcs[?!IsDefault])")
	return use, err
}

// Regions returns the enabled regions of the account with what runs in each one, the most
// used first. start is a region that answers for the list.
func (a AWS) Regions(ctx context.Context, start string) ([]RegionUse, error) {
	var names []string
	if err := a.query(ctx, start, &names, "ec2", "describe-regions",
		"--query", "Regions[].RegionName"); err != nil {
		return nil, err
	}
	uses := make([]RegionUse, len(names))
	failures := make([]error, len(names))
	var wait sync.WaitGroup
	limit := make(chan struct{}, 6)
	for index, name := range names {
		wait.Add(1)
		go func() {
			defer wait.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			uses[index], failures[index] = a.regionUse(ctx, name)
		}()
	}
	wait.Wait()
	for index := range uses {
		if failures[index] != nil {
			return nil, fmt.Errorf("count what runs in %s: %w", names[index], failures[index])
		}
	}
	sort.Slice(uses, func(i, j int) bool { return moreUsed(uses[i], uses[j]) })
	return uses, nil
}

// moreUsed orders regions by their instances, then their networks, then their names.
func moreUsed(a, b RegionUse) bool {
	if a.Instances != b.Instances {
		return a.Instances > b.Instances
	}
	if a.Networks != b.Networks {
		return a.Networks > b.Networks
	}
	return a.Name < b.Name
}

type awsTag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

type awsVPC struct {
	ID      string   `json:"id"`
	CIDR    string   `json:"cidr"`
	CIDRs   []string `json:"cidrs"`
	Default bool     `json:"default"`
	Owner   string   `json:"owner"`
	Tags    []awsTag `json:"tags"`
}

type awsSubnet struct {
	ID   string   `json:"id"`
	VPC  string   `json:"vpc"`
	CIDR string   `json:"cidr"`
	Zone string   `json:"zone"`
	Tags []awsTag `json:"tags"`
}

// awsRouteTable is a route table with its default route: NAT and Gateway are its NAT
// gateway and its gateway, Others its transit gateway, network interface, instance,
// peering connection and core network, and State whether it is active or a blackhole.
type awsRouteTable struct {
	VPC     string   `json:"vpc"`
	Main    bool     `json:"main"`
	Subnets []string `json:"subnets"`
	NAT     string   `json:"nat"`
	Gateway string   `json:"gateway"`
	Others  []string `json:"others"`
	State   string   `json:"state"`
}

// route returns where the default route goes and its target.
func (t awsRouteTable) route() (string, string) {
	other := cmp.Or(t.Others...)
	switch {
	case t.State == "blackhole":
		return outboundNone, cmp.Or(t.NAT, t.Gateway, other)
	case t.NAT != "":
		return outboundNAT, t.NAT
	case strings.HasPrefix(t.Gateway, "igw-"):
		return outboundInternet, t.Gateway
	case strings.HasPrefix(t.Gateway, "vgw-") || strings.HasPrefix(t.Gateway, "vpce-"):
		return outboundRouted, t.Gateway
	case other != "":
		return outboundRouted, other
	default:
		return outboundNone, ""
	}
}

func tagMap(tags []awsTag) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	named := make(map[string]string, len(tags))
	for _, tag := range tags {
		named[tag.Key] = tag.Value
	}
	return named
}

// defaultRoute is where the default route of a subnet goes, and its target.
type defaultRoute struct{ outbound, target string }

// indexRoutes returns the default route of each subnet that has its own table, of each
// network by its main table, and the networks whose tables this account sees.
func indexRoutes(tables []awsRouteTable) (map[string]defaultRoute, map[string]defaultRoute,
	map[string]bool) {
	explicit, main := map[string]defaultRoute{}, map[string]defaultRoute{}
	seen := map[string]bool{}
	for _, table := range tables {
		outbound, target := table.route()
		seen[table.VPC] = true
		if table.Main {
			main[table.VPC] = defaultRoute{outbound, target}
		}
		for _, subnet := range table.Subnets {
			if subnet != "" {
				explicit[subnet] = defaultRoute{outbound, target}
			}
		}
	}
	return explicit, main, seen
}

// outboundOf maps each subnet to its default route. A subnet with no route table of its own
// uses the main table of its network. When this account sees no table of the network, the
// route is unknown: another account owns the tables of a network that it shares.
func outboundOf(subnets []awsSubnet, tables []awsRouteTable) map[string]defaultRoute {
	explicit, main, seen := indexRoutes(tables)
	result := make(map[string]defaultRoute, len(subnets))
	for _, subnet := range subnets {
		route, own := explicit[subnet.ID]
		if !own {
			route, own = main[subnet.VPC]
		}
		switch {
		case own:
			result[subnet.ID] = route
		case !seen[subnet.VPC]:
			result[subnet.ID] = defaultRoute{outbound: outboundUnknown}
		default:
			result[subnet.ID] = defaultRoute{outbound: outboundNone}
		}
	}
	return result
}

// Networks returns the VPCs of a region, those that other accounts share with this one
// too, with their subnets, the number of running instances and the Tailscale subnet
// router, when one runs there.
func (a AWS) Networks(ctx context.Context, region string) ([]Network, error) {
	var vpcs []awsVPC
	if err := a.query(ctx, region, &vpcs, "ec2", "describe-vpcs", "--query",
		"Vpcs[].{id:VpcId,cidr:CidrBlock,default:IsDefault,owner:OwnerId,tags:Tags,"+
			"cidrs:CidrBlockAssociationSet[?CidrBlockState.State=='associated'].CidrBlock}"); err != nil {
		return nil, err
	}
	var subnets []awsSubnet
	if err := a.query(ctx, region, &subnets, "ec2", "describe-subnets", "--query",
		"Subnets[].{id:SubnetId,vpc:VpcId,cidr:CidrBlock,zone:AvailabilityZone,tags:Tags}"); err != nil {
		return nil, err
	}
	var tables []awsRouteTable
	if err := a.query(ctx, region, &tables, "ec2", "describe-route-tables", "--query",
		"RouteTables[].{vpc:VpcId,main:length(Associations[?Main])>`0`,"+
			"subnets:Associations[].SubnetId,"+
			"nat:Routes[?DestinationCidrBlock=='0.0.0.0/0']|[0].NatGatewayId,"+
			"gateway:Routes[?DestinationCidrBlock=='0.0.0.0/0']|[0].GatewayId,"+
			"others:Routes[?DestinationCidrBlock=='0.0.0.0/0']|[0].[TransitGatewayId,"+
			"NetworkInterfaceId,InstanceId,VpcPeeringConnectionId,CoreNetworkArn],"+
			"state:Routes[?DestinationCidrBlock=='0.0.0.0/0']|[0].State}"); err != nil {
		return nil, err
	}
	var instances []string
	if err := a.query(ctx, region, &instances, "ec2", "describe-instances", "--filters",
		"Name=instance-state-name,Values=running",
		"--query", "Reservations[].Instances[].VpcId"); err != nil {
		return nil, err
	}
	routers, err := a.routers(ctx, region)
	if err != nil {
		return nil, err
	}
	return assemble(vpcs, subnets, outboundOf(subnets, tables), instances, routers), nil
}

// assemble joins the answers of the read calls into one list of networks, in the order of
// their names.
func assemble(vpcs []awsVPC, subnets []awsSubnet, routes map[string]defaultRoute,
	instances []string, routers []foundRouter) []Network {
	networks := make([]Network, 0, len(vpcs))
	for _, vpc := range vpcs {
		network := Network{ID: vpc.ID, CIDR: vpc.CIDR, Default: vpc.Default, Tags: tagMap(vpc.Tags),
			Subnets: []Subnet{}, owner: vpc.Owner,
			CIDRs: slices.Compact(slices.Sorted(slices.Values(append([]string{vpc.CIDR},
				vpc.CIDRs...))))}
		network.Name = network.Tags["Name"]
		for _, subnet := range subnets {
			if subnet.VPC == vpc.ID {
				route := routes[subnet.ID]
				network.Subnets = append(network.Subnets, Subnet{ID: subnet.ID,
					Name: tagMap(subnet.Tags)["Name"], CIDR: subnet.CIDR, Zone: subnet.Zone,
					Outbound: route.outbound, Route: route.target})
			}
		}
		sort.Slice(network.Subnets, func(i, j int) bool {
			return network.Subnets[i].CIDR < network.Subnets[j].CIDR
		})
		for _, id := range instances {
			if id == vpc.ID {
				network.Instances++
			}
		}
		network.Router = routerOf(network, routers)
		networks = append(networks, network)
	}
	sort.Slice(networks, func(i, j int) bool {
		if networks[i].Name != networks[j].Name {
			return networks[i].Name < networks[j].Name
		}
		return networks[i].ID < networks[j].ID
	})
	return networks
}

// Discover signs nothing in and changes nothing. It finds who the profile is, which
// regions are in use, the networks of one region and where the control plane fits. With
// an empty region it takes the region that is used most. start is a region that answers
// for the list of regions.
func (a AWS) Discover(ctx context.Context, start, region string) (Discovery, error) {
	if err := a.checkNames(start, region); err != nil {
		return Discovery{}, err
	}
	a.Region = start
	identity, err := a.WhoAmI(ctx)
	if err != nil {
		return Discovery{}, err
	}
	found := Discovery{Identity: identity, Region: region}
	if found.Regions, err = a.Regions(ctx, start); err != nil {
		return Discovery{}, err
	}
	if found.Region == "" {
		found.Region = mostUsed(found.Regions, start)
	}
	if found.Networks, err = a.Networks(ctx, found.Region); err != nil {
		return Discovery{}, err
	}
	markShared(found.Networks, identity.Account)
	found.Placement = Place(found.Networks)
	found.NewNetworkCIDR = placeNew(found.Networks, nil).CIDR
	if found.Rights, err = a.Rights(ctx, identity); err != nil {
		found.RightsError = err.Error()
	}
	return found, nil
}

// markShared marks each network that another account owns.
func markShared(networks []Network, account string) {
	for index, network := range networks {
		networks[index].Shared = network.owner != "" && network.owner != account
	}
}

// checkNames checks the sign-in and the regions before they go into a command line.
func (a AWS) checkNames(regions ...string) error {
	if err := a.checkSignIn(); err != nil {
		return err
	}
	for _, name := range regions {
		if name != "" && !regionPattern.MatchString(name) {
			return fmt.Errorf("the region %q is not valid: use a name such as us-east-1", name)
		}
	}
	return nil
}

// mostUsed returns the first region of the list when something is in it, or the fallback
// for an account that holds nothing.
func mostUsed(regions []RegionUse, fallback string) string {
	if len(regions) > 0 && (regions[0].Instances > 0 || regions[0].Networks > 0) {
		return regions[0].Name
	}
	return fallback
}

// startRegion answers for the list of the regions of an account.
const startRegion = "us-east-1"

// DiscoverAccount runs the discovery with a profile of this machine. With an empty region
// it surveys the region that is used most.
func DiscoverAccount(ctx context.Context, profile, region string) (Discovery, error) {
	return AWS{Profile: profile, Run: realCLI, SDK: NewSDK(nil)}.Discover(ctx, startRegion,
		region)
}

// prefix parses an address range. An answer of AWS that is not a range is not in a result.
func prefix(cidr string) (netip.Prefix, bool) {
	parsed, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, false
	}
	return parsed.Masked(), true
}
