package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
	"github.com/statik/site-reliability-clanker/internal/iaptunnel/iaptunneltest"
	"github.com/statik/site-reliability-clanker/internal/tcprelay"
)

const (
	tunnelZone      = "us-central1-a"
	tunnelGroup     = "clanker-core"
	tunnelDashboard = "src-test.example.test"
	tunnelKeycloak  = "src-test-idp.example.test"
	tunnelToken     = "token-1"
)

func tunnelArgs(extra ...string) []string {
	return append([]string{"--cloud", "gcp", "--project", gcptest.DefaultID, "--zone",
		tunnelZone, "--group", tunnelGroup, "--dashboard", tunnelDashboard, "--keycloak",
		tunnelKeycloak}, extra...)
}

func TestParseTunnelNeedsEveryFlagAndGoogleCloud(t *testing.T) {
	o, err := parseTunnel(tunnelArgs())
	if err != nil || o.relayPort != 8443 || o.group != tunnelGroup {
		t.Fatalf("parseTunnel = %+v, %v; want the flags and relay port 8443", o, err)
	}
	cases := []struct {
		args []string
		want string
	}{
		{tunnelArgs("--cloud", "aws"), "needs --cloud gcp"},
		{tunnelArgs("--group", ""), "needs --project, --zone, --group"},
		{tunnelArgs("--keycloak", ""), "needs --project, --zone, --group"},
		{tunnelArgs("--relay-port", "0"), "--relay-port 0"},
		{tunnelArgs("extra"), "takes no argument"},
	}
	for _, c := range cases {
		if _, err := parseTunnel(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("parseTunnel(%q) = %v, want an error with %q", c.args, err, c.want)
		}
	}
}

// coreVM is an instance of the stand-in of Compute Engine. group is the managed instance
// group that created it, or "".
func coreVM(name, status, created, group string) *compute.Instance {
	i := &compute.Instance{Name: name, Status: status, CreationTimestamp: created,
		Zone: "https://www.googleapis.com/compute/v1/projects/" + gcptest.DefaultID +
			"/zones/" + tunnelZone, Metadata: &compute.Metadata{}}
	if group != "" {
		value := "projects/123/zones/" + tunnelZone + "/instanceGroupManagers/" + group
		i.Metadata.Items = []*compute.MetadataItems{{Key: "created-by", Value: &value}}
	}
	return i
}

func computeService(t *testing.T, project *gcptest.Project) *compute.Service {
	t.Helper()
	gcptest.Start(t, project)
	return project.Compute(t, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}))
}

func TestFindCoreInstanceTakesTheNewestRunningInstanceOfTheGroup(t *testing.T) {
	project := &gcptest.Project{Instances: []*compute.Instance{
		coreVM("clanker-core-old", "RUNNING", "2026-11-01T10:00:00.000-07:00", tunnelGroup),
		// Later than the first one, though its text sorts before it.
		coreVM("clanker-core-new", "RUNNING", "2026-11-01T09:30:00.000-08:00", tunnelGroup),
		coreVM("clanker-core-gone", "STOPPING", "2026-11-02T10:00:00.000-08:00",
			tunnelGroup),
		coreVM("other-vm", "RUNNING", "2026-11-03T10:00:00.000-08:00", "other-group"),
		coreVM("clanker-core-other-zone", "RUNNING", "2026-11-04T10:00:00.000-08:00",
			tunnelGroup),
	}}
	project.Instances[4].Zone = "us-central1-b"
	name, err := findCoreInstance(t.Context(), computeService(t, project), gcptest.DefaultID,
		tunnelZone, tunnelGroup)
	if err != nil || name != "clanker-core-new" {
		t.Fatalf("findCoreInstance = %q, %v; want clanker-core-new", name, err)
	}
}

func TestFindCoreInstanceTakesAnInstanceByName(t *testing.T) {
	project := &gcptest.Project{Instances: []*compute.Instance{
		coreVM("my-core", "RUNNING", "2026-11-01T10:00:00.000-08:00", "")}}
	name, err := findCoreInstance(t.Context(), computeService(t, project), gcptest.DefaultID,
		tunnelZone, "my-core")
	if err != nil || name != "my-core" {
		t.Fatalf("findCoreInstance = %q, %v; want my-core", name, err)
	}
}

