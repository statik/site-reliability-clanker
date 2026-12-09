package setup

import (
	"context"
	"fmt"
	"net/netip"
	"path"
	"strings"

	compute "google.golang.org/api/compute/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
)

// checkInputs checks the inputs against the project before anything is created: the
// subnet, the proxy-only subnet and Cloud NAT of its region, the access mode, the domain,
// the models of the roles, the deny guard, and the permissions of the sign-in on the
// project. It writes home.tfvars.json.
func (r *gcpRun) checkInputs(ctx context.Context) error {
	if err := r.checkNames(); err != nil {
		return err
	}
	if err := checkVertexModels(r.vars.VertexModels); err != nil {
		return err
	}
	if err := r.checkNetwork(ctx); err != nil {
		return err
	}
	if err := r.checkPolicies(ctx); err != nil {
		return err
	}
	if err := r.checkDenyGuard(ctx); err != nil {
		return err
	}
	if err := r.checkRights(ctx, gcpsurvey.Install); err != nil {
		return err
	}
	if err := writeGCPVars(r.home.jsonVars(), r.vars); err != nil {
		return err
	}
	r.record.Project = r.vars.Project
	r.log("The inputs are in %s, which only you can read.", r.home.jsonVars())
	return r.save()
}

// checkNetwork checks the subnet, and the proxy-only subnet and Cloud NAT of its region.
func (r *gcpRun) checkNetwork(ctx context.Context) error {
	service, err := r.compute(ctx)
	if err != nil {
		return err
	}
	if err := r.checkSubnet(ctx, service); err != nil {
		return err
	}
	if err := r.checkProxySubnet(ctx, service); err != nil {
		return err
	}
	return r.checkNAT(ctx, service)
}

// checkNames checks the forms of the inputs, and chooses the access mode.
func (r *gcpRun) checkNames() error {
	v := r.vars
	network := gcpNetwork.FindStringSubmatch(v.Network)
	subnet := gcpSubnet.FindStringSubmatch(v.Subnet)
	switch {
	case network == nil:
		return fmt.Errorf("give the network as --network projects/<project>/global/"+
			"networks/<name>, not %q", v.Network)
	case subnet == nil:
		return fmt.Errorf("give the subnet as --subnet projects/<project>/regions/<region>/"+
			"subnetworks/<name>, not %q", v.Subnet)
	case subnet[2] != v.Region:
		return fmt.Errorf("the subnet %s is in the region %s, and the environment is in %s",
			v.Subnet, subnet[2], v.Region)
	case network[1] != subnet[1]:
		return fmt.Errorf("the subnet %s is in the project %s, and the network in %s: a "+
			"shared network is not supported yet", v.Subnet, subnet[1], network[1])
	case !dnsDomain.MatchString(v.Domain):
		return fmt.Errorf("give the delegated domain of the names as --dns-domain, such as "+
			"gcp.example.com, not %q", v.Domain)
	}
	return r.chooseAccess()
}

// chooseAccess chooses how people reach the load balancer: the input, else the choice of
// an earlier run, else a path into the network.
func (r *gcpRun) chooseAccess() error {
	r.record.Access = cmpAccess(r.in.Access, r.record.Access)
	if _, known := accessWords[r.record.Access]; !known {
		return fmt.Errorf("--access %q is not valid: give %s, for a path into the network, "+
			"or %s, for the tunnel of the desktop app", r.record.Access, AccessNetwork,
			AccessTunnel)
	}
	v := r.vars
	r.log("The names are src-%s.%s and src-%s-idp.%s. People reach them through %s.",
		v.Env, v.Domain, v.Env, v.Domain, accessWords[r.record.Access])
	return nil
}

var accessWords = map[string]string{AccessNetwork: "a path into the network",
	AccessTunnel: "the tunnel of the desktop app"}

// cmpAccess returns the access mode of the input, else of the record, else the network.
func cmpAccess(input, recorded string) string {
	switch {
	case input != "":
		return input
	case recorded != "":
		return recorded
	}
	return AccessNetwork
}

// runnerSubnetBits is the smallest subnet in which the runner jobs take their addresses:
// Direct VPC egress needs a /26 or larger
// (https://cloud.google.com/run/docs/configuring/vpc-direct-vpc).
const runnerSubnetBits = 26

