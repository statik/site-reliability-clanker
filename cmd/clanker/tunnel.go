package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"

	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
	"github.com/statik/site-reliability-clanker/internal/tunnelproxy"
)

const tunnelUsage = `usage: clanker tunnel --cloud gcp --project ID --zone ZONE --group NAME
         --dashboard HOST --keycloak HOST [--relay-port 8443]`

// tunnelProxyLine starts the line that names the address of the proxy. The macOS app reads
// it (TunnelProcess.proxyPort in macos/App/Tunnel), so it must not change.
const tunnelProxyLine = "The proxy of the tunnel listens on http://"

// defaultRelayPort is the relay port of the core (CLANKER_RELAY_ADDR).
const defaultRelayPort = 8443

// tunnelOptions are the flags of `clanker tunnel`.
type tunnelOptions struct {
	project, zone, group string
	dashboard, keycloak  string
	relayPort            int
}

// tunnelEnv is what `clanker tunnel` reaches. A test replaces each part.
type tunnelEnv struct {
	// tokens gives the Google credentials (gcpTokens).
	tokens func(context.Context) (oauth2.TokenSource, error)
	// compute are more options of the client of Compute Engine, such as a test endpoint.
	compute []option.ClientOption
	// iapURL is the base address of the TCP forwarding of IAP, iaptunnel.DefaultURL when "".
	iapURL string
	out    io.Writer
}

// defaultTunnelEnv signs in as `clanker gcp survey` does and reaches Google.
func defaultTunnelEnv() tunnelEnv {
	return tunnelEnv{out: os.Stdout, tokens: func(ctx context.Context) (oauth2.TokenSource,
		error) {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find the home directory for the Google credentials: %w",
				err)
		}
		return gcpTokens(ctx, os.Getenv, home)
	}}
}

func parseTunnel(args []string) (tunnelOptions, error) {
	flags := flag.NewFlagSet("clanker tunnel", flag.ContinueOnError)
	cloud := flags.String("cloud", "", "the cloud of the control plane: gcp")
	o := tunnelOptions{}
	flags.StringVar(&o.project, "project", "", "ID of the Google Cloud project of the core")
	flags.StringVar(&o.zone, "zone", "", "zone of the core")
	flags.StringVar(&o.group, "group", "", "managed instance group of the core, or the name "+
		"of its instance")
	flags.StringVar(&o.dashboard, "dashboard", "", "host name of the dashboard")
	flags.StringVar(&o.keycloak, "keycloak", "", "host name of Keycloak")
	flags.IntVar(&o.relayPort, "relay-port", defaultRelayPort, "relay port of the core")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() > 0 {
		return o, fmt.Errorf("clanker tunnel takes no argument %q\n%s", flags.Arg(0),
			tunnelUsage)
	}
	if *cloud != "gcp" {
		return o, fmt.Errorf("clanker tunnel needs --cloud gcp: the tunnel on another cloud "+
			"is not built yet\n%s", tunnelUsage)
	}
	return o, o.check()
}

func (o tunnelOptions) check() error {
	if slices.Contains([]string{o.project, o.zone, o.group, o.dashboard, o.keycloak}, "") {
		return fmt.Errorf("clanker tunnel needs --project, --zone, --group, --dashboard "+
			"and --keycloak\n%s", tunnelUsage)
	}
	if o.relayPort < 1 || o.relayPort > 65535 {
		return fmt.Errorf("--relay-port %d is not 1 to 65535", o.relayPort)
	}
	return nil
}

// runTunnel runs `clanker tunnel`: it finds the current instance of the core, opens a
// stream of the IAP tunnel to its relay port to check the path, and serves the CONNECT
// proxy of the web view of the app on a random port of 127.0.0.1 until ctx ends.
func runTunnel(ctx context.Context, args []string, env tunnelEnv) error {
	o, err := parseTunnel(args)
	if err != nil {
		return err
	}
	tokens, err := env.tokens(ctx)
	if err != nil {
		return err
	}
	service, err := compute.NewService(ctx, append([]option.ClientOption{
		option.WithTokenSource(tokens)}, env.compute...)...)
	if err != nil {
		return fmt.Errorf("make the client of Compute Engine: %w", err)
	}
	core := &coreTunnel{iap: &iaptunnel.Dialer{Tokens: tokens, URL: env.iapURL},
		find: func(ctx context.Context) (string, error) {
			return findCoreInstance(ctx, service, o.project, o.zone, o.group)
		},
		target: iaptunnel.Target{Project: o.project, Zone: o.zone, Port: o.relayPort}}
	if err := core.open(ctx); err != nil {
		return err
	}
	proxy, err := tunnelproxy.New([]string{o.dashboard, o.keycloak}, core.Dial, nil)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("the proxy of the tunnel cannot listen on 127.0.0.1: %w", err)
	}
	fmt.Fprintf(env.out, "The tunnel reaches port %d of the core %s in %s through IAP.\n",
		o.relayPort, core.instance(), o.zone)
	fmt.Fprintf(env.out, "%s%s for https://%s and https://%s only. Ctrl+C stops it.\n",
		tunnelProxyLine, listener.Addr(), o.dashboard, o.keycloak)
	return proxy.Serve(ctx, listener)
}

