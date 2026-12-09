package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/gcprunner"
	"github.com/statik/site-reliability-clanker/internal/gcptarget"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// exampleGCPBootstrap is what `tofu output -json` prints in layer 00-bootstrap of the
// environment prod in the project fixture-project.
const exampleGCPBootstrap = `{
  "backup_bucket": {"sensitive": false, "type": "string", "value": "fixture-project-prod-backup"},
  "clanker_ttl": {"sensitive": false, "type": "string", "value": "72h"},
  "deny_guard": {"sensitive": false, "type": "bool", "value": true},
  "evidence_bucket": {"sensitive": false, "type": "string",
    "value": "fixture-project-prod-evidence"},
  "identities": {"sensitive": false, "type": ["map", "string"], "value": {
    "planner": "clanker-prod-planner@fixture-project.iam.gserviceaccount.com",
    "applier-10-network": "clanker-prod-apply-10@fixture-project.iam.gserviceaccount.com"}},
  "node_service_account": {"sensitive": false, "type": "string",
    "value": "clanker-prod-node@fixture-project.iam.gserviceaccount.com"},
  "permission_guard": {"sensitive": false, "type": "string", "value": "clanker-prod-guard"},
  "postgres_admin_secret": {"sensitive": false, "type": "string",
    "value": "projects/fixture-project/secrets/clanker-prod-postgres-admin"},
  "project_id": {"sensitive": false, "type": "string", "value": "fixture-project"},
  "region": {"sensitive": false, "type": "string", "value": "us-central1"},
  "state_backend": {"sensitive": false, "type": ["map", "string"],
    "value": {"bucket": "fixture-project-prod-state"}}
}`

// The runner accounts of the planner and of the applier of 10-network in the setting of the
// runners.
const (
	plannerRunnerEmail = "clanker-prod-run-planner@fixture-project.iam.gserviceaccount.com"
	plannerRunnerID    = "100000000000000000001"
)

// exampleGCPRunner is the setting of the runners of the environment prod: a Cloud Run job
// and a runner account for the planner and for the applier of 10-network.
const exampleGCPRunner = `{"project": "fixture-project", "region": "us-central1",
  "container": "runner", "runners": {
    "planner": {"job": "clanker-prod-planner", "email": "` + plannerRunnerEmail + `",
      "unique_id": "` + plannerRunnerID + `"},
    "applier-10-network": {"job": "clanker-prod-applier-10",
      "email": "clanker-prod-run-applier-10@fixture-project.iam.gserviceaccount.com",
      "unique_id": "100000000000000000002"}}}`

// runnerSettings sets the settings of the runners on Google Cloud for the time of the test.
func runnerSettings(t *testing.T, bootstrap, runner, coreURL, publicURL string) {
	t.Helper()
	t.Setenv(gcpBootstrapEnv, bootstrap)
	t.Setenv(gcpRunnerEnv, runner)
	t.Setenv(dispatch.CoreURLEnv, coreURL)
	t.Setenv(publicURLEnv, publicURL)
}

// testGoogle is a metadata server that is never called and the stand-ins of the Google APIs.
var testGoogle = gcpAPIs{metadata: gcemetadata.Reader{URL: "http://127.0.0.1:9/"},
	endpoints: googleEndpoints{iam: "http://iam.example.test/", run: "http://run.example.test/v2/",
		keys: "http://keys.example.test/certs"}}

