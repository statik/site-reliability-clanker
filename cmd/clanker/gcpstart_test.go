package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/signin/fakeidp"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
	"github.com/statik/site-reliability-clanker/internal/tcprelay"
)

// gcpCoreSettings are the secrets of a whole core of the environment prod: the database of
// the test, a signing key, a fake identity provider and the relay of the tunnel to target.
func gcpCoreSettings(t *testing.T, database, publicURL, relay, target string) map[string][]byte {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	idpMux := http.NewServeMux()
	idp := httptest.NewServer(idpMux)
	t.Cleanup(idp.Close)
	provider, err := fakeidp.New(idp.URL)
	if err != nil {
		t.Fatal(err)
	}
	idpMux.Handle("/", provider.Handler())
	values := map[string]string{store.URLEnv: database,
		signingKeyEnv: base64.StdEncoding.EncodeToString(key), "CLANKER_AGENT_MODE": "replay",
		issuerEnv: idp.URL, clientIDEnv: "clanker", clientSecretEnv: "secret",
		publicURLEnv: publicURL, adminEmailEnv: testAdmin, tcprelay.AddrEnv: relay,
		tcprelay.TargetEnv: target}
	secrets := map[string][]byte{}
	for name, value := range values {
		// The core puts each secret into its environment: the test gives the variable back.
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		secrets["clanker-prod-"+name] = []byte(value)
	}
	return secrets
}

// freeAddr returns an address on the loopback interface that nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	return addr
}

// runGCPCore starts the core of an instance of Compute Engine whose metadata server names the
// environment prod and gives the token instance-token, with the started project as its
// Secret Manager and the Google APIs of endpoints, and waits until it answers.
func runGCPCore(t *testing.T, addr string, project *gcptest.Project, endpoints googleEndpoints) {
	t.Helper()
	values := instanceValues()
	values["instance/attributes/"+gcpEnvAttribute] = "prod"
	standby := testStandby(gcptest.StartMetadata(t, &gcptest.Metadata{Token: "instance-token",
		Values: values}), answeringDNS)
	standby.secretsURL = project.URL() + "/secretmanager/"
	standby.endpoints = endpoints
	o, err := parse("up", []string{"--cloud", "gcp", "--source", "../..", "--addr", addr,
		"--demo=false"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- standby.run(ctx, o) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("the core: %v", err)
		}
	})
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	waitForAnswer(wait, t, "http://"+addr, "ok")
}

// The core on Google Cloud reads its settings from Secret Manager and starts: it serves the
// dashboard and the API, with sign-in, and the relay of the tunnel from its settings. The
// secret of CLANKER_GCP_BOOTSTRAP has no version, as the home stack makes it before the
// bootstrap, so the core has no runner: the overview says so, and a first deployment fails
// with the reason, before any grant or job.
func TestTheCoreOnGoogleCloudStartsWithoutARunnerAndRefusesARunnerStep(t *testing.T) {
	captureLog(t)
	t.Setenv(gcpBootstrapEnv, "")
	t.Setenv(gcpRunnerEnv, "")
	database := storetest.Database(t)
	addr, relay := freeAddr(t), freeAddr(t)
	secrets := gcpCoreSettings(t, database, "http://"+addr, relay, echoServer(t))
	secrets["clanker-prod-"+gcpBootstrapEnv] = nil
	runGCPCore(t, addr, gcptest.Start(t, &gcptest.Project{Token: "instance-token",
		Secrets: secrets}), googleEndpoints{})
	base := "http://" + addr
	addToken(t, database)

	checkRelay(t, relay)
	checkRequest(t, base, http.MethodGet, "/api/v1/forge/repos", "the forge", http.StatusOK,
		orchestrator.PlatformRepo)
	environment := overviewEnvironment(t, base, "prod")
	reason := gcpNoRunner(os.Getenv)
	if !strings.Contains(reason, "set "+gcpBootstrapEnv+" and "+gcpRunnerEnv+" (") {
		t.Errorf("no runner %q, want the reason that names both settings", reason)
	}
	if environment["cloud"] != "gcp" || environment["no_runner"] != reason ||
		environment["start_blocker"] != reason {
		t.Errorf("the overview shows %v, want the environment prod without a runner", environment)
	}
	checkARunnerStepFails(t, base, reason)
}

// checkARunnerStepFails checks that a first deployment by the API fails with the reason why
// the environment has no runner, before any grant or plan.
func checkARunnerStepFails(t *testing.T, base, reason string) {
	t.Helper()
	status, body := request(t, base, http.MethodPost, "/api/v1/environments/prod/blank-slate")
	if status != http.StatusOK {
		t.Fatalf("POST blank-slate = %d %s", status, body)
	}
	var created orchestrator.WorkItem
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	failed := waitForFailure(t, base, created.ID)
	if failed.Actor != "orchestrator" || failed.Data["reason"] != reason {
		t.Errorf("the work item failed by %s with %v, want the orchestrator and %q", failed.Actor,
			failed.Data["reason"], reason)
	}
	_, events := request(t, base, http.MethodGet, "/api/v1/events?work_item="+created.ID)
	for _, kind := range []string{"grant.issued", "plan.created", "plan.failed"} {
		if strings.Contains(events, `"type":"`+kind+`"`) {
			t.Errorf("the work item has an event %s: a step that needs a runner went on", kind)
		}
	}
}

// addToken gives the admin of the test the token testToken.
func addToken(t *testing.T, database string) {
	t.Helper()
	sum := sha256.Sum256([]byte(testToken))
	if _, err := openDatabase(t, database).Exec(`INSERT INTO tokens (id, email, expires,
		created_at) VALUES ($1, $2, '2999-01-01T00:00:00.000Z', '2026-12-02T00:00:00.000Z')`,
		hex.EncodeToString(sum[:]), testAdmin); err != nil {
		t.Fatal(err)
	}
}

// checkRelay checks that the relay port forwards to its target, an echo server.
func checkRelay(t *testing.T, relay string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", relay, 5*time.Second)
	if err != nil {
		t.Fatalf("the relay of the settings does not listen: %v", err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "ping")
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
		t.Errorf("the relay answered %q, %v; want the echo of its target", got, err)
	}
}

// overviewEnvironment returns the tile of an environment on the overview.
func overviewEnvironment(t *testing.T, base, name string) map[string]any {
	t.Helper()
	status, body := request(t, base, http.MethodGet, "/api/v1/overview")
	var overview struct {
		Environments []map[string]any `json:"environments"`
	}
	if err := json.Unmarshal([]byte(body), &overview); status != http.StatusOK || err != nil {
		t.Fatalf("GET /api/v1/overview = %d %s: %v", status, body, err)
	}
	for _, environment := range overview.Environments {
		if environment["name"] == name {
			return environment
		}
	}
	t.Fatalf("the overview has no environment %s: %s", name, body)
	return nil
}

// waitForFailure waits until the work item is Failed and returns the event of the change.
func waitForFailure(t *testing.T, base, id string) audit.Event {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_, body := request(t, base, http.MethodGet,
			"/api/v1/events?types=workitem.state_changed&work_item="+id)
		var events []audit.Event
		if err := json.Unmarshal([]byte(body), &events); err != nil {
			t.Fatalf("events: %v: %s", err, body)
		}
		for _, event := range events {
			if event.Data["to"] == orchestrator.StateFailed {
				return event
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s did not fail within 30 seconds", id)
	return audit.Event{}
}