// checkSubnet checks that the subnet is a subnet of the network with Private Google
// Access, because nothing of the home has an external address, and that it is large enough
// for the runner jobs.
func (r *gcpRun) checkSubnet(ctx context.Context, service *compute.Service) error {
	parts := gcpSubnet.FindStringSubmatch(r.vars.Subnet)
	subnet, err := service.Subnetworks.Get(parts[1], parts[2], parts[3]).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("read the subnet %s: %w", r.vars.Subnet, err)
	}
	if !strings.HasSuffix(subnet.Network, "/"+r.vars.Network) {
		return fmt.Errorf("the subnet %s is in the network %s, not in %s", r.vars.Subnet,
			subnet.Network, r.vars.Network)
	}
	if !subnet.PrivateIpGoogleAccess {
		return fmt.Errorf("the subnet %s has no Private Google Access, which the core needs "+
			"to reach the Google APIs without an external address: turn it on for the subnet",
			r.vars.Subnet)
	}
	if prefix, err := netip.ParsePrefix(subnet.IpCidrRange); err != nil ||
		prefix.Bits() > runnerSubnetBits {
		return fmt.Errorf("the subnet %s has the range %q, and the runner jobs need a /%d or "+
			"larger for Direct VPC egress: give a larger subnet", r.vars.Subnet,
			subnet.IpCidrRange, runnerSubnetBits)
	}
	r.log("The subnet %s (%s) is in the network and has Private Google Access.",
		r.vars.Subnet, subnet.IpCidrRange)
	return nil
}

// proxyPurpose is the purpose of the proxy-only subnet of the regional load balancers.
const proxyPurpose = "REGIONAL_MANAGED_PROXY"

// checkProxySubnet finds the active proxy-only subnet of the network in the region. A
// network has one in each region, which every regional load balancer shares: the stack
// uses one of another owner and makes none. Without one, the range of the input must be
// free.
func (r *gcpRun) checkProxySubnet(ctx context.Context, service *compute.Service) error {
	list, err := service.Subnetworks.List(r.vars.Project, r.vars.Region).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("list the subnets of %s: %w", r.vars.Region, err)
	}
	ours := "clanker-" + r.in.Env + "-core-proxy"
	r.vars.ProxyExists = false
	for _, subnet := range list.Items {
		if !activeProxy(subnet, r.vars.Network) || subnet.Name == ours {
			continue
		}
		r.vars.ProxyRange, r.vars.ProxyExists = subnet.IpCidrRange, true
		r.log("The load balancer uses the proxy-only subnet %s (%s) of the network.",
			subnet.Name, subnet.IpCidrRange)
		return nil
	}
	if r.vars.ProxyRange == "" {
		return fmt.Errorf("the network has no active proxy-only subnet in %s, which the "+
			"load balancer needs: give a free range of 64 addresses or more with "+
			"--proxy-subnet-range, such as 10.129.0.0/23", r.vars.Region)
	}
	if err := freeProxyRange(r.vars.ProxyRange, r.vars.Network, ours, list.Items); err != nil {
		return err
	}
	r.log("The stack makes the proxy-only subnet %s with %s.", ours, r.vars.ProxyRange)
	return nil
}

// activeProxy says whether a subnet is the active proxy-only subnet of the network.
func activeProxy(subnet *compute.Subnetwork, network string) bool {
	return subnet.Purpose == proxyPurpose && subnet.Role == "ACTIVE" &&
		strings.HasSuffix(subnet.Network, "/"+network)
}

// proxyRange reads a range for the proxy-only subnet: IPv4, /26 or larger.
func proxyRange(text string) (netip.Prefix, error) {
	wanted, err := netip.ParsePrefix(text)
	if err != nil || !wanted.Addr().Is4() || wanted.Masked() != wanted || wanted.Bits() > 26 {
		return netip.Prefix{}, fmt.Errorf("--proxy-subnet-range %q is not valid: give an "+
			"IPv4 range of /26 or larger with no host bits, such as 10.129.0.0/23", text)
	}
	return wanted, nil
}

// freeProxyRange checks a range for the proxy-only subnet, which must not be in another
// subnet of the network in the region. Google refuses an overlap with a subnet of another
// region or a peered network when it makes the subnet.
func freeProxyRange(text, network, ours string, subnets []*compute.Subnetwork) error {
	wanted, err := proxyRange(text)
	if err != nil {
		return err
	}
	for _, subnet := range subnets {
		taken, err := netip.ParsePrefix(subnet.IpCidrRange)
		if err != nil || subnet.Name == ours || !strings.HasSuffix(subnet.Network, "/"+network) {
			continue
		}
		if taken.Overlaps(wanted) {
			return fmt.Errorf("--proxy-subnet-range %s overlaps the subnet %s (%s): choose "+
				"a free range", text, subnet.Name, subnet.IpCidrRange)
		}
	}
	return nil
}

// checkNAT finds a Cloud NAT gateway of another owner that covers the subnet. A subnet can
// be in one NAT gateway only, so the stack then makes none.
func (r *gcpRun) checkNAT(ctx context.Context, service *compute.Service) error {
	list, err := service.Routers.List(r.vars.Project, r.vars.Region).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("list the Cloud Routers of %s: %w", r.vars.Region, err)
	}
	r.vars.NATExists = false
	for _, router := range list.Items {
		if router.Name == "clanker-"+r.in.Env+"-core" ||
			!strings.HasSuffix(router.Network, "/"+r.vars.Network) {
			continue
		}
		for _, nat := range router.Nats {
			if natCovers(nat, r.vars.Subnet) {
				r.vars.NATExists = true
				r.log("The NAT gateway %s of the router %s covers the subnet: the stack "+
					"makes none.", nat.Name, router.Name)
				return nil
			}
		}
	}
	r.log("No NAT gateway covers the subnet: the stack makes Cloud Router and Cloud NAT %s.",
		"clanker-"+r.in.Env+"-core")
	return nil
}

