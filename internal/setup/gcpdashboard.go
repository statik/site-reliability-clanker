package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/serviceusage/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
)

// reachTime is how long the step waits until the dashboard answers /healthz with 200: after
// the group reports the core healthy on /livez, the core takes the writer lock of its
// database and reads the discovery document of Keycloak.
const reachTime = 10 * time.Minute

// steadyAnswers is how many answers of 200 in a row the step needs, each on a new
// connection. Just after the group joins the backend service, the proxies of the load
// balancer learn the health of the core one by one: for some minutes a new connection can
// reach a proxy that answers 503 "no healthy upstream" while others reach the core.
const steadyAnswers = 10

// gcpRelayPort is the relay port of the core (CLANKER_RELAY_ADDR), which the IAP tunnel
// reaches, and iapRange the range from which IAP connects.
const (
	gcpRelayPort = 8443
	iapRange     = "35.235.240.0/20"
)

// reachDashboard asks the dashboard for /healthz through the load balancer, with the real
// name and certificate. With the access through the network this machine asks it directly.
// With the tunnel it asks it through an IAP tunnel to the relay port of the core, which
// forwards to the load balancer, as the window of the desktop app does.
func (r *gcpRun) reachDashboard(ctx context.Context) error {
	address := r.record.Outputs.CoreURL + "/healthz"
	client, through, err := r.dashboardClient(ctx)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	if err := r.awaitDashboard(ctx, client, address, through); err != nil {
		return err
	}
	r.log("This machine reached the dashboard through %s: %s answers 200.", through, address)
	return nil
}

// dashboardWait is what the wait for the dashboard knows between its tries.
type dashboardWait struct {
	client   *http.Client
	address  string
	through  string
	limit    time.Duration
	answer   string
	refused  error
	unsteady bool
}

// awaitDashboard asks for the address until it answers 200 steadyAnswers times in a row, up
// to the reach time. A refusal of the tunnel ends the wait at once.
func (r *gcpRun) awaitDashboard(ctx context.Context, client *http.Client, address,
	through string) error {
	limit := cmp.Or(r.GCPInstaller.reachTime, reachTime)
	wait := dashboardWait{client: client, address: address, through: through, limit: limit}
	reached, err := r.poll(ctx, int(limit/r.wait())+1, func(try int) bool {
		return r.tryDashboard(ctx, &wait, try)
	})
	switch {
	case err != nil:
		return err
	case wait.refused != nil:
		return wait.refused
	case !reached:
		return fmt.Errorf("the dashboard does not answer %s with 200 through %s after %s: "+
			"%s. Run the installation again: it goes on from this step", address, through,
			limit, wait.answer)
	}
	return nil
}

// tryDashboard makes one try of the wait and says whether the wait is over.
func (r *gcpRun) tryDashboard(ctx context.Context, wait *dashboardWait, try int) bool {
	var ok int
	ok, wait.answer, wait.refused = steadyHealth(ctx, wait.client, wait.address,
		steadyAnswers)
	switch {
	case ok == steadyAnswers || wait.refused != nil:
		return true
	case ok > 0 && !wait.unsteady:
		wait.unsteady = true
		r.log("The dashboard answered 200 through %s, then %s: the proxies of the load "+
			"balancer still learn that the core is healthy. The step waits for %d answers "+
			"of 200 in a row.", wait.through, wait.answer, steadyAnswers)
	case try == 1:
		r.log("The dashboard does not answer yet through %s (%s). The step waits up to %s.",
			wait.through, wait.answer, wait.limit)
	}
	return false
}

// steadyHealth asks for /healthz up to n times, each on a new connection, so that the load
// balancer can send each to another of its proxies. It stops at the first answer that is not
// 200, and returns how many answers were 200, the last answer, and a refusal of the tunnel.
func steadyHealth(ctx context.Context, client *http.Client, address string, n int) (int, string,
	error) {
	var answer string
	for ok := range n {
		status, text, refused := getHealth(ctx, client, address)
		client.CloseIdleConnections()
		if status != http.StatusOK || refused != nil {
			return ok, text, refused
		}
		answer = text
	}
	return n, answer, nil
}