// With the setting of the runners, each runner is an execution of the Cloud Run job of its
// identity, and the core gives it the time of a cold start and of the retries of the runner.
func TestWithTheRunnerSettingRunnersStartOnCloudRun(t *testing.T) {
	runnerSettings(t, "", exampleGCPRunner, "", "https://src-prod.example.test/")
	d, err := newDispatcher(context.Background(), options{cloud: "gcp", gcp: testGoogle})
	if err != nil {
		t.Fatal(err)
	}
	launcher, isCloudRun := d.Launcher.(*gcprunner.Launcher)
	if !isCloudRun {
		t.Fatalf("launcher = %T, want the launcher of Cloud Run", d.Launcher)
	}
	if d.StartGrace != cloudRunStartGrace || cloudRunStartGrace != 5*time.Minute {
		t.Errorf("start grace %s, want 5m: a cold start of 3 minutes and the 2 minutes of the "+
			"first fetch", d.StartGrace)
	}
	want := gcprunner.Config{Project: "fixture-project", Region: "us-central1",
		CoreURL: "https://src-prod.example.test", Container: "runner",
		Runners: map[string]gcprunner.Runner{
			"planner": {Job: "clanker-prod-planner", Email: plannerRunnerEmail,
				UniqueID: plannerRunnerID},
			"applier-10-network": {Job: "clanker-prod-applier-10",
				Email:    "clanker-prod-run-applier-10@fixture-project.iam.gserviceaccount.com",
				UniqueID: "100000000000000000002"}}}
	if !reflect.DeepEqual(launcher.Config, want) {
		t.Errorf("config = %+v, want %+v", launcher.Config, want)
	}
	if launcher.RunURL != testGoogle.endpoints.run || launcher.KeysURL != testGoogle.endpoints.keys {
		t.Errorf("Cloud Run at %s, keys at %s", launcher.RunURL, launcher.KeysURL)
	}
}

// Without stand-ins the launcher calls Cloud Run and reads the keys of Google.
func TestWithoutStandInsTheLauncherCallsGoogle(t *testing.T) {
	runnerSettings(t, "", exampleGCPRunner, "", "https://src-prod.example.test")
	launcher, err := gcpLauncher(context.Background(), gcpAPIs{})
	if err != nil || launcher.RunURL != gcprunner.DefaultRunURL ||
		launcher.KeysURL != gcprunner.DefaultKeysURL {
		t.Errorf("launcher %+v, %v; want the APIs of Google", launcher, err)
	}
}

// CLANKER_CORE_URL replaces the public URL as the address of the core for the runners, and
// the audience of their ID tokens, exactly as it is given.
func TestTheCoreURLSettingReplacesThePublicURLForTheRunners(t *testing.T) {
	runnerSettings(t, "", exampleGCPRunner, "https://core.example.test/", "https://src.example.test")
	launcher, err := gcpLauncher(context.Background(), testGoogle)
	if err != nil || launcher.Config.CoreURL != "https://core.example.test/" {
		t.Errorf("launcher %+v, %v; want the core URL of the setting", launcher, err)
	}
}

// A setting of the runners that is not valid stops the start with a reason that names it.
func TestARunnerSettingOnGoogleCloudThatIsNotValidStopsTheStart(t *testing.T) {
	planner := `"planner": {"job": "j", "email": "e@x", "unique_id": "1"}`
	setting := func(runners string) string {
		return `{"project": "fixture-project", "region": "us-central1", "container": "runner", ` +
			`"runners": {` + runners + `}}`
	}
	cases := []struct{ name, runner, coreURL, publicURL, want string }{
		{"not JSON", "jobs", "", "https://src.example.test",
			gcpRunnerEnv + ": it is not the JSON of the Cloud Run jobs of the runners"},
		{"an unknown field", strings.Replace(setting(planner), `"container"`, `"image": "x", `+
			`"container"`, 1), "", "https://src.example.test", `unknown field "image"`},
		{"more text", setting(planner) + " {}", "", "https://src.example.test",
			"it has more text after its JSON object"},
		{"no planner", setting(`"applier-10-network": {"job": "j", "email": "e@x", ` +
			`"unique_id": "1"}`), "", "https://src.example.test",
			gcpRunnerEnv + ": the runner setting on Google Cloud has no job for the planner"},
		{"a shared account", setting(planner + `, "applier-10-network": {"job": "k", ` +
			`"email": "e@x", "unique_id": "2"}`), "", "https://src.example.test",
			"each identity needs its own job and runner account"},
		{"a unique ID that is not a number", setting(`"planner": {"job": "j", ` +
			`"email": "e@x", "unique_id": "e@x"}`), "", "https://src.example.test",
			`the unique ID "e@x" of the runner account of planner is not a number`},
		{"no container", strings.Replace(setting(planner), `"runner"`, `""`, 1), "",
			"https://src.example.test", "the runner setting on Google Cloud has no container"},
		{"no core URL", setting(planner), "", "",
			"set " + publicURLEnv + " to the address of the dashboard"},
		{"a core URL without TLS", setting(planner), "http://core.example.test", "",
			`the core URL "http://core.example.test" of the runners is not an https URL`},
	}
	for _, c := range cases {
		runnerSettings(t, "", c.runner, c.coreURL, c.publicURL)
		d, err := newDispatcher(context.Background(), options{cloud: "gcp", gcp: testGoogle})
		if err == nil || d != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: dispatcher %v, error %v; want %q", c.name, d, err, c.want)
		}
	}
}

