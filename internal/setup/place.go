package setup

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// Placement modes: install into a network that exists, or make a new one.
const (
	PlaceExisting = "existing"
	PlaceNew      = "new"
	// Access says whether the survey found a Tailscale subnet router that serves the whole
	// network. It is a hint: a path that the survey cannot see can reach the network too.
	AccessTailscale = "tailscale"
	AccessNone      = "none"
)

// Rejection says why a network is not a place for the control plane.
type Rejection struct {
	NetworkID string `json:"network_id"`
	Name      string `json:"name,omitempty"`
	Reason    string `json:"reason"`
}

// Placement is the proposal of the wizard for the home of the control plane. A person
// can choose another network of the discovery.
type Placement struct {
	Mode string `json:"mode"`
	// NetworkID and Subnets name the network that exists and one private subnet in each of
	// two availability zones.
	NetworkID string   `json:"network_id,omitempty"`
	Subnets   []string `json:"subnets,omitempty"`
	// CIDR is the address range of the new network. No network of the region overlaps it.
	CIDR string `json:"cidr,omitempty"`
	// Access says how a person reaches the control plane, which has no public address.
	Access   string      `json:"access"`
	Reasons  []string    `json:"reasons"`
	Rejected []Rejection `json:"rejected,omitempty"`
}

// unfit returns why the control plane cannot go into the network, or "" when it can. The
// reason names the default route of each subnet, so a person sees what the survey saw.
func unfit(n Network) string {
	if n.Default {
		return "it is the default network of the region, where every subnet is public"
	}
	if zones := n.privateZones(); len(zones) < zonesNeeded {
		seen := make([]string, 0, len(n.Subnets))
		for _, subnet := range n.Subnets {
			seen = append(seen, subnet.ID+": "+routeText(subnet))
		}
		text := "it has no subnet"
		if len(seen) > 0 {
			text = "the default routes of its subnets are " + strings.Join(seen, ", ")
		}
		return fmt.Sprintf("it has private subnets with outbound access (a default route to "+
			"a NAT gateway or an equivalent) in %d availability zones, and the database "+
			"needs %d; %s", len(zones), zonesNeeded, text)
	}
	return ""
}

// routeText says where the default route of a subnet goes.
func routeText(s Subnet) string {
	switch s.Outbound {
	case outboundNAT:
		return "the NAT gateway " + s.Route
	case outboundRouted:
		return s.Route
	case outboundInternet:
		return "the internet gateway " + s.Route + " (public)"
	case outboundUnknown:
		return "not visible to this account"
	}
	if s.Route != "" {
		return s.Route + " (a blackhole)"
	}
	return "none"
}

func covered(n Network) bool { return n.Router != nil && n.Router.Covers }

// outboundRank orders the private subnets: a NAT gateway, then an equivalent, then a
// route that the survey cannot see.
var outboundRank = map[string]int{outboundNAT: 0, outboundRouted: 1, outboundUnknown: 2}

// subnetsFor picks one private subnet in each of the first two availability zones, the one
// whose outbound route the survey knows best.
func subnetsFor(n Network) []string {
	picked := []string{}
	for _, zone := range n.privateZones()[:zonesNeeded] {
		best := Subnet{}
		for _, subnet := range n.Subnets {
			if subnet.Zone == zone && subnet.private() &&
				(best.ID == "" || outboundRank[subnet.Outbound] < outboundRank[best.Outbound]) {
				best = subnet
			}
		}
		picked = append(picked, best.ID)
	}
	return picked
}

// routesUnknown reports whether the survey cannot see the outbound route of the subnets
// that it would pick.
func routesUnknown(n Network) bool {
	for _, id := range subnetsFor(n) {
		for _, subnet := range n.Subnets {
			if subnet.ID == id && subnet.Outbound == outboundUnknown {
				return true
			}
		}
	}
	return false
}

// Place proposes where the control plane goes. It offers each network that fits, and
// proposes one in this order: a Tailscale subnet router that the survey found serves it,
// the survey sees the outbound route of its subnets, the fewest instances share it. When
// no network fits, it proposes a new one with an address range that is free in the region.
func Place(networks []Network) Placement {
	fit := []Network{}
	rejected := []Rejection{}
	for _, network := range networks {
		if reason := unfit(network); reason != "" {
			rejected = append(rejected, Rejection{NetworkID: network.ID, Name: network.Name,
				Reason: reason})
			continue
		}
		fit = append(fit, network)
	}
	if len(fit) == 0 {
		return placeNew(networks, rejected)
	}
	sort.SliceStable(fit, func(i, j int) bool {
		if covered(fit[i]) != covered(fit[j]) {
			return covered(fit[i])
		}
		if routesUnknown(fit[i]) != routesUnknown(fit[j]) {
			return routesUnknown(fit[j])
		}
		return fit[i].Instances < fit[j].Instances
	})
	best := fit[0]
	placement := Placement{Mode: PlaceExisting, NetworkID: best.ID, Subnets: subnetsFor(best),
		Access: AccessNone, Rejected: rejected}
	placement.Reasons = placeReasons(best)
	if covered(best) {
		placement.Access = AccessTailscale
	}
	return placement
}