// natCovers says whether a NAT gateway translates the addresses of the subnet, a path
// projects/<project>/regions/<region>/subnetworks/<name>.
func natCovers(nat *compute.RouterNat, subnet string) bool {
	switch nat.SourceSubnetworkIpRangesToNat {
	case "ALL_SUBNETWORKS_ALL_IP_RANGES", "ALL_SUBNETWORKS_ALL_PRIMARY_IP_RANGES":
		return true
	}
	for _, listed := range nat.Subnetworks {
		if strings.HasSuffix(listed.Name, "/"+subnet) || listed.Name == subnet ||
			listed.Name == path.Base(subnet) {
			return true
		}
	}
	return false
}

// checkPolicies reads the organization policies that the home depends on, such as
// compute.requireOsLogin, run.managed.requireInvokerIam and the trusted image projects, and
// stops before anything is created when one of them refuses the home. A policy that the
// installer cannot read, or cannot judge, is in the log.
func (r *gcpRun) checkPolicies(ctx context.Context) error {
	services, err := gcpsurvey.NewServices(ctx, r.Tokens, nil, r.vars.Project, r.APIs)
	if err != nil {
		return err
	}
	refused := []string{}
	for _, policy := range gcpsurvey.HomePolicies(ctx, services.OrgPolicy, r.vars.Project,
		r.vars.Region) {
		r.log("Organization policy %s: %s. Blocks the home: %s (%s).", policy.Constraint,
			policy.Effect, policy.Blocks, policy.Why)
		if policy.Blocks == gcpsurvey.Yes {
			refused = append(refused, policy.Constraint+": "+policy.Why)
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("an organization policy refuses the home of the control plane: %s. "+
			"Ask the owner of the organization to change it for this project, or give another "+
			"project", strings.Join(refused, "; "))
	}
	return nil
}

// checkDenyGuard asks Google whether the person can create the IAM deny policy of the guard
// of 00-bootstrap, which needs roles/iam.denyAdmin on the organization. A person who cannot
// must choose to run without it, explicitly; the record keeps the choice, its reason and
// its time. A choice of an earlier run stays.
func (r *gcpRun) checkDenyGuard(ctx context.Context) error {
	services, err := gcpsurvey.NewServices(ctx, r.Tokens, nil, r.vars.Project, r.APIs)
	if err != nil {
		return err
	}
	guard := gcpsurvey.CheckDenyGuard(ctx, services, r.vars.Project)
	if guard.Allowed() && !r.in.WithoutDenyGuard {
		r.record.DenyGuard = &denyGuardChoice{Enabled: true}
		r.log("You can create the IAM deny policy of the guard: 00-bootstrap makes it.")
		return nil
	}
	if previous := r.record.DenyGuard; previous != nil && !previous.Enabled {
		r.log("You chose to run without the IAM deny policy of the guard on %s: %s",
			previous.ChosenAt, previous.Reason)
		return nil
	}
	why := denyGuardWhy(guard)
	if !r.in.WithoutDenyGuard {
		return fmt.Errorf("you cannot create the IAM deny policy of the guard, which keeps the "+
			"agent identities from changing IAM or minting credentials: %s. It needs "+
			"roles/iam.denyAdmin, which Google Cloud grants only on the organization. Get "+
			"that role, or choose to run without the deny policy with --deny-guard=false (the "+
			"box on the review of the wizard): then only their allow bindings limit the agent "+
			"identities, and the record keeps your choice", why)
	}
	r.record.DenyGuard = &denyGuardChoice{Reason: "the person chose to run without the deny " +
		"policy: " + why, ChosenAt: r.now().UTC().Format("2006-01-02T15:04:05Z")}
	r.log("You chose to run without the IAM deny policy of the guard (%s). Only their allow "+
		"bindings limit the agent identities. The record keeps the choice.", why)
	return nil
}

// denyGuardWhy says why the person cannot create the deny policy.
func denyGuardWhy(guard gcpsurvey.DenyGuard) string {
	parts := []string{"iam.denypolicies.create on the project: " + guard.OnProject}
	if guard.Organization != "" {
		parts = append(parts, "on "+guard.Organization+": "+guard.OnOrganization)
	}
	if guard.Error != "" {
		parts = append(parts, guard.Error)
	}
	if guard.Allowed() {
		return "the person can create it and chose not to"
	}
	return strings.Join(parts, ", ")
}
