package setup

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	compute "google.golang.org/api/compute/v1"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
	"github.com/statik/site-reliability-clanker/internal/iaptunnel/iaptunneltest"
	"github.com/statik/site-reliability-clanker/internal/release"
)

// The core of the stage of the environment test: its host name, its group and its VM.
const (
	stageDashboard = "src-test.gcp.example.com"
	stageGroup     = "clanker-test-core"
	stageCore      = "clanker-test-core-x1b2"
)

// coreLines are the lines of the serial port of a core that starts.
const coreLines = "time=2026-12-04T09:30:01Z level=INFO msg=\"the core started\" " +
	"cloud=gcp\r\ntime=2026-12-04T09:30:02Z level=INFO msg=\"settings read from Secret " +
	"Manager\"\r\ntime=2026-12-04T09:30:05Z level=INFO msg=\"control plane listens\"\r\n"

// coreFixture is what phase 2 reads of a project of gcptest and of this machine: a disk image
// and a runner image of a development build, the group of the core and its serial port, the
// firewall rule of the relay, and the load balancer of the dashboard on a loopback port with
// a certificate of its name.
type coreFixture struct {
	t                 *testing.T
	project           *gcptest.Project
	installer         *GCPInstaller
	host, group, core string
	asset, info       string
	want              release.CoreImage
	dashboard         string
	roots             *x509.CertPool
	// health is what /healthz of the dashboard answers.
	health atomic.Int32
	// flaky is how many more requests of /healthz answer by turns 200 and 503, as the
	// proxies of the load balancer do while they learn the health of a new core.
	flaky atomic.Int32
	// registry holds the runner index of the development build in dev/runner, and is the
	// image registry of the home too, below <project>/<home>.
	registry *testRegistry
	runner   release.Image
	// writers are the Authorization headers of the writes to the registry since
	// forgetWriters.
	writersMu sync.Mutex
	writers   []string
}

// newCoreFixture gives the project and the installer the core of the environment.
func newCoreFixture(t *testing.T, project *gcptest.Project, installer *GCPInstaller,
	env, domain string) *coreFixture {
	t.Helper()
	name := "clanker-" + env + "-core"
	f := &coreFixture{t: t, project: project, installer: installer,
		host: "src-" + env + "." + domain, group: name, core: name + "-x1b2"}
	f.health.Store(http.StatusOK)
	f.asset, f.info, f.want = diskImage(t, t.TempDir(), "disk image 1")
	installer.CoreImage, installer.CoreImageInfo = f.asset, f.info
	f.dashboard, f.roots = f.dashboardServer()
	f.addRunner(project.ID + "/" + name)
	project.Update(func(p *gcptest.Project) {
		p.Buckets = []string{name + "-" + p.ID}
		if p.Survey == nil {
			p.Survey = &gcptest.Survey{}
		}
		p.Survey.Enabled = append(p.Survey.Enabled, "iap.googleapis.com")
		if p.Resources == nil {
			p.Resources = map[string][]any{}
		}
		p.Resources["global/firewalls"] = []any{relayRule(name + "-iap-relay")}
		p.ManagedInstances = map[string][][]*compute.ManagedInstance{
			name: startingCore(f.core, 1)}
		p.Serial = map[string]string{f.core: coreLines}
	})
	installer.HTTP = f.networkClient(nil)
	// No test reaches the TCP forwarding of Google: a test that needs it starts the fake relay
	// (tunnel).
	installer.IAP = "ws://127.0.0.1:9/v4"
	return f
}

// addRunner starts the registry of the runner image of the development build, which is the
// image registry of the home of the tofu stand-in, below home.
func (f *coreFixture) addRunner(home string) {
	f.registry = newTestRegistry(f.t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				f.writersMu.Lock()
				f.writers = append(f.writers, r.Header.Get("Authorization"))
				f.writersMu.Unlock()
			}
			next.ServeHTTP(w, r)
		})
	})
	f.runner, _ = f.registry.pushRunnerIndex(f.t, "dev/runner", "dev")
	f.forgetWriters()
	f.installer.RunnerImage = f.runner.Reference()
	f.t.Setenv("SRC_FIXTURE_IMAGE_REGISTRY", f.registry.host+"/"+home)
}

// forgetWriters forgets the writes to the registry so far, such as a push of a test.
func (f *coreFixture) forgetWriters() {
	f.writersMu.Lock()
	defer f.writersMu.Unlock()
	f.writers = nil
}