// getHealth asks for /healthz once and says what answered: the status and the body, or the
// error. A refusal of the tunnel, which no wait changes, is the error too.
func getHealth(ctx context.Context, client *http.Client, address string) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, err.Error(), err
	}
	response, err := client.Do(request)
	var refusal tunnelRefusal
	if errors.As(err, &refusal) {
		return 0, err.Error(), refusal
	}
	if err != nil {
		return 0, err.Error(), nil
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 2048))
	if err != nil {
		return 0, err.Error(), nil
	}
	return response.StatusCode, fmt.Sprintf("HTTP %d %s", response.StatusCode,
		strings.TrimSpace(string(body))), nil
}

// tunnelRefusal is a refusal of IAP that a wait does not change, such as a missing role,
// with what to do.
type tunnelRefusal struct{ error }

func (r tunnelRefusal) Unwrap() error { return r.error }

// dashboardClient returns the client that reaches the load balancer, and in words how.
func (r *gcpRun) dashboardClient(ctx context.Context) (*http.Client, string, error) {
	base := r.HTTP
	if base == nil {
		base = &http.Client{Timeout: 30 * time.Second}
	}
	if r.record.Access != AccessTunnel {
		return base, "the network", nil
	}
	instance, err := r.checkTunnel(ctx)
	if err != nil {
		return nil, "", err
	}
	host := hostOf(r.record.Outputs.CoreURL)
	target := iaptunnel.Target{Project: r.vars.Project, Zone: r.record.Outputs.CoreZone,
		Instance: instance, Port: gcpRelayPort}
	transport := tunnelTransport(base, host,
		&iaptunnel.Dialer{Tokens: r.Tokens, URL: r.IAP}, target)
	through := fmt.Sprintf("the IAP tunnel to port %d of %s", gcpRelayPort, instance)
	return &http.Client{Transport: transport, Timeout: cmp.Or(base.Timeout, 30*time.Second)},
		through, nil
}

// tunnelTransport is a transport whose connections to host on port 443 are streams of the
// IAP tunnel to the relay port of the core, and which connects to nothing else. TLS goes
// through the stream with the name of host, as from the window of the app.
func tunnelTransport(base *http.Client, host string, dialer *iaptunnel.Dialer,
	target iaptunnel.Target) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if own, ok := base.Transport.(*http.Transport); ok {
		transport = own.Clone()
	}
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, _, address string) (net.Conn, error) {
		if address != net.JoinHostPort(host, "443") {
			return nil, fmt.Errorf("the tunnel reaches %s:443 only, not %s", host, address)
		}
		stream, err := dialer.Dial(ctx, target)
		if err != nil {
			return nil, tunnelAdvice(err)
		}
		return streamConn{ReadWriteCloser: stream, remote: address}, nil
	}
	return transport
}

// tunnelAdvice says what to do when IAP refuses the tunnel.
func tunnelAdvice(err error) error {
	var handshake *iaptunnel.HandshakeError
	var closed *iaptunnel.CloseError
	switch {
	case errors.As(err, &handshake) && (handshake.Status == http.StatusUnauthorized ||
		handshake.Status == http.StatusForbidden),
		errors.As(err, &closed) && closed.Code == 4033:
		return tunnelRefusal{fmt.Errorf("%w. You need the role roles/iap.tunnelResourceAccessor "+
			"(IAP-secured Tunnel User) on the project, for example with the condition "+
			"destination.port == %d, and compute.instances.list: get them, then run the "+
			"installation again. It goes on from this step", err, gcpRelayPort)}
	case errors.As(err, &closed) && closed.Code == 4003:
		return fmt.Errorf("%w. Check the firewall rule of the relay and the serial port of "+
			"the core, which logs the relay when it starts", err)
	}
	return err
}

// streamConn is a stream of the IAP tunnel as a connection. It has no deadlines: the
// context of each request bounds it.
type streamConn struct {
	io.ReadWriteCloser
	remote string
}

