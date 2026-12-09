package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// cloudRunTofu stands in for tofu in the runner. Each call adds a line
// "<arguments>|<GOOGLE_OAUTH_ACCESS_TOKEN>" to $CLOUD_RUN_TOFU_CALLS. plan writes its plan
// file, and show prints a plan that changes nothing.
const cloudRunTofu = `#!/bin/sh
echo "$*|${GOOGLE_OAUTH_ACCESS_TOKEN-unset}" >>"$CLOUD_RUN_TOFU_CALLS"
case "$1" in
plan)
  for arg in "$@"; do
    case "$arg" in -out=*) echo "a saved plan" >"${arg#-out=}" ;; esac
  done
  ;;
show) echo '{"format_version":"1.2","resource_changes":[]}' ;;
esac
`

// plannerAccessToken is the access token of the planner account that IAM Credentials gives.
const plannerAccessToken = "ya29.planner-access-token"

// withCloudRunTofu puts cloudRunTofu first on the PATH and returns the file of its calls.
func withCloudRunTofu(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(cloudRunTofu), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLOUD_RUN_TOFU_CALLS", calls)
	return calls
}

// runnerSecrets adds the settings of the runners to the secrets of a core of prod, and gives
// the test back each variable that the core sets from them.
func runnerSecrets(t *testing.T, secrets map[string][]byte, coreURL string) {
	t.Helper()
	for name, value := range map[string]string{gcpBootstrapEnv: exampleGCPBootstrap,
		gcpRunnerEnv: exampleGCPRunner, dispatch.CoreURLEnv: coreURL} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		secrets["clanker-prod-"+name] = []byte(value)
	}
}

// audiences is the metadata server of a Cloud Run task: it gives an ID token of the runner
// account and keeps each audience that the runner asks for.
type audiences struct {
	mu      sync.Mutex
	idToken string
	asked   []string
}

func (a *audiences) metadata() *gcptest.Metadata {
	return &gcptest.Metadata{IDToken: func(audience string) string {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.asked = append(a.asked, audience)
		return a.idToken
	}}
}

func (a *audiences) seen() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.asked...)
}