func TestFindCoreInstanceExplainsWhyItFindsNone(t *testing.T) {
	cases := []struct {
		name      string
		instances []*compute.Instance
		fail      *gcptest.Error
		want      string
	}{
		{"none", nil, nil, "has no instance clanker-core and no instance of a managed"},
		{"stopped", []*compute.Instance{coreVM("clanker-core-1", "TERMINATED",
			"2026-11-01T10:00:00.000-08:00", tunnelGroup)}, nil,
			"clanker-core-1 is TERMINATED"},
		{"refused", nil, &gcptest.Error{Status: http.StatusForbidden, Reason: "forbidden",
			Message: "Required 'compute.instances.list' permission"},
			"this needs compute.instances.list"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			project := &gcptest.Project{Instances: c.instances}
			service := computeService(t, project)
			if c.fail != nil {
				project.Fail("compute.instances.list", *c.fail)
			}
			_, err := findCoreInstance(t.Context(), service, gcptest.DefaultID, tunnelZone,
				tunnelGroup)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("findCoreInstance = %v, want an error with %q", err, c.want)
			}
		})
	}
}

func TestTheRelayIsOffUnlessBothSettingsAreSet(t *testing.T) {
	log := captureLog(t)
	for _, getenv := range []func(string) string{
		func(string) string { return "" },
		func(name string) string {
			return map[string]string{tcprelay.AddrEnv: "127.0.0.1:0"}[name]
		},
	} {
		stop, err := startRelay(t.Context(), getenv)
		if err != nil {
			t.Fatalf("startRelay = %v, want the relay off", err)
		}
		stop()
	}
	if !strings.Contains(log.String(), "the relay of the tunnel is off") ||
		!strings.Contains(log.String(), tcprelay.TargetEnv+" is not set") ||
		strings.Contains(log.String(), "the relay forwards") {
		t.Fatalf("the log does not say that the relay is off and why:\n%s", log)
	}
	_, err := startRelay(t.Context(), func(name string) string {
		return map[string]string{tcprelay.AddrEnv: "127.0.0.1:0",
			tcprelay.TargetEnv: "no-port"}[name]
	})
	if err == nil || !strings.Contains(err.Error(), tcprelay.TargetEnv) {
		t.Fatalf("startRelay with a bad target = %v, want an error", err)
	}
}

var relayAddrPattern = regexp.MustCompile(`msg="the relay forwards" addr=(127\.0\.0\.1:\d+)`)

// The core on Google Cloud starts the relay port before it stands by.
func TestTheCoreOnGoogleCloudServesTheRelayPort(t *testing.T) {
	log := captureLog(t)
	target := echoServer(t)
	t.Setenv(tcprelay.AddrEnv, "127.0.0.1:0")
	t.Setenv(tcprelay.TargetEnv, target)
	metadata := metadataServer(t)
	previous := gcpCore
	gcpCore = func() gcpStandby { return testStandby(metadata, answeringDNS) }
	t.Cleanup(func() { gcpCore = previous })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- startUp(ctx, options{cloud: "gcp", addr: "127.0.0.1:0"}) }()
	defer func() {
		cancel()
		<-done
	}()
	relay := waitForLine(t, log, relayAddrPattern)
	conn, err := net.DialTimeout("tcp", relay, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "ping")
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 4)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
		t.Fatalf("the relay port answered %q, %v; want the echo of its target", got, err)
	}
	waitForLine(t, log, regexp.MustCompile(gcpStandbyLine))
}

// The whole path on this machine: the CONNECT proxy of `clanker tunnel`, the fake IAP
// relay, the relay port of a core, and an HTTPS server with the certificate of the two
// names in place of the load balancer. The client checks the TLS name, so TLS goes end to
// end. A replaced core is found again, and other hosts never reach IAP.
func TestTheTunnelReachesTheLoadBalancerWithItsRealCertificate(t *testing.T) {
	balancer, roots := loadBalancer(t)
	relayPort := corePort(t, balancer)
	project := gcptest.Start(t, &gcptest.Project{Token: tunnelToken,
		Instances: []*compute.Instance{coreVM("clanker-core-a", "RUNNING",
			"2026-11-01T10:00:00.000-08:00", tunnelGroup)}})
	iap := iaptunneltest.Start(t, &iaptunneltest.Relay{
		Backends: map[iaptunnel.Target]string{coreTarget("clanker-core-a"): relayPort}},
		tunnelToken)
	proxy := startTunnel(t, project, iap)

	client := proxyClient(proxy, roots)
	for _, host := range []string{tunnelDashboard, tunnelKeycloak} {
		if body := fetch(t, client, "https://"+host+"/"); body != "load balancer: "+host {
			t.Fatalf("https://%s/ answered %q", host, body)
		}
	}

	before := len(iap.Handshakes())
	_, err := client.Get("https://other.example.test/")
	if err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Fatalf("a request for another host = %v, want the refusal of the proxy", err)
	}
	if after := len(iap.Handshakes()); after != before {
		t.Fatalf("a refused host made %d handshakes with IAP, want none", after-before)
	}

	project.Update(func(p *gcptest.Project) {
		p.Instances = []*compute.Instance{coreVM("clanker-core-b", "RUNNING",
			"2026-11-02T10:00:00.000-08:00", tunnelGroup)}
	})
	iap.SetBackends(map[iaptunnel.Target]string{coreTarget("clanker-core-b"): relayPort})
	client = proxyClient(proxy, roots)
	if body := fetch(t, client, "https://"+tunnelDashboard+"/"); body !=
		"load balancer: "+tunnelDashboard {
		t.Fatalf("after the replacement of the core, the dashboard answered %q", body)
	}
	if n := len(project.Calls("compute.instances.list")); n != 2 {
		t.Fatalf("%d lookups of the core, want 2: one at the start, one after the refusal", n)
	}
}