// A bootstrap setting that is not valid stops the start before the core records anything.
func TestABootstrapSettingOnGoogleCloudThatIsNotValidStopsTheStart(t *testing.T) {
	cases := []struct{ bootstrap, want string }{
		{"not JSON", gcpBootstrapEnv + ": the outputs of layer 00-bootstrap are not what"},
		{`{"region": {"sensitive": false, "type": "string", "value": "us-central1"}}`,
			gcpBootstrapEnv + ": the output"},
		{strings.Replace(exampleGCPBootstrap, `"value": "us-central1"`, `"value": "Iowa"`, 1),
			gcpBootstrapEnv + ":"},
	}
	for _, c := range cases {
		runnerSettings(t, c.bootstrap, exampleGCPRunner, "", "")
		// The components have no database, so the start must refuse before it records.
		_, issuer, err := gcpEnvironment(context.Background(), &components{},
			orchestrator.EnvConfig{Name: "prod", Cloud: "gcp"}, testGoogle)
		if err == nil || !strings.Contains(err.Error(), c.want) || issuer != nil {
			t.Errorf("%.30q: issuer %v, error %v; want %q", c.bootstrap, issuer, err, c.want)
		}
	}
}

// componentsOfATest returns the components that gcpEnvironment uses, on a test database.
func componentsOfATest(t *testing.T) *components {
	t.Helper()
	db := storetest.Open(t)
	clock, err := sim.NewClock(db)
	if err != nil {
		t.Fatal(err)
	}
	return &components{db: db, clock: clock, log: audit.New(db, clock)}
}

// With both settings, the bootstrap gives the environment its gcs backend, project and
// region and a runner, and gives the broker an issuer of Google tokens.
func TestTheBootstrapOnGoogleCloudGivesTheBackendAndTheIssuer(t *testing.T) {
	runnerSettings(t, exampleGCPBootstrap, exampleGCPRunner, "", "")
	env, issuer, err := gcpEnvironment(context.Background(), componentsOfATest(t),
		orchestrator.EnvConfig{Name: "prod", Cloud: "gcp"}, testGoogle)
	if err != nil {
		t.Fatal(err)
	}
	want := orchestrator.EnvConfig{Name: "prod", Cloud: "gcp", Project: "fixture-project",
		Region: "us-central1", Backend: map[string]string{"bucket": "fixture-project-prod-state"}}
	if !reflect.DeepEqual(env, want) {
		t.Errorf("env = %+v, want %+v", env, want)
	}
	credentials, isGoogle := issuer.(gcptarget.Credentials)
	if !isGoogle || credentials.Endpoint != testGoogle.endpoints.iam ||
		credentials.Project != "fixture-project" || credentials.Accounts["planner"] !=
		"clanker-prod-planner@fixture-project.iam.gserviceaccount.com" {
		t.Errorf("issuer = %#v", issuer)
	}
}

// The bootstrap records the outputs of 00-bootstrap, so that the layer above can be planned.
// Without the setting of the runners the environment has no runner, and the reason names
// that setting.
func TestTheBootstrapOnGoogleCloudRecordsItsOutputs(t *testing.T) {
	c := componentsOfATest(t)
	runnerSettings(t, exampleGCPBootstrap, "", "", "")
	env, _, err := gcpEnvironment(context.Background(), c,
		orchestrator.EnvConfig{Name: "prod", Cloud: "gcp"}, testGoogle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.NoRunner, "set "+gcpRunnerEnv+" (") {
		t.Errorf("no runner %q, want the reason that names %s", env.NoRunner, gcpRunnerEnv)
	}
	outputs, err := store.LayerOutputs(c.db, "prod", "00-bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	bootstrap, err := gcptarget.ParseBootstrap(exampleGCPBootstrap)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(outputs, bootstrap.Outputs) {
		t.Errorf("stored outputs = %v, want %v", outputs, bootstrap.Outputs)
	}
}
