package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpauth/gcpauthtest"
	"github.com/statik/site-reliability-clanker/internal/gcpimage"
	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptarget"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// The environment test-env on Google Cloud in the project of the stand-in: the bucket of its
// state, the service account of its core, the secret of its setting, and the access token of
// the Google Cloud sign-in of the person.
const (
	gcpTestBucket  = gcptest.DefaultID + "-test-env-state"
	gcpTestCore    = "clanker-test-env-core@" + gcptest.DefaultID + ".iam.gserviceaccount.com"
	gcpTestSetting = "clanker-test-env-CLANKER_GCP_BOOTSTRAP"
	gcpPersonToken = "person-token"
)

// gcpAppliedState is the state that an apply with fakeTofu writes on Google Cloud: a resource
// of the state bucket and one more.
const gcpAppliedState = `{"version":4,"resources":[
  {"module":"module.state_bucket","mode":"managed","type":"google_storage_bucket",
   "name":"this","instances":[{}]},
  {"mode":"managed","type":"google_service_account","name":"planner","instances":[{}]}]}`

// gcpDestroyPlan is what `tofu show -json` prints for a destroy in the fake on Google Cloud:
// the delete of a bucket with the label of the environment.
const gcpDestroyPlan = `{"format_version":"1.2","resource_changes":[{"address":` +
	`"module.state_bucket.google_storage_bucket.this","mode":"managed",` +
	`"type":"google_storage_bucket","change":{"actions":["delete"],"before":{"id":"` +
	gcpTestBucket + `","effective_labels":{"clanker_env":"test-env"}}}}]}`

// gcpForeignPlan is a plan that would change a bucket of another environment.
func gcpForeignPlan(action string) string {
	return `{"format_version":"1.2","resource_changes":[{"address":` +
		`"google_storage_bucket.borrowed","mode":"managed","type":"google_storage_bucket",` +
		`"change":{"actions":["` + action + `"],"before":{"id":"other-bucket",` +
		`"effective_labels":{"clanker_env":"other-env"}}}}]}`
}

// gcpPrintedOutputs is what `tofu output -json` prints for 00-bootstrap on Google Cloud in
// the fake: the outputs of the layer and one sensitive output, which the setting leaves out.
const gcpPrintedOutputs = `{
  "admin_password": {"sensitive": true, "type": "string", "value": "secret-from-tofu"},
  "backup_bucket": {"sensitive": false, "type": "string",
    "value": "fixture-project-test-env-backup"},
  "clanker_ttl": {"sensitive": false, "type": "string", "value": "72h"},
  "deny_guard": {"sensitive": false, "type": "bool", "value": true},
  "evidence_bucket": {"sensitive": false, "type": "string",
    "value": "fixture-project-test-env-evidence"},
  "identities": {"sensitive": false, "type": ["map", "string"], "value": {
    "planner": "clanker-test-env-planner@fixture-project.iam.gserviceaccount.com"}},
  "node_service_account": {"sensitive": false, "type": "string",
    "value": "clanker-test-env-node@fixture-project.iam.gserviceaccount.com"},
  "permission_guard": {"sensitive": false, "type": "string", "value": "guard"},
  "postgres_admin_secret": {"sensitive": false, "type": "string",
    "value": "projects/fixture-project/secrets/clanker-test-env-postgres-admin"},
  "project_id": {"sensitive": false, "type": "string", "value": "fixture-project"},
  "region": {"sensitive": false, "type": "string", "value": "us-central1"},
  "state_backend": {"sensitive": false, "type": ["object", {"bucket": "string"}],
    "value": {"bucket": "fixture-project-test-env-state"}}
}`

// gcpOperatorFake is operatorFake on Google Cloud: the stacks of Google Cloud with their
// fixtures, the sign-in of the person, and a stand-in for the Google APIs of the project.
// The state bucket does not exist until holdInBucket puts a state into it. The project has
// the secret of the setting with no version, as the home stack makes it.
type gcpOperatorFake struct {
	*operatorFake
	project *gcptest.Project
}

