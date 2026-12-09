package setup

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
)

// The API server of the EKS cluster of an environment has a private endpoint only (#398).
// The removal of the environment reaches it from this machine, before and after the
// destroy of 40-platform (#191), so the installer tests that path before it changes
// anything, and the installation reports it.

// eksInterfacePrefix starts the description of each network interface that EKS makes for
// the private endpoint of a cluster: "Amazon EKS <cluster>".
const eksInterfacePrefix = "Amazon EKS "

// lookupHost resolves a name to its addresses. Tests replace it.
var lookupHost = net.DefaultResolver.LookupHost

// eksEndpoint is the API server of an EKS cluster as DescribeCluster gives it.
type eksEndpoint struct {
	name, host, network string
	public              bool
}

// clusterEndpoint reads the API server of the cluster name. found is false when the
// cluster does not exist.
func (a AWS) clusterEndpoint(ctx context.Context, name string) (eksEndpoint, bool, error) {
	client, err := sdkClient(ctx, a, "", newEKS)
	if err != nil {
		return eksEndpoint{}, false, err
	}
	answer, err := client.DescribeCluster(ctx, &eks.DescribeClusterInput{
		Name: aws.String(name)})
	if apiCode(err) == "ResourceNotFoundException" {
		return eksEndpoint{}, false, nil
	}
	if err != nil {
		return eksEndpoint{}, false, fmt.Errorf("read the EKS cluster %s: %w", name,
			a.sdkFailure(err))
	}
	if answer.Cluster == nil || answer.Cluster.ResourcesVpcConfig == nil {
		return eksEndpoint{}, false, fmt.Errorf("EKS gave no network of the cluster %s", name)
	}
	endpoint, err := url.Parse(aws.ToString(answer.Cluster.Endpoint))
	if err != nil || endpoint.Hostname() == "" {
		return eksEndpoint{}, false, fmt.Errorf("EKS gave the cluster %s the endpoint %q, "+
			"which is not a URL", name, aws.ToString(answer.Cluster.Endpoint))
	}
	config := answer.Cluster.ResourcesVpcConfig
	return eksEndpoint{name: name, host: endpoint.Hostname(),
		network: aws.ToString(config.VpcId), public: config.EndpointPublicAccess}, true, nil
}

// clusterInterfaces returns the addresses of the interfaces of the private endpoint of a
// cluster.
func (a AWS) clusterInterfaces(ctx context.Context, endpoint eksEndpoint) ([]probeTarget,
	error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	targets := []probeTarget{}
	pages := ec2.NewDescribeNetworkInterfacesPaginator(client,
		&ec2.DescribeNetworkInterfacesInput{Filters: []ec2types.Filter{
			{Name: aws.String("vpc-id"), Values: []string{endpoint.network}},
			{Name: aws.String("description"),
				Values: []string{eksInterfacePrefix + endpoint.name}},
			{Name: aws.String("status"), Values: []string{"in-use"}}}})
	for pages.HasMorePages() && len(targets) < probeLimit {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list the interfaces of the API server of %s: %w",
				endpoint.name, a.sdkFailure(err))
		}
		for _, one := range page.NetworkInterfaces {
			if ip := aws.ToString(one.PrivateIpAddress); net.ParseIP(ip) != nil &&
				len(targets) < probeLimit {
				targets = append(targets, probeTarget{IP: ip,
					Kind: "an interface of the private endpoint"})
			}
		}
	}
	return targets, nil
}

// clusterProbe is a test from this machine to the API server of the cluster of an
// environment.
type clusterProbe struct {
	cluster string
	// found says that the cluster exists.
	found bool
	// private says that the API server has no public endpoint, so the removal needs the
	// path that the test tried.
	private bool
	reach   Reach
}