func TestTheTunnelStopsWhenTheFirstStreamFails(t *testing.T) {
	project := gcptest.Start(t, &gcptest.Project{Token: tunnelToken,
		Instances: []*compute.Instance{coreVM("clanker-core-a", "RUNNING",
			"2026-11-01T10:00:00.000-08:00", tunnelGroup)}})
	iap := iaptunneltest.Start(t, &iaptunneltest.Relay{Refuse: 4033}, tunnelToken)
	err := runTunnel(t.Context(), tunnelArgs(), testTunnelEnv(project, iap, io.Discard))
	var refused *iaptunnel.CloseError
	if !errors.As(err, &refused) || refused.Code != 4033 {
		t.Fatalf("runTunnel = %v, want the refusal 4033 of IAP", err)
	}
}

func coreTarget(instance string) iaptunnel.Target {
	return iaptunnel.Target{Project: gcptest.DefaultID, Zone: tunnelZone, Instance: instance,
		Interface: "nic0", Port: defaultRelayPort}
}

func testTunnelEnv(project *gcptest.Project, iap *iaptunneltest.Relay, out io.Writer) tunnelEnv {
	return tunnelEnv{out: out, iapURL: iap.URL(),
		compute: []option.ClientOption{option.WithEndpoint(project.URL() + "/compute/v1/")},
		tokens: func(context.Context) (oauth2.TokenSource, error) {
			return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: tunnelToken}), nil
		}}
}

var proxyLinePattern = regexp.MustCompile(regexp.QuoteMeta(tunnelProxyLine) +
	`(127\.0\.0\.1:\d+) for`)

// startTunnel runs `clanker tunnel` until the test ends and returns the address of its
// proxy from the line that the app reads.
func startTunnel(t *testing.T, project *gcptest.Project, iap *iaptunneltest.Relay) string {
	t.Helper()
	out := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runTunnel(ctx, tunnelArgs(), testTunnelEnv(project, iap, out)) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("runTunnel = %v", err)
		}
	})
	return waitForLine(t, out, proxyLinePattern)
}

func proxyClient(proxy string, roots *x509.CertPool) *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:             http.ProxyURL(&url.URL{Scheme: "http", Host: proxy}),
		TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true}}
}

func fetch(t *testing.T, client *http.Client, address string) string {
	t.Helper()
	response, err := client.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.TLS == nil || response.TLS.PeerCertificates[0].VerifyHostname(
		response.Request.URL.Hostname()) != nil {
		t.Fatalf("%s did not come over TLS with the certificate of its name", address)
	}
	return string(body)
}

// loadBalancer serves HTTPS on a loopback port with a certificate for the dashboard and
// Keycloak, and returns its address and the pool that trusts the certificate.
func loadBalancer(t *testing.T) (string, *x509.CertPool) {
	t.Helper()
	certificate, roots := selfSigned(t, tunnelDashboard, tunnelKeycloak)
	server := httptest.NewUnstartedServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "load balancer: "+r.Host)
		}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate},
		MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.Listener.Addr().String(), roots
}

func selfSigned(t *testing.T, names ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1),
		Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true,
		BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}, roots
}

// corePort serves the relay port of a core that forwards to target, and returns its
// address.
func corePort(t *testing.T, target string) string {
	t.Helper()
	relay := &tcprelay.Relay{Target: target}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		relay.Serve(ctx, listener)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return listener.Addr().String()
}

func echoServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}

// waitForLine waits for a match of pattern in out and returns its first group, or the
// match when the pattern has no group.
func waitForLine(t *testing.T, out *syncBuffer, pattern *regexp.Regexp) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if match := pattern.FindStringSubmatch(out.String()); match != nil {
			return match[len(match)-1]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no line matches %s:\n%s", pattern, out)
	return ""
}