// placeReasons says why the network fits, and what the survey found about the path to it.
func placeReasons(n Network) []string {
	reasons := []string{fmt.Sprintf("%s has private subnets with outbound access in %d "+
		"availability zones", label(n), len(n.privateZones()))}
	if n.Shared {
		reasons = append(reasons, "another account owns it and shares its subnets with this account")
	}
	if routesUnknown(n) {
		reasons = append(reasons, "this account cannot see its route tables, so the wizard "+
			"cannot see whether its subnets reach the internet; the control plane needs that "+
			"to reach AWS and the language model")
	}
	switch {
	case covered(n):
		reasons = append(reasons, fmt.Sprintf("the Tailscale subnet router %s serves its "+
			"whole address range, and the load balancer admits it", n.Router.Service))
	case n.Router != nil:
		reasons = append(reasons, fmt.Sprintf("the Tailscale subnet router %s serves a part "+
			"of it, and the load balancer admits it", n.Router.Service))
	default:
		reasons = append(reasons, "the survey found no router in it. That is fine when a "+
			"path that this account cannot see reaches it, such as a router or a VPN of "+
			"another account: the test from this machine shows whether one does")
	}
	return append(reasons, fmt.Sprintf("%d instances run in it now", n.Instances))
}

func label(n Network) string {
	if n.Name != "" {
		return n.Name
	}
	return n.ID
}

// placeNew proposes a new network with the first address range that no network overlaps.
func placeNew(networks []Network, rejected []Rejection) Placement {
	placement := Placement{Mode: PlaceNew, Access: AccessNone, Rejected: rejected,
		Reasons: []string{"no network of this region has private subnets with outbound " +
			"access in two availability zones"}}
	for second := 64; second <= 255; second++ {
		candidate, _ := prefix(fmt.Sprintf("10.%d.0.0/22", second))
		free := true
		for _, network := range networks {
			if used, ok := prefix(network.CIDR); ok && used.Overlaps(candidate) {
				free = false
				break
			}
		}
		if free {
			placement.CIDR = candidate.String()
			placement.Reasons = append(placement.Reasons, "the address range "+placement.CIDR+
				" overlaps no network of this region")
			return placement
		}
	}
	placement.Reasons = append(placement.Reasons, "no free address range was found between "+
		"10.64.0.0/22 and 10.255.0.0/22: choose one by hand")
	return placement
}

// neededActions are the calls that the wizard and the access broker make to install and
// run the control plane. The wizard checks them before it proposes a change.
var neededActions = []string{
	"iam:CreateRole", "iam:PassRole", "iam:PutRolePolicy", "iam:DeleteRole",
	"ec2:CreateVpc", "ec2:CreateSecurityGroup", "ec2:RunInstances", "ebs:StartSnapshot",
	"ebs:PutSnapshotBlock", "ebs:CompleteSnapshot", "ec2:RegisterImage",
	"ec2:DeregisterImage", "ec2:DeleteSnapshot", "ecr:PutLifecyclePolicy",
	"autoscaling:CreateAutoScalingGroup", "rds:CreateDBInstance",
	"ecs:RegisterTaskDefinition", "ecs:RunTask", "s3:CreateBucket", "ssm:PutParameter",
	"logs:CreateLogGroup",
}

// Right is whether the identity of the profile can make one call.
type Right struct {
	Action  string `json:"action"`
	Allowed bool   `json:"allowed"`
}

// principalARN returns the ARN that the policy simulator takes. A session of a role has
// an STS ARN; the simulator needs the ARN of the role itself, which IAM gives.
func (a AWS) principalARN(ctx context.Context, identity Identity) (string, error) {
	const marker = ":assumed-role/"
	at := strings.Index(identity.Arn, marker)
	if at < 0 {
		return identity.Arn, nil
	}
	role, _, _ := strings.Cut(identity.Arn[at+len(marker):], "/")
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return "", err
	}
	answer, err := client.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(role)})
	if err != nil {
		return "", a.sdkFailure(err)
	}
	if answer.Role == nil {
		return "", fmt.Errorf("IAM gave no role %s", role)
	}
	return aws.ToString(answer.Role.Arn), nil
}

// Rights asks the IAM policy simulator whether the identity can make the calls of the
// installation. The simulator reads the policies of the identity. It does not know a
// service control policy of the organization, so an allowed call can still be refused.
func (a AWS) Rights(ctx context.Context, identity Identity) ([]Right, error) {
	arn, err := a.principalARN(ctx, identity)
	if err != nil {
		return nil, fmt.Errorf("find the role of %s: %w", identity.Arn, err)
	}
	client, err := sdkClient(ctx, a, "", newIAM)
	if err != nil {
		return nil, err
	}
	results := []iamtypes.EvaluationResult{}
	pages := iam.NewSimulatePrincipalPolicyPaginator(client, &iam.SimulatePrincipalPolicyInput{
		PolicySourceArn: aws.String(arn), ActionNames: neededActions})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("simulate the policies of %s: %w", arn, a.sdkFailure(err))
		}
		results = append(results, page.EvaluationResults...)
	}
	rights := make([]Right, 0, len(results))
	for _, result := range results {
		rights = append(rights, Right{Action: aws.ToString(result.EvalActionName),
			Allowed: result.EvalDecision == iamtypes.PolicyEvaluationDecisionTypeAllowed})
	}
	return rights, nil
}