func newGCPOperatorFake(t *testing.T) *gcpOperatorFake {
	t.Helper()
	f := &gcpOperatorFake{operatorFake: newOperatorFake(t),
		project: &gcptest.Project{Token: gcpPersonToken,
			Secrets: map[string][]byte{gcpTestSetting: nil}}}
	gcptest.Start(t, f.project)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(gcpauth.TestEndpointEnv, f.project.URL())
	t.Setenv(gcpimage.AccessTokenEnv, gcpPersonToken)
	// Other Google sign-ins of the shell, which OpenTofu must not get.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(f.dir, "adc.json"))
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "token-of-the-shell")
	for name, text := range map[string]string{"applied.json": gcpAppliedState,
		"outputs.json": gcpPrintedOutputs, "destroy-plan.json": gcpDestroyPlan} {
		f.write(filepath.Join(f.dir, name), text)
	}
	for _, layer := range orchestrator.Layers {
		f.write(filepath.Join(f.source, "platform", "stacks", "gcp", layer, "main.tf"),
			"# stack\n")
	}
	return f
}

func (f *gcpOperatorFake) options() options {
	o := options{dataDir: f.dataDir, sourceDir: f.source, source: os.DirFS(f.source),
		env: "test-env", cloud: "gcp", region: "us-central1"}
	o.install.gcp.project = gcptest.DefaultID
	return o
}

// gcsPath is the file of the fake gcs backend that holds the state of a layer.
func (f *gcpOperatorFake) gcsPath(layer string) string {
	return filepath.Join(f.dir, "gcs", gcpTestBucket, "test-env", layer, "default.tfstate")
}

// holdInBucket puts the state that the fake wrote for a layer into the bucket of the
// stand-in, where the JSON API of Cloud Storage finds it.
func (f *gcpOperatorFake) holdInBucket(layer string) {
	f.t.Helper()
	state, err := os.ReadFile(f.gcsPath(layer))
	if err != nil {
		f.t.Fatal(err)
	}
	f.project.Update(func(p *gcptest.Project) {
		if !slices.Contains(p.Buckets, gcpTestBucket) {
			p.Buckets = append(p.Buckets, gcpTestBucket)
		}
		p.Objects[gcpTestBucket+"/test-env/"+layer+"/default.tfstate"] = state
	})
}

// clearCalls forgets the calls of tofu so far.
func (f *gcpOperatorFake) clearCalls() {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.dir, "calls")); err != nil {
		f.t.Fatal(err)
	}
}

// secretCalls returns the methods of Secret Manager that the stand-in answered.
func (f *gcpOperatorFake) secretCalls() []string {
	methods := []string{}
	for _, call := range f.project.Calls("") {
		if strings.HasPrefix(call.Method, "secretmanager.") {
			methods = append(methods, call.Method)
		}
	}
	return methods
}

// gcpFirstBootstrapCalls are the calls of tofu of a first bootstrap on Google Cloud: an
// apply with a local state, then the move of the state into the gcs backend.
func gcpFirstBootstrapCalls(f *gcpOperatorFake) []string {
	vars := "-var=broker_principal=serviceAccount:" + gcpTestCore + " -var=env_name=test-env " +
		"-var=project_id=fixture-project -var=region=us-central1 " +
		"-var=state_location=" + gcpTestBucket
	gcs := "-backend-config=bucket=" + gcpTestBucket +
		" -backend-config=prefix=test-env/00-bootstrap"
	return []string{
		"00-bootstrap|local-backend|init -no-color -input=false -backend-config=path=" +
			f.localState(),
		"00-bootstrap|local-backend|plan -no-color -input=false -out=PLAN " + vars,
		"00-bootstrap|local-backend|show -json PLAN",
		"00-bootstrap|local-backend|apply -no-color -input=false PLAN",
		"00-bootstrap|local-backend|output -json",
		"00-bootstrap|own-backend|init -no-color -input=false -migrate-state -force-copy " + gcs,
		"00-bootstrap|own-backend|init -no-color -input=false " + gcs,
		"00-bootstrap|own-backend|state pull",
		"00-bootstrap|own-backend|init -no-color -input=false " + gcs,
		"00-bootstrap|own-backend|output -json",
	}
}

