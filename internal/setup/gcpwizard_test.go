package setup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/certificatemanager/v1"
	compute "google.golang.org/api/compute/v1"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// wizardOnGCP is a wizard signed in to Google, with beta-project surveyed in us-central1, the
// tofu stand-in and Keycloak behind a local server.
func wizardOnGCP(t *testing.T) (*Server, http.Handler, *gcptest.Project) {
	t.Helper()
	server, handler, _, project := gcpSurveyed(t)
	if code, answer := post(t, server, handler, "/api/gcp/survey",
		`{"region":"us-central1"}`); code != http.StatusOK {
		t.Fatalf("survey: status %d, %v", code, answer)
	}
	stand, err := filepath.Abs(filepath.Join("testdata", "gcp-tofu"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stand+string(os.PathListSeparator)+"/usr/bin"+
		string(os.PathListSeparator)+"/bin")
	t.Setenv("SRC_FIXTURE_STATE", t.TempDir())
	var issuer string
	keycloak := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		_ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer})
	}))
	t.Cleanup(keycloak.Close)
	issuer = keycloak.URL + "/realms/clanker"
	t.Setenv("SRC_FIXTURE_IDP_URL", keycloak.URL)
	name := project.CertificateName("us-central1", "clanker-prod-core")
	project.Update(func(p *gcptest.Project) {
		// The fixture of the survey trusts no image of this project. The install needs both.
		p.Survey.Policies["compute.trustedImageProjects"] = policyAllowing(
			"projects/beta-project", "projects/cos-cloud")
		// The image of the core boots without UEFI, so a project that requires Shielded VM
		// refuses it.
		delete(p.Survey.Policies, "compute.requireShieldedVm")
		// The person of the fixture lacks run.jobs.create, which the installation needs.
		p.Survey.Lacking = nil
		p.Resources = map[string][]any{"regions/us-central1/subnetworks": {
			&compute.Subnetwork{Name: "apps", IpCidrRange: "10.20.0.0/20",
				Network:               gcpComputeBase + "projects/beta-project/global/networks/net",
				PrivateIpGoogleAccess: true}}}
		p.Certificates = map[string][]*certificatemanager.Certificate{
			name: {gcptest.ManagedCertificate(name, "ACTIVE")}}
	})
	server.cfg.GCP = GCPInstaller{Root: t.TempDir(), Wait: time.Millisecond,
		Resolve: func(context.Context, string) ([]string, error) {
			return []string{"10.20.0.5"}, nil
		},
		LookupNS:  func(context.Context, string) ([]string, error) { return zoneServers, nil },
		Layers:    &fakeGCPLayers{project: project},
		proofTime: 20 * time.Millisecond, coreGrace: time.Second,
		reachTime: 50 * time.Millisecond}
	newCoreFixture(t, project, &server.cfg.GCP, "prod", "gcp.example.com")
	return server, handler, project
}

const wizardPlace = `{"network":"projects/beta-project/global/networks/net",` +
	`"subnet":"projects/beta-project/regions/us-central1/subnetworks/apps",` +
	`"dns_domain":"gcp.example.com","proxy_subnet_range":"10.129.0.0/23","access":"network"}`

func TestTheWizardCreatesAndRemovesTheControlPlaneInGoogleCloud(t *testing.T) {
	server, handler, project := wizardOnGCP(t)
	if code, answer := post(t, server, handler, "/api/deploy", ""); code !=
		http.StatusBadRequest || !strings.Contains(answer["error"].(string), "review") {
		t.Fatalf("a Create before the review: %d, %v", code, answer)
	}
	if code, answer := post(t, server, handler, "/api/gcp/place", wizardPlace); code !=
		http.StatusOK {
		t.Fatalf("place: %d, %v", code, answer)
	}
	if code, answer := post(t, server, handler, "/api/review", ""); code != http.StatusOK {
		t.Fatalf("review: %d, %v", code, answer)
	}
	if len(server.review) == 0 || server.review[0].ID != "clanker-prod-core" {
		t.Fatalf("review = %+v", server.review)
	}
	if code, answer := post(t, server, handler, "/api/deploy", ""); code != http.StatusOK {
		t.Fatalf("deploy: %d, %v", code, answer)
	}
	if job := waitJob(t, server); job.Status != "done" || job.Steps[0] != GCPInstallSteps[0] {
		t.Fatalf("job %s: %s\n%s", job.Status, job.Error, strings.Join(job.Lines, "\n"))
	}
	result := server.state.GCPResult
	if result == nil || len(result.NameServers) != 4 || result.Domain != "gcp.example.com" ||
		result.Group != "clanker-prod-core" || result.Zone != "us-central1-a" {
		t.Fatalf("result = %+v", result)
	}
	// The destroy of the stand-in of OpenTofu deletes nothing in the project.
	project.Update(func(p *gcptest.Project) { delete(p.Resources, "global/firewalls") })
	if code, answer := post(t, server, handler, "/api/gcp/remove", `{"env":"other"}`); code !=
		http.StatusBadRequest {
		t.Fatalf("a removal with another name: %d, %v", code, answer)
	}
	if code, answer := post(t, server, handler, "/api/gcp/remove", `{"env":"prod"}`); code !=
		http.StatusOK {
		t.Fatalf("remove: %d, %v", code, answer)
	}
	if job := waitJob(t, server); job.Status != "done" || server.state.GCPResult != nil {
		t.Fatalf("removal %s: %s\n%s", job.Status, job.Error, strings.Join(job.Lines, "\n"))
	}
}

func TestTheWizardChecksTheNetworkOfGoogleCloud(t *testing.T) {
	server, handler, _ := wizardOnGCP(t)
	cases := map[string]string{
		`"network":"net"`: "give the network as projects/<project>/global/networks/<name>",
		`"subnet":"projects/beta-project/regions/europe-west1/subnetworks/apps"`: "the subnet " +
			"is in europe-west1, and the survey was of us-central1",
		`"dns_domain":"Not A Domain"`:          "give the delegated domain",
		`"access":"vpn"`:                       "choose how people reach the load balancer",
		`"proxy_subnet_range":"10.129.0.0/28"`: "is not valid",
		`"database_tier":"db-f1-micro"`:        "the database is db-g1-small or db-custom-1-3840",
	}
	for change, want := range cases {
		body := wizardPlace
		key := change[:strings.Index(change, ":")]
		start := strings.Index(body, key)
		if start < 0 {
			body = strings.TrimSuffix(body, "}") + "," + change + "}"
		} else {
			end := start + strings.Index(body[start:], `",`) + 1
			if end <= start {
				end = len(body) - 1
			}
			body = body[:start] + change + body[end:]
		}
		code, answer := post(t, server, handler, "/api/gcp/place", body)
		if code != http.StatusBadRequest || !strings.Contains(answer["error"].(string), want) {
			t.Errorf("%s: %d, %v; want %q", change, code, answer, want)
		}
	}
}