// runnerWriters returns the Authorization headers of the writes of the installer to the
// registry, once each.
func (f *coreFixture) runnerWriters() []string {
	f.writersMu.Lock()
	defer f.writersMu.Unlock()
	writers := slices.Clone(f.writers)
	slices.Sort(writers)
	return slices.Compact(writers)
}

// addCore gives the stage the core of phase 2.
func (s *gcpStage) addCore() {
	s.core = newCoreFixture(s.t, s.project, s.installer, "test", "gcp.example.com")
}

// diskImage writes a disk image and its description in dir, as scripts/release/coreimage
// writes them.
func diskImage(t *testing.T, dir, content string) (string, string, release.CoreImage) {
	t.Helper()
	asset := filepath.Join(dir, "clanker-core-gcp-amd64.tar.gz")
	if err := os.WriteFile(asset, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	want := release.CoreImage{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content)),
		DiskSize: release.GCPDiskUnit, Nanos: release.Nanos}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	info := filepath.Join(dir, "gcp-amd64.json")
	if err := os.WriteFile(info, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return asset, info, want
}

// startingCore is a group whose VM appears after the apply started, then answers its health
// check.
func startingCore(name string, id uint64) [][]*compute.ManagedInstance {
	return [][]*compute.ManagedInstance{nil, {coreVM(name, id, "STAGING", "")},
		{coreVM(name, id, "RUNNING", "UNKNOWN")}, {coreVM(name, id, "RUNNING", "HEALTHY")}}
}

// coreVM is a VM of the group of the core.
func coreVM(name string, id uint64, status, health string) *compute.ManagedInstance {
	return &compute.ManagedInstance{Name: name, Id: id, InstanceStatus: status,
		CurrentAction: "VERIFYING", InstanceHealth: []*compute.ManagedInstanceInstanceHealth{
			{DetailedHealthState: health}}}
}

func relayRule(name string) *compute.Firewall {
	return &compute.Firewall{Name: name, SourceRanges: []string{iapRange},
		Allowed: []*compute.FirewallAllowed{{IPProtocol: "tcp", Ports: []string{"8443"}}}}
}

// dashboardServer serves the load balancer of the dashboard with a certificate of its name.
func (f *coreFixture) dashboardServer() (string, *x509.CertPool) {
	certificate, roots := selfSignedName(f.t, f.host)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {
		if r.URL.Path != "/healthz" || r.Host != f.host {
			http.NotFound(w, r)
			return
		}
		if left := f.flaky.Add(-1); left >= 0 && left%2 == 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintln(w, "no healthy upstream")
			return
		}
		status := int(f.health.Load())
		w.WriteHeader(status)
		if status == http.StatusOK {
			fmt.Fprintln(w, "ok")
			return
		}
		fmt.Fprintln(w, "the core is waiting for the writer lock")
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate},
		MinVersion: tls.VersionTLS12}
	server.StartTLS()
	f.t.Cleanup(server.Close)
	return server.Listener.Addr().String(), roots
}

// networkClient is this machine with a path into the network: the name of the dashboard
// leads to its load balancer, and the rest to where it is. dial, when set, refuses or
// changes each connection.
func (f *coreFixture) networkClient(dial func(address string) (string, error)) *http.Client {
	var dialer net.Dialer
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: f.roots,
		MinVersion: tls.VersionTLS12}}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn,
		error) {
		if dial != nil {
			var err error
			if address, err = dial(address); err != nil {
				return nil, err
			}
		}
		if address == f.host+":443" {
			address = f.dashboard
		}
		return dialer.DialContext(ctx, network, address)
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

// tunnel gives the installer the TCP forwarding of IAP: a stream to the relay port of the
// VM of the core reaches the load balancer of the dashboard.
func (f *coreFixture) tunnel() *iaptunneltest.Relay {
	relay := iaptunneltest.Start(f.t, &iaptunneltest.Relay{Backends: map[iaptunnel.Target]string{
		{Project: f.project.ID, Zone: "us-central1-a", Instance: f.core, Interface: "nic0",
			Port: gcpRelayPort}: f.dashboard}}, "fixture-token")
	f.installer.IAP = relay.URL()
	return relay
}

// tunnel gives the stage the fake TCP forwarding of IAP.
func (s *gcpStage) tunnel() *iaptunneltest.Relay { return s.core.tunnel() }

// networkClient is the client of the stage with a path into the network.
func (s *gcpStage) networkClient(dial func(address string) (string, error)) *http.Client {
	return s.core.networkClient(dial)
}

// selfSignedName is a certificate of the names and the pool that trusts it.
func selfSignedName(t *testing.T, names ...string) (tls.Certificate, *x509.CertPool) {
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