func TestBootstrapOnGCPMovesTheStateIntoTheBucketAndWritesTheSetting(t *testing.T) {
	f := newGCPOperatorFake(t)
	if err := bootstrapGCP(context.Background(), f.options(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, want := f.calls(), gcpFirstBootstrapCalls(f); !slices.Equal(got, want) {
		t.Fatalf("tofu was called with\n%s\nwant\n%s", strings.Join(got, "\n"),
			strings.Join(want, "\n"))
	}
	gets := f.project.Calls("storage.objects.get")
	if len(gets) != 1 || !strings.HasPrefix(gets[0].Path, "/storage/v1/b/"+gcpTestBucket+
		"/o/test-env%2F00-bootstrap%2Fdefault.tfstate?") {
		t.Errorf("Cloud Storage was asked for the state with %+v", gets)
	}
	if !exists(t, f.gcsPath("00-bootstrap")) {
		t.Error("the bucket does not hold the state of 00-bootstrap")
	}
	if exists(t, f.localState()) {
		t.Error("the local state file is left after the move into the bucket")
	}
	checkGCPSetting(t, f)
	checkGCPOnlyAVersionAdded(t, f)
	checkGCPSignIn(t, f)
}

// checkGCPSetting checks that the core reads the setting from Secret Manager in the form that
// the control plane reads, without the sensitive output.
func checkGCPSetting(t *testing.T, f *gcpOperatorFake) {
	t.Helper()
	tokens := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: gcpPersonToken})
	service, err := gcpsecrets.NewService(t.Context(), tokens, f.project.URL()+"/secretmanager/")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := gcpsecrets.Load(t.Context(), service, gcptest.DefaultID, "test-env")
	if err != nil {
		t.Fatalf("the core cannot read its settings: %v", err)
	}
	value := settings[gcpBootstrapEnv]
	parsed, err := gcptarget.ParseBootstrap(value)
	if err != nil {
		t.Fatalf("the control plane cannot read the setting %s: %v", value, err)
	}
	if parsed.Backend["bucket"] != gcpTestBucket || strings.Contains(value, "secret-from-tofu") {
		t.Errorf("the setting is %s, want the outputs without the sensitive one", value)
	}
}

// checkGCPOnlyAVersionAdded checks that the bootstrap added one version to the secret that
// the home stack made, and neither made a secret nor changed the policy of one: the person
// needs no right to do either.
func checkGCPOnlyAVersionAdded(t *testing.T, f *gcpOperatorFake) {
	t.Helper()
	added := f.project.Calls("secretmanager.secrets.addVersion")
	if len(added) != 1 || !strings.Contains(added[0].Path, "/secrets/"+gcpTestSetting+
		":addVersion") {
		t.Errorf("addVersion calls: %+v", added)
	}
	for _, method := range []string{"secretmanager.secrets.create",
		"secretmanager.secrets.setIamPolicy"} {
		if calls := f.project.Calls(method); len(calls) != 0 {
			t.Errorf("the bootstrap called %s: %+v", method, calls)
		}
	}
}

