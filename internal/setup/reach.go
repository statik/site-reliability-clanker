package setup

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// The results of the reachability probe. A result is never a block: the person can accept
// a network that this machine does not reach yet.
const (
	ReachYes     = "reachable"
	ReachNo      = "unreachable"
	ReachNothing = "nothing"
)

// Reach is what a short test from this machine found about the path to a network.
type Reach struct {
	Status string `json:"status"`
	// Tried names each address that the test dialed, with what it is and how it answered.
	Tried []string `json:"tried,omitempty"`
	// Route says how this machine sends to the first address. It explains; it tests nothing.
	Route string `json:"route,omitempty"`
	Text  string `json:"text"`
}

// Dialer opens a connection, as net.Dialer.DialContext does. Tests replace it.
type Dialer func(ctx context.Context, network, address string) (net.Conn, error)

func realDial(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, address)
}

// explainRoute says how this machine sends to an address. Tests replace it.
var explainRoute = routeTo

// probeTarget is an address in the network that already exists: an interface of a VPC
// endpoint, of a load balancer or of another resource.
type probeTarget struct {
	IP   string
	Kind string
}

const (
	probePort    = "443"
	probeTimeout = 3 * time.Second
	probeLimit   = 3
)

// unreachableText is what the wizard and the installer say when the test fails.
const unreachableText = "not reachable from this machine (the browser and the health check " +
	"will need a route)"

type awsInterface struct {
	IP          string
	Type        string
	Description string
	Subnet      string
}

// kind names an interface and ranks it: an interface endpoint and a load balancer listen
// on 443, so they come first.
func (i awsInterface) kind() (string, int) {
	switch {
	case i.Type == "vpc_endpoint":
		return "an interface endpoint", 0
	case i.Type == "network_load_balancer" || strings.HasPrefix(i.Description, "ELB "):
		return "a load balancer", 1
	default:
		return "a network interface", 2
	}
}

// probeTargets finds addresses in the network to test, those in the chosen subnets first.
// It only reads.
func (a AWS) probeTargets(ctx context.Context, network string, subnets []string) (
	[]probeTarget, error) {
	found, err := a.interfacesInUse(ctx, network)
	if err != nil {
		return nil, fmt.Errorf("list the network interfaces of %s: %w", network, err)
	}
	chosen := map[string]bool{}
	for _, subnet := range subnets {
		chosen[subnet] = true
	}
	rank := func(i awsInterface) int {
		_, order := i.kind()
		if !chosen[i.Subnet] {
			order += 10
		}
		return order
	}
	sort.SliceStable(found, func(x, y int) bool { return rank(found[x]) < rank(found[y]) })
	targets := []probeTarget{}
	for _, item := range found {
		if net.ParseIP(item.IP) == nil || len(targets) == probeLimit {
			continue
		}
		kind, _ := item.kind()
		targets = append(targets, probeTarget{IP: item.IP, Kind: kind})
	}
	return targets, nil
}

// interfacesInUse reads the network interfaces in use in a network.
func (a AWS) interfacesInUse(ctx context.Context, network string) ([]awsInterface, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	found := []awsInterface{}
	pages := ec2.NewDescribeNetworkInterfacesPaginator(client,
		&ec2.DescribeNetworkInterfacesInput{Filters: []ec2types.Filter{
			{Name: aws.String("vpc-id"), Values: []string{network}},
			{Name: aws.String("status"), Values: []string{"in-use"}}}})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, one := range page.NetworkInterfaces {
			found = append(found, awsInterface{IP: aws.ToString(one.PrivateIpAddress),
				Type: string(one.InterfaceType), Description: aws.ToString(one.Description),
				Subnet: aws.ToString(one.SubnetId)})
		}
	}
	return found, nil
}

// probe dials port 443 of each target at once, with a short timeout. An answer, a refusal
// too, shows that the route works. Only a timeout or no route means that it does not.
func probe(ctx context.Context, dial Dialer, targets []probeTarget) Reach {
	if len(targets) == 0 {
		return Reach{Status: ReachNothing, Text: "nothing to probe in this network: this " +
			"account sees no network interface in it, so the path from this machine is not " +
			"tested. The browser and the health check will need a route to it."}
	}
	answers := dialAll(ctx, dial, targets)
	reach := Reach{Status: ReachNo, Route: explainRoute(targets[0].IP)}
	for index, target := range targets {
		answer := "answered"
		switch err := answers[index]; {
		case err == nil:
			reach.Status = ReachYes
		case errors.Is(err, syscall.ECONNREFUSED):
			reach.Status, answer = ReachYes, "refused the connection, so the route works"
		default:
			answer = "no answer: " + err.Error()
		}
		reach.Tried = append(reach.Tried, fmt.Sprintf("%s:%s (%s): %s", target.IP, probePort,
			target.Kind, answer))
	}
	reach.Text = "reachable: this machine reached the network"
	if reach.Status == ReachNo {
		reach.Text = unreachableText
	}
	return reach
}

// dialAll dials port 443 of each target at once and returns the error of each, nil for a
// connection.
func dialAll(ctx context.Context, dial Dialer, targets []probeTarget) []error {
	if dial == nil {
		dial = realDial
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	answers := make([]error, len(targets))
	var wait sync.WaitGroup
	for index, target := range targets {
		wait.Go(func() {
			conn, err := dial(ctx, "tcp", net.JoinHostPort(target.IP, probePort))
			if err == nil {
				conn.Close()
			}
			answers[index] = err
		})
	}
	wait.Wait()
	return answers
}

// routeTo says from which address and interface this machine sends to an address. A UDP
// socket that is not used sends nothing; the system only chooses its route.
func routeTo(ip string) string {
	conn, err := net.Dial("udp", net.JoinHostPort(ip, probePort))
	if err != nil {
		return fmt.Sprintf("this machine has no route to %s: %v", ip, err)
	}
	defer conn.Close()
	local, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return ""
	}
	text := fmt.Sprintf("this machine sends to %s from %s", ip, local.IP)
	if name := interfaceOf(local.IP); name != "" {
		text += " on the interface " + name
	}
	return text
}

// interfaceOf returns the name of the interface of this machine that has the address.
func interfaceOf(ip net.IP) string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, candidate := range interfaces {
		addresses, err := candidate.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			if network, ok := address.(*net.IPNet); ok && network.IP.Equal(ip) {
				return candidate.Name
			}
		}
	}
	return ""
}

// probeNetwork lists the addresses of the network and tests them. A failure to list them
// gives a result with nothing to probe: the test never stops the person.
func (a AWS) probeNetwork(ctx context.Context, dial Dialer, network string,
	subnets []string) Reach {
	targets, err := a.probeTargets(ctx, network, subnets)
	if err != nil {
		return Reach{Status: ReachNothing, Text: "nothing to probe: " + err.Error()}
	}
	return probe(ctx, dial, targets)
}

// lines returns the result as lines of a log.
func (r Reach) lines() []string { return r.linesAbout("the network") }

// linesAbout returns the result of a test to target as lines of a log.
func (r Reach) linesAbout(target string) []string {
	lines := []string{"The test from this machine to " + target + ": " +
		strings.TrimSuffix(r.Text, ".") + "."}
	for _, tried := range r.Tried {
		lines = append(lines, "  "+tried)
	}
	if r.Route != "" {
		lines = append(lines, "  The route: "+r.Route+".")
	}
	return lines
}