// probeCluster tests the path from this machine to the API server of the cluster of an
// environment. With a private endpoint only it dials the addresses of the name of the
// endpoint, as the removal does: a name that does not resolve fails the test. While the
// public endpoint is on, the removal takes the public path, and the test dials the
// interfaces of the private endpoint, so that the person learns before the endpoint goes
// private whether this machine reaches it; a failure to list them only explains.
func (a AWS) probeCluster(ctx context.Context, dial Dialer, env string) (clusterProbe,
	error) {
	result := clusterProbe{cluster: "clanker-" + env}
	endpoint, found, err := a.clusterEndpoint(ctx, result.cluster)
	if err != nil || !found {
		return result, err
	}
	result.found, result.private = true, !endpoint.public
	var targets []probeTarget
	status := ReachNo
	if endpoint.public {
		targets, err = a.clusterInterfaces(ctx, endpoint)
		status = ReachNothing
	} else {
		targets, err = resolvedTargets(ctx, endpoint.host)
	}
	if err != nil {
		result.reach = Reach{Status: status, Text: err.Error()}
		return result, nil
	}
	result.reach = probe(ctx, dial, targets)
	result.reach.Text = result.text()
	return result, nil
}

// resolvedTargets returns the addresses that the name of the API server resolves to on
// this machine.
func resolvedTargets(ctx context.Context, host string) ([]probeTarget, error) {
	addresses, err := lookupHost(ctx, host)
	if err == nil && len(addresses) == 0 {
		err = fmt.Errorf("no address")
	}
	if err != nil {
		return nil, fmt.Errorf("the name %s of the API server does not resolve on this "+
			"machine (%v). Public DNS gives the private addresses of the endpoint; a resolver "+
			"that drops private addresses for a public name, such as one with DNS rebinding "+
			"protection, hides them", host, err)
	}
	targets := []probeTarget{}
	for _, address := range addresses {
		if len(targets) < probeLimit {
			targets = append(targets, probeTarget{IP: address, Kind: "the API server " + host})
		}
	}
	return targets, nil
}

// text says what the test found, by its status and by the endpoint.
func (p clusterProbe) text() string {
	switch {
	case p.reach.Status == ReachYes && p.private:
		return "reachable: this machine reached the private API server of " + p.cluster
	case p.reach.Status == ReachYes:
		return "this machine reaches the private endpoint of the API server of " + p.cluster +
			", which the removal will need once the public endpoint is off"
	case p.reach.Status == ReachNothing:
		return "EKS shows no interface of the private endpoint of " + p.cluster + " to test"
	case p.private:
		return "this machine does not reach the private API server of " + p.cluster
	}
	return "this machine does not reach the private endpoint of the API server of " +
		p.cluster + ". The removal uses the public endpoint for now; once it is off, the " +
		"removal needs this path. The platform update that turns it off also admits the " +
		"access ranges and the groups of the core, the runners and the router, so a path " +
		"through one of them answers only after that update"
}

// lines returns the result as lines of a log.
func (p clusterProbe) lines() []string {
	lines := p.reach.linesAbout("the API server of the cluster")
	if p.reach.Status == ReachNo {
		lines = append(lines, "  "+clusterAccess)
	}
	return lines
}

// clusterAccess says what a machine needs to reach the private API server.
const clusterAccess = "The cluster security group admits port 443 from the address ranges " +
	"of the network, the access ranges of the installation and the security groups of the " +
	"core, the runners and the router. Give this machine a route into the network whose " +
	"source address is in one of them, as for the load balancer of the dashboard."

// blocksRemoval returns why the removal cannot start: the API server is private and this
// machine does not reach it.
func (p clusterProbe) blocksRemoval() error {
	if !p.private || p.reach.Status == ReachYes {
		return nil
	}
	return fmt.Errorf("this machine cannot reach the private API server of the EKS cluster "+
		"%s: %s. The removal needs it to end the pods of the packs and to remove the load "+
		"balancers and volumes that the cluster made. %s Nothing was changed", p.cluster,
		p.reach.Text, clusterAccess)
}

// CheckClusterReach tests the path from this machine to the API server of the cluster of
// the environment env, prints the result, and returns an error when the API server is
// private and this machine does not reach it. The removal runs it before it changes
// anything. An environment without a cluster passes and prints nothing. Nil dial dials.
func (a AWS) CheckClusterReach(ctx context.Context, dial Dialer, env string,
	out io.Writer) error {
	result, err := a.probeCluster(ctx, dial, env)
	if err != nil || !result.found {
		return err
	}
	for _, line := range result.lines() {
		fmt.Fprintln(out, line)
	}
	return result.blocksRemoval()
}