// Without the secret that the home stack makes, the bootstrap applies the layer and then
// says to install the home first.
func TestBootstrapOnGCPWithoutTheHomeSaysToInstallItFirst(t *testing.T) {
	f := newGCPOperatorFake(t)
	f.project.Update(func(p *gcptest.Project) { p.Secrets = nil })
	err := bootstrapGCP(context.Background(), f.options(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the secret "+gcpTestSetting+" does not "+
		"exist in the project fixture-project: the home stack makes it") {
		t.Fatalf("error = %v, want one that says to install the home", err)
	}
	if calls := f.project.Calls("secretmanager.secrets.create"); len(calls) != 0 {
		t.Errorf("the bootstrap made the secret: %+v", calls)
	}
}

// checkGCPSignIn checks that each run of OpenTofu had the token of the Google Cloud sign-in
// and no other Google sign-in of the shell.
func checkGCPSignIn(t *testing.T, f *gcpOperatorFake) {
	t.Helper()
	sessions, err := os.ReadFile(filepath.Join(f.dir, "google-session"))
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range strings.Split(strings.TrimSpace(string(sessions)), "\n") {
		if session != gcpPersonToken+"|unset|unset" {
			t.Fatalf("tofu ran with the Google sign-in %q, want only the token of the person",
				session)
		}
	}
}

func TestBootstrapOnGCPAppliesWithTheStateThatTheBucketHolds(t *testing.T) {
	f := newGCPOperatorFake(t)
	ctx := context.Background()
	if err := bootstrapGCP(ctx, f.options(), io.Discard); err != nil {
		t.Fatal(err)
	}
	f.holdInBucket(bootstrapLayer)
	f.clearCalls()
	var out bytes.Buffer
	if err := bootstrapGCP(ctx, f.options(), &out); err != nil {
		t.Fatal(err)
	}
	checkAppliedInTheBucket(t, f.operatorFake)
	if added := f.project.Calls("secretmanager.secrets.addVersion"); len(added) != 1 {
		t.Errorf("the same outputs added a version of the secret: %d versions", len(added))
	}
	if !strings.Contains(out.String(), "The secret "+gcpTestSetting+" of Secret Manager holds "+
		"it already.") {
		t.Errorf("the output does not say that the setting was there: %s", out.String())
	}
}

// checkAppliedInTheBucket checks that 00-bootstrap was applied once with its state in the
// bucket, with no local state and no move.
func checkAppliedInTheBucket(t *testing.T, f *operatorFake) {
	t.Helper()
	for _, call := range f.calls() {
		if strings.Contains(call, "local-backend") || strings.Contains(call, "-migrate-state") {
			t.Errorf("a bootstrap with the state in the bucket called %q", call)
		}
	}
	if len(f.callsOf("00-bootstrap", "apply")) != 1 {
		t.Errorf("the layer was not applied once: %q", f.calls())
	}
}

func TestBootstrapOnGCPAppliesWithALocalStateWhenTheBucketHoldsNone(t *testing.T) {
	f := newGCPOperatorFake(t)
	f.project.Update(func(p *gcptest.Project) { p.Buckets = []string{gcpTestBucket} })
	if err := bootstrapGCP(context.Background(), f.options(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, want := f.calls(), gcpFirstBootstrapCalls(f); !slices.Equal(got, want) {
		t.Fatalf("tofu was called with\n%s\nwant\n%s", strings.Join(got, "\n"),
			strings.Join(want, "\n"))
	}
}

func TestBootstrapOnGCPStopsWhenCloudStorageDoesNotSayWhetherItHoldsTheState(t *testing.T) {
	f := newGCPOperatorFake(t)
	f.project.Fail("storage.objects.get", gcptest.Error{Status: http.StatusForbidden,
		Reason: "forbidden", Message: "denied"})
	err := bootstrapGCP(context.Background(), f.options(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "check whether the bucket "+gcpTestBucket+
		" holds the state of 00-bootstrap") {
		t.Fatalf("error = %v, want one that names the bucket", err)
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Errorf("tofu was called after the failed check: %q", calls)
	}
}

func TestBootstrapOnGCPWithoutTheDenyGuardGivesTheLayerDenyGuardFalse(t *testing.T) {
	f := newGCPOperatorFake(t)
	o := f.options()
	o.install.gcp.denyGuard = "false"
	if err := bootstrapGCP(context.Background(), o, io.Discard); err != nil {
		t.Fatal(err)
	}
	plans := f.callsOf("00-bootstrap", "plan")
	if len(plans) != 1 || !strings.Contains(plans[0], " -var=deny_guard=false ") {
		t.Errorf("the plan was made with %q, want deny_guard=false", plans)
	}
}

func TestBootstrapOnGCPAppliesNothingOfAPlanThatTheGuardRefuses(t *testing.T) {
	f := newGCPOperatorFake(t)
	f.write(filepath.Join(f.dir, "apply-plan.json"), gcpForeignPlan("update"))
	err := bootstrapGCP(context.Background(), f.options(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the installer refused the plan of layer "+
		"00-bootstrap (apply), and nothing of it was applied: it would update "+
		"google_storage_bucket.borrowed (other-bucket), which carries clanker_env=other-env") {
		t.Fatalf("error = %v, want the refusal of the plan of 00-bootstrap", err)
	}
	checkNothingApplied(t, f.operatorFake)
	if calls := f.secretCalls(); len(calls) != 0 {
		t.Errorf("Secret Manager was called after a refused plan: %q", calls)
	}
}

func TestBootstrapOnGCPStopsWhenTheOutputsAreNotAValidSetting(t *testing.T) {
	cases := map[string]string{
		"the outputs of AWS": printedOutputs,
		"an identity in another project": strings.Replace(gcpPrintedOutputs,
			"planner@fixture-project", "planner@other-project", 1),
	}
	for name, outputs := range cases {
		t.Run(name, func(t *testing.T) {
			f := newGCPOperatorFake(t)
			f.write(filepath.Join(f.dir, "outputs.json"), outputs)
			err := bootstrapGCP(context.Background(), f.options(), io.Discard)
			if err == nil || !strings.Contains(err.Error(), "the outputs of 00-bootstrap are "+
				"not a valid CLANKER_GCP_BOOTSTRAP") {
				t.Fatalf("error = %v, want a refusal of the setting", err)
			}
			if calls := f.secretCalls(); len(calls) != 0 {
				t.Errorf("Secret Manager was called for outputs that are not valid: %q", calls)
			}
		})
	}
}

func TestBootstrapAndDestroyOnGCPCheckTheFlagsBeforeAnyCall(t *testing.T) {
	cases := map[string]func(*options){
		"no environment":             func(o *options) { o.env = "local" },
		"an environment name with _": func(o *options) { o.env = "test_env" },
		"an environment named core":  func(o *options) { o.env = "core" },
		"no project":                 func(o *options) { o.install.gcp.project = "" },
		"a project ID with capitals": func(o *options) { o.install.gcp.project = "Fixture-1" },
		"no region":                  func(o *options) { o.region = "" },
		"a zone as the region":       func(o *options) { o.region = "us-central1-a" },
		"a deny guard of no":         func(o *options) { o.install.gcp.denyGuard = "no" },
	}
	commands := map[string]func(context.Context, options, io.Writer) error{
		"bootstrap": bootstrapGCP, "destroy": destroyGCP}
	for name, change := range cases {
		for command, run := range commands {
			t.Run(command+" with "+name, func(t *testing.T) {
				f := newGCPOperatorFake(t)
				o := f.options()
				change(&o)
				if err := run(context.Background(), o, io.Discard); err == nil {
					t.Fatal("no error")
				}
				if google, tofu := f.project.Calls(""), f.calls(); len(google) != 0 ||
					len(tofu) != 0 {
					t.Fatalf("calls before the flags were checked: Google %+v, tofu %q", google,
						tofu)
				}
			})
		}
	}
}

func TestBootstrapOnGCPWithoutASignInStopsBeforeAnyCall(t *testing.T) {
	f := newGCPOperatorFake(t)
	t.Setenv(gcpimage.AccessTokenEnv, "")
	err := bootstrapGCP(context.Background(), f.options(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "clanker gcp login") {
		t.Fatalf("error = %v, want one that says how to sign in", err)
	}
	if google, tofu := f.project.Calls(""), f.calls(); len(google) != 0 || len(tofu) != 0 {
		t.Fatalf("calls without a sign-in: Google %+v, tofu %q", google, tofu)
	}
}

func TestBootstrapOnGCPWithASignInThatEndedSaysToSignInAgain(t *testing.T) {
	f := newGCPOperatorFake(t)
	ctx := context.Background()
	t.Setenv(gcpimage.AccessTokenEnv, "")
	signIn := gcpauthtest.New(t)
	t.Setenv(gcpauth.TestEndpointEnv, signIn.URL)
	if err := signIn.WriteClient(filepath.Join(os.Getenv("HOME"), ".clanker", "gcp")); err != nil {
		t.Fatal(err)
	}
	google, err := gcpauth.Default()
	if err != nil {
		t.Fatal(err)
	}
	command := gcpCommand{google: google, out: io.Discard, open: func(address string) {
		if err := gcpauthtest.Browse(address); err != nil {
			t.Error(err)
		}
	}}
	if err := runGCP(ctx, []string{"login"}, command); err != nil {
		t.Fatal(err)
	}
	signIn.RevokeAll()
	err = bootstrapGCP(ctx, f.options(), io.Discard)
	if !errors.Is(err, gcpauth.ErrSignInEnded) || !strings.Contains(err.Error(), "the Google "+
		"Cloud sign-in gives no access token") {
		t.Fatalf("error = %v, want one that says to sign in again", err)
	}
	if tofu := f.calls(); len(tofu) != 0 {
		t.Fatalf("tofu was called with a sign-in that ended: %q", tofu)
	}
}

// withGCPLayerStates puts states into the fake gcs backend and the setting into Secret
// Manager: 10-network and 00-bootstrap have resources, 40-platform was applied and
// destroyed, and the other layers were never applied.
func withGCPLayerStates(f *gcpOperatorFake) {
	f.write(f.gcsPath("00-bootstrap"), gcpAppliedState)
	f.write(f.gcsPath("10-network"), gcpAppliedState)
	f.write(f.gcsPath("40-platform"), `{"version":4,"resources":[]}`)
	f.project.Update(func(p *gcptest.Project) {
		p.Secrets = map[string][]byte{gcpTestSetting: []byte(gcpPrintedOutputs)}
	})
}

func TestDestroyOnGCPDestroysTheLayersWithResourcesAndTheVersionsOfTheSetting(t *testing.T) {
	f := newGCPOperatorFake(t)
	withGCPLayerStates(f)
	var out bytes.Buffer
	if err := destroyGCP(context.Background(), f.options(), &out); err != nil {
		t.Fatal(err)
	}
	destroyed, pulls, lastPull, firstDestroy := destroyOrder(f.calls())
	if want := []string{"10-network", "00-bootstrap"}; !slices.Equal(destroyed, want) {
		t.Errorf("destroyed %q, want %q", destroyed, want)
	}
	if pulls != 6 || lastPull > firstDestroy {
		t.Errorf("%d layers were checked, the last at call %d and the first destroy at %d: "+
			"want all 6 checked before any destroy", pulls, lastPull, firstDestroy)
	}
	checkGCPNetworkDestroy(t, f)
	checkBootstrapMovedOut(t, f.operatorFake)
	checkGCPSettingRemoved(t, f)
	if !strings.Contains(out.String(), "Environment test-env is destroyed: each layer was "+
		"checked") {
		t.Errorf("the output does not end with the result: %s", out.String())
	}
	checkGCPSignIn(t, f)
}

// checkGCPSettingRemoved checks that the secret of the setting is left with no version for
// the destroy of the home stack, so that a core that starts has no setting of 00-bootstrap.
func checkGCPSettingRemoved(t *testing.T, f *gcpOperatorFake) {
	t.Helper()
	value, found := f.project.Secret(gcpTestSetting)
	if !found || value != nil {
		t.Errorf("the secret of the setting is there: %t, with the value %q", found, value)
	}
	if calls := f.project.Calls("secretmanager.secrets.versions.destroy"); len(calls) != 1 {
		t.Errorf("versions destroyed: %+v", calls)
	}
	if calls := f.project.Calls("secretmanager.secrets.delete"); len(calls) != 0 {
		t.Errorf("the destroy deleted the secret of the home stack: %+v", calls)
	}
}

// checkGCPNetworkDestroy checks that 10-network was destroyed with its state in the gcs
// backend and with the inputs of the layers on Google Cloud.
func checkGCPNetworkDestroy(t *testing.T, f *gcpOperatorFake) {
	t.Helper()
	init := "init -no-color -input=false -backend-config=bucket=" + gcpTestBucket +
		" -backend-config=prefix=test-env/10-network"
	if inits := f.callsOf("10-network", "init"); len(inits) == 0 ||
		!strings.HasSuffix(inits[0], init) {
		t.Errorf("10-network was not used with its state in the bucket: %q", inits)
	}
	destroys := f.callsOf("10-network", destroyCall)
	if len(destroys) != 1 || !strings.HasSuffix(destroys[0], "-var=env_name=test-env "+
		"-var=project_id=fixture-project -var=region=us-central1 -var=state_location="+
		gcpTestBucket) {
		t.Errorf("the destroy of 10-network has not the variables of the job: %q", destroys)
	}
}

// The destroy refuses while 20-cluster or a layer above it has resources, and names each
// one: the steps in the cluster around the destroy of 40-platform are not built yet.
func TestDestroyOnGCPDestroysNothingWhileALayerFromTheClusterUpHasResources(t *testing.T) {
	cases := map[string]struct {
		layers []string
		want   string
	}{
		"the cluster": {[]string{"20-cluster"}, "resources: 20-cluster has 2."},
		"the platform without the cluster": {[]string{"40-platform"},
			"resources: 40-platform has 2."},
		"the cluster and the app": {[]string{"20-cluster", "50-app"},
			"resources: 20-cluster has 2, 50-app has 2."},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newGCPOperatorFake(t)
			withGCPLayerStates(f)
			for _, layer := range c.layers {
				f.write(f.gcsPath(layer), gcpAppliedState)
			}
			err := destroyGCP(context.Background(), f.options(), io.Discard)
			if err == nil || !strings.Contains(err.Error(), "layers of test-env from "+
				"20-cluster up have "+c.want) ||
				!strings.Contains(err.Error(), "Nothing was destroyed") {
				t.Fatalf("error = %v, want the refusal that names %v", err, c.layers)
			}
			checkNothingDestroyed(t, f)
		})
	}
}

// checkNothingDestroyed checks that no layer was destroyed or moved, and that the setting
// keeps its value.
func checkNothingDestroyed(t *testing.T, f *gcpOperatorFake) {
	t.Helper()
	for _, call := range f.calls() {
		if strings.Contains(call, "-destroy") || strings.Contains(call, "-migrate-state") {
			t.Errorf("the refusal was followed by %q", call)
		}
	}
	if value, _ := f.project.Secret(gcpTestSetting); value == nil {
		t.Error("the versions of the setting were destroyed")
	}
}

// The installer runs the same code as `clanker bootstrap --cloud gcp` and `clanker destroy
// --cloud gcp`, with the sign-in, the OpenTofu and the directory of its run.
func TestTheLayersOfTheGCPInstallerAreTheBootstrapAndTheDestroy(t *testing.T) {
	f := newGCPOperatorFake(t)
	t.Setenv(gcpimage.AccessTokenEnv, "")
	layers := gcpWizardInstaller(f.options()).Layers
	request := setup.GCPLayerRequest{Env: "test-env", Project: gcptest.DefaultID,
		Region: "us-central1", WithoutDenyGuard: true, APIs: f.project.URL(),
		Tokens:  oauth2.StaticTokenSource(&oauth2.Token{AccessToken: gcpPersonToken}),
		DataDir: f.dataDir, Log: io.Discard}
	ctx := context.Background()
	if err := layers.Bootstrap(ctx, request); err != nil {
		t.Fatal(err)
	}
	plans := f.callsOf("00-bootstrap", "plan")
	if len(plans) != 1 || !strings.Contains(plans[0], " -var=deny_guard=false ") {
		t.Errorf("the plan was made with %q, want deny_guard=false", plans)
	}
	checkGCPSetting(t, f)
	checkGCPOnlyAVersionAdded(t, f)
	checkGCPSignIn(t, f)
	f.clearCalls()
	f.write(f.gcsPath("20-cluster"), gcpAppliedState)
	if err := layers.Check(ctx, request); err == nil ||
		!strings.Contains(err.Error(), "20-cluster has 2") {
		t.Fatalf("check = %v, want the refusal of the cluster", err)
	}
	checkNothingDestroyed(t, f)
	f.write(f.gcsPath("20-cluster"), `{"version":4,"resources":[]}`)
	if err := layers.Check(ctx, request); err != nil {
		t.Fatal(err)
	}
	if err := layers.Destroy(ctx, request); err != nil {
		t.Fatal(err)
	}
	checkBootstrapMovedOut(t, f.operatorFake)
	checkGCPSettingRemoved(t, f)
}

func TestDestroyOnGCPDeletesNothingOfAPlanThatTheGuardRefuses(t *testing.T) {
	f := newGCPOperatorFake(t)
	withGCPLayerStates(f)
	f.write(filepath.Join(f.dir, "destroy-plan.json"), gcpForeignPlan("delete"))
	err := destroyGCP(context.Background(), f.options(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the installer refused the plan of layer "+
		"10-network (removal), and nothing of it was applied: it would delete "+
		"google_storage_bucket.borrowed (other-bucket), which carries clanker_env=other-env") {
		t.Fatalf("error = %v, want the refusal of the plan of 10-network", err)
	}
	checkNothingApplied(t, f.operatorFake)
	if value, _ := f.project.Secret(gcpTestSetting); value == nil {
		t.Error("the versions of the setting were destroyed after a refused plan")
	}
}

func TestTheGCPBootstrapStackHasTheStateBucketModule(t *testing.T) {
	main, err := os.ReadFile(filepath.Join("..", "..", "platform", "stacks", "gcp",
		"00-bootstrap", "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimSuffix(strings.TrimPrefix(stateBucketModule, "module."), ".")
	if !strings.Contains(string(main), `module "`+name+`" {`) {
		t.Fatalf("layer 00-bootstrap on Google Cloud has no module %q: the destroy looks for "+
			"it in the state", name)
	}
}