// waitForExecution waits until Cloud Run has an execution and returns the first one.
func waitForExecution(t *testing.T, cloudRun *gcptest.CloudRun) gcptest.Execution {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if executions := cloudRun.Executions(); len(executions) > 0 {
			return executions[0]
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the core started no execution on Cloud Run within 30 seconds")
	return gcptest.Execution{}
}

// waitForEvent waits until the work item has an event of the type and returns it.
func waitForEvent(t *testing.T, base, id, kind string) audit.Event {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_, body := request(t, base, http.MethodGet, "/api/v1/events?types="+kind+
			"&work_item="+id)
		var events []audit.Event
		if err := json.Unmarshal([]byte(body), &events); err != nil {
			t.Fatalf("events: %v: %s", err, body)
		}
		if len(events) > 0 {
			return events[0]
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s has no event %s within 30 seconds", id, kind)
	return audit.Event{}
}

// The core on Google Cloud with the settings of its runners proposes no deployment at its
// start. A deployment that a person asks for plans 10-network: the core mints the token of
// the planner with IAM Credentials, runs the Cloud Run job of the planner, and gives the job
// to the runner of that execution only after it checked the ID token of the runner account,
// which the runner reads from its metadata server, through the internal load balancer. The
// runner plans with the token and the gcs backend of the layer, and no event holds a secret.
func TestTheCoreOnGoogleCloudPlansALayerWithARunnerOnCloudRun(t *testing.T) {
	log := captureLog(t)
	calls := withCloudRunTofu(t)
	database := storetest.Database(t)
	addr, relay := freeAddr(t), freeAddr(t)
	balancer := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(
		&url.URL{Scheme: "http", Host: addr}))
	t.Cleanup(balancer.Close)
	coreURL := balancer.URL
	signer := gcptest.StartSigner(t)
	cloudRun := &gcptest.CloudRun{Token: "instance-token", Outcome: gcptest.ExecutionRunning,
		Jobs: []string{"clanker-prod-planner", "clanker-prod-applier-10"}}
	runURL := gcptest.StartCloudRun(t, cloudRun)
	secrets := gcpCoreSettings(t, database, "http://"+addr, relay, echoServer(t))
	runnerSecrets(t, secrets, coreURL)
	project := gcptest.Start(t, &gcptest.Project{Token: "instance-token", Secrets: secrets,
		AccessTokens: map[string]string{
			"clanker-prod-planner@fixture-project.iam.gserviceaccount.com": plannerAccessToken}})
	runGCPCore(t, addr, project, googleEndpoints{iam: project.URL() + "/iamcredentials/",
		run: runURL, keys: signer.URL()})
	base := "http://" + addr
	addToken(t, database)
	if !strings.Contains(log.String(), "the control plane proposes no blank-slate deployment") {
		t.Errorf("the log does not say that the core proposes no deployment:\n%s", log)
	}
	if environment := overviewEnvironment(t, base, "prod"); environment["no_runner"] != "" {
		t.Errorf("the environment has no runner: %v", environment["no_runner"])
	}

	status, body := request(t, base, http.MethodPost, "/api/v1/environments/prod/blank-slate")
	var created orchestrator.WorkItem
	if err := json.Unmarshal([]byte(body), &created); status != http.StatusOK || err != nil {
		t.Fatalf("POST blank-slate = %d %s", status, body)
	}
	started := waitForExecution(t, cloudRun)
	idTokens := &audiences{idToken: signer.Sign(t, map[string]any{
		"iss": "https://accounts.google.com", "aud": coreURL, "sub": plannerRunnerID,
		"email": plannerRunnerEmail, "email_verified": true, "iat": time.Now().Unix(),
		"exp": time.Now().Add(time.Hour).Unix()})}
	task := map[string]string{cloudRunExecutionEnv: started.ID()}
	for name, value := range started.Env {
		task[name] = value
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := serveRunner(ctx, t.TempDir(), runnerHost{
		getenv: func(name string) string { return task[name] },
		metadata: gcemetadata.Reader{URL: gcptest.StartMetadata(t, idTokens.metadata()),
			Client: &http.Client{Timeout: 5 * time.Second}, Attempts: 1},
		http: balancer.Client()}); err != nil {
		t.Fatalf("the runner on Cloud Run: %v", err)
	}
	planned := waitForEvent(t, base, created.ID, "plan.created")

	checkTheExecution(t, started, coreURL, idTokens.seen())
	checkTheTokenOfThePlanner(t, project)
	if planned.Layer != "10-network" {
		t.Errorf("the plan is of %s, want 10-network", planned.Layer)
	}
	checkThePlanOfTheRunner(t, calls)
	checkTheEvents(t, base, log.String(), plannerAccessToken, idTokens.idToken,
		started.Env[dispatch.TokenEnv])
}

// checkTheEvents checks that the core recorded the credential of the plan, refused no
// request of a runner and recorded no failed plan, and that no event and no line of the log
// holds one of the secrets.
func checkTheEvents(t *testing.T, base, log string, secrets ...string) {
	t.Helper()
	_, events := request(t, base, http.MethodGet, "/api/v1/events")
	for _, secret := range secrets {
		if strings.Contains(events, secret) || strings.Contains(log, secret) {
			t.Errorf("an event or the log holds a secret of the job")
		}
	}
	for _, kind := range []string{"credential.issued", "runner.refused", "plan.failed"} {
		if want := kind == "credential.issued"; strings.Contains(events,
			`"type":"`+kind+`"`) != want {
			t.Errorf("an event %s: %t, want %t", kind, !want, want)
		}
	}
}

// checkTheExecution checks that the core ran the job of the planner with the address of the
// core and the token of the job for the runner container, and that the runner asked for
// one ID token, for exactly that address.
func checkTheExecution(t *testing.T, started gcptest.Execution, coreURL string, asked []string) {
	t.Helper()
	if started.Job != "clanker-prod-planner" || started.Container != "runner" ||
		started.Env[dispatch.CoreURLEnv] != coreURL || started.Env[dispatch.TokenEnv] == "" {
		t.Errorf("the execution is %+v, want the job of the planner for %s", started, coreURL)
	}
	if !slices.Equal(asked, []string{coreURL}) {
		t.Errorf("the runner asked for ID tokens for %q, want one for %q", asked, coreURL)
	}
}

// checkTheTokenOfThePlanner checks that the core minted the token of the planner with the
// token of its own service account.
func checkTheTokenOfThePlanner(t *testing.T, project *gcptest.Project) {
	t.Helper()
	minted := project.Calls(gcptest.MethodGenerateAccessToken)
	if len(minted) != 1 || minted[0].Token != "instance-token" ||
		!strings.Contains(minted[0].Path, "clanker-prod-planner@") {
		t.Errorf("IAM Credentials got %+v, want one call for the planner", minted)
	}
}

// checkThePlanOfTheRunner checks that the runner planned 10-network in the gcs backend of the
// layer with the token of the planner.
func checkThePlanOfTheRunner(t *testing.T, calls string) {
	t.Helper()
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"init -no-color -input=false -backend-config=bucket=" +
		"fixture-project-prod-state -backend-config=prefix=prod/10-network|" +
		plannerAccessToken, "plan -no-color -input=false -lock-timeout=60s -out=", "show -json "}
	lines := []string{}
	for line := range strings.Lines(string(data)) {
		if !strings.HasPrefix(line, "version") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if len(lines) != len(want) {
		t.Fatalf("tofu was called with %q, want init, plan and show", lines)
	}
	for i, prefix := range want {
		if !strings.HasPrefix(lines[i], prefix) || !strings.HasSuffix(lines[i],
			"|"+plannerAccessToken) {
			t.Errorf("call %d of tofu is %q, want %q with the token of the planner", i,
				lines[i], prefix)
		}
	}
}