// coreTunnel opens streams of the IAP tunnel to the relay port of the current instance of
// the core. A replaced core has a new name, so a stream that IAP refuses looks the instance
// up again and tries once more.
type coreTunnel struct {
	iap  *iaptunnel.Dialer
	find func(context.Context) (string, error)

	mu     sync.Mutex
	target iaptunnel.Target
}

// open finds the instance and opens one stream to check the path, then closes it.
func (c *coreTunnel) open(ctx context.Context) error {
	name, err := c.find(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.target.Instance = name
	c.mu.Unlock()
	stream, err := c.Dial(ctx)
	if err != nil {
		return err
	}
	return stream.Close()
}

func (c *coreTunnel) instance() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.target.Instance
}

// Dial opens one stream. After a refusal of IAP, such as 4047 for an instance that is gone,
// it looks the instance up again, and tries the new one if the name changed.
func (c *coreTunnel) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	c.mu.Lock()
	target := c.target
	c.mu.Unlock()
	stream, err := c.iap.Dial(ctx, target)
	if err == nil {
		return stream, nil
	}
	var refused *iaptunnel.CloseError
	if !errors.As(err, &refused) {
		return nil, err
	}
	name, findErr := c.find(ctx)
	if findErr != nil {
		return nil, fmt.Errorf("%w; then the core was not found again: %w", err, findErr)
	}
	if name == target.Instance {
		return nil, err
	}
	slog.Info("the core has a new instance; the tunnel goes to it", "old", target.Instance,
		"new", name)
	c.mu.Lock()
	c.target.Instance = name
	target = c.target
	c.mu.Unlock()
	stream, err = c.iap.Dial(ctx, target)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

// createdByKey is the metadata key that Compute Engine puts on an instance of a managed
// instance group: the address of the group, which ends with instanceGroupManagers/<name>.
const createdByKey = "created-by"

// findCoreInstance returns the running instance of the core in the zone: the instance
// named group, or an instance of the managed instance group named group. With more than
// one, it takes the newest, the one that stays after a replacement. It needs only
// compute.instances.list.
func findCoreInstance(ctx context.Context, service *compute.Service, project, zone,
	group string) (string, error) {
	var found []*compute.Instance
	err := service.Instances.List(project, zone).Pages(ctx,
		func(page *compute.InstanceList) error {
			for _, instance := range page.Items {
				if instance.Name == group || createdByGroup(instance, group) {
					found = append(found, instance)
				}
			}
			return nil
		})
	if err != nil {
		return "", fmt.Errorf("list the instances of zone %s of project %s to find the "+
			"core (this needs compute.instances.list): %w", zone, project, err)
	}
	running := slices.DeleteFunc(slices.Clone(found), func(i *compute.Instance) bool {
		return i.Status != "RUNNING"
	})
	if len(running) == 0 {
		return "", noRunningCore(found, project, zone, group)
	}
	newest := slices.MaxFunc(running, func(a, b *compute.Instance) int {
		return created(a).Compare(created(b))
	})
	return newest.Name, nil
}

// created is when Compute Engine created the instance. The offsets of its timestamps
// change with daylight saving time, so they are compared as times, not as text.
func created(instance *compute.Instance) time.Time {
	at, err := time.Parse(time.RFC3339, instance.CreationTimestamp)
	if err != nil {
		return time.Time{}
	}
	return at
}

// createdByGroup says whether a managed instance group named group created the instance.
func createdByGroup(instance *compute.Instance, group string) bool {
	if instance.Metadata == nil {
		return false
	}
	for _, item := range instance.Metadata.Items {
		if item.Key == createdByKey && item.Value != nil &&
			strings.HasSuffix(*item.Value, "/instanceGroupManagers/"+group) {
			return true
		}
	}
	return false
}

func noRunningCore(found []*compute.Instance, project, zone, group string) error {
	if len(found) == 0 {
		return fmt.Errorf("zone %s of project %s has no instance %s and no instance of a "+
			"managed instance group %s: check --project, --zone and --group", zone, project,
			group, group)
	}
	states := []string{}
	for _, instance := range found {
		states = append(states, instance.Name+" is "+instance.Status)
	}
	return fmt.Errorf("no instance of the core %s runs in zone %s: %s", group, zone,
		strings.Join(states, ", "))
}