func (streamConn) LocalAddr() net.Addr              { return tunnelAddr("127.0.0.1:0") }
func (c streamConn) RemoteAddr() net.Addr           { return tunnelAddr(c.remote) }
func (streamConn) SetDeadline(time.Time) error      { return nil }
func (streamConn) SetReadDeadline(time.Time) error  { return nil }
func (streamConn) SetWriteDeadline(time.Time) error { return nil }

// tunnelAddr is an address at an end of a stream of the tunnel.
type tunnelAddr string

func (a tunnelAddr) Network() string { return "iap" }
func (a tunnelAddr) String() string  { return string(a) }

// checkTunnel checks what the tunnel needs before it opens one: the API of IAP, the
// firewall rule from IAP to the relay port of the core, and a running VM of the core,
// whose name it returns.
func (r *gcpRun) checkTunnel(ctx context.Context) (string, error) {
	if err := r.checkIAPService(ctx); err != nil {
		return "", err
	}
	service, err := r.compute(ctx)
	if err != nil {
		return "", err
	}
	if err := r.checkRelayRule(ctx, service); err != nil {
		return "", err
	}
	return r.runningCore(ctx, service)
}

// checkIAPService checks that the API of IAP is enabled in the project.
func (r *gcpRun) checkIAPService(ctx context.Context) error {
	service, err := serviceusage.NewService(ctx, r.options("/serviceusage/")...)
	if err != nil {
		return fmt.Errorf("make the client of Service Usage: %w", err)
	}
	enabled, err := gcpsurvey.EnabledAPIs(ctx, service, r.vars.Project)
	if err != nil {
		return fmt.Errorf("list the enabled APIs of the project %s: %w", r.vars.Project, err)
	}
	if !enabled["iap.googleapis.com"] {
		return fmt.Errorf("the API of IAP (iap.googleapis.com) is not enabled in the project "+
			"%s, and the tunnel needs it: phase 1 enables it. Run the installation from its "+
			"first step", r.vars.Project)
	}
	return nil
}

// checkRelayRule checks the firewall rule that admits IAP to the relay port of the core.
func (r *gcpRun) checkRelayRule(ctx context.Context, service *compute.Service) error {
	name := r.homePrefix() + "-iap-relay"
	rule, err := service.Firewalls.Get(r.vars.Project, name).Context(ctx).Do()
	if googleStatus(err) == http.StatusNotFound {
		return fmt.Errorf("the firewall rule %s, which admits IAP to the relay port %d of the "+
			"core, is missing: phase 1 makes it. Run the installation from its first step",
			name, gcpRelayPort)
	}
	if err != nil {
		return fmt.Errorf("read the firewall rule %s: %w", name, err)
	}
	port := strconv.Itoa(gcpRelayPort)
	allows := slices.ContainsFunc(rule.Allowed, func(allowed *compute.FirewallAllowed) bool {
		return allowed.IPProtocol == "tcp" && slices.Contains(allowed.Ports, port)
	})
	if rule.Disabled || !allows || !slices.Contains(rule.SourceRanges, iapRange) {
		return fmt.Errorf("the firewall rule %s does not admit %s to TCP %d: phase 1 makes "+
			"it so. Run the installation from its first step", name, iapRange, gcpRelayPort)
	}
	return nil
}

// runningCore returns the name of the running VM of the group of the core.
func (r *gcpRun) runningCore(ctx context.Context, service *compute.Service) (string, error) {
	group, zone := r.record.Outputs.CoreGroup, r.record.Outputs.CoreZone
	answer, err := service.InstanceGroupManagers.ListManagedInstances(r.vars.Project, zone,
		group).Context(ctx).Do()
	if err != nil {
		return "", fmt.Errorf("list the VMs of the group %s of the core: %w", group, err)
	}
	for _, member := range answer.ManagedInstances {
		if member.InstanceStatus == "RUNNING" {
			return member.Name, nil
		}
	}
	return "", fmt.Errorf("the group %s of the core in %s has no running VM", group, zone)
}
