package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	secretmanager "google.golang.org/api/secretmanager/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// settingsFixture is an instance with a service account and the attribute clanker-env, and a
// project with the secrets of two environments.
type settingsFixture struct {
	metadata *gcptest.Metadata
	project  *gcptest.Project
	standby  gcpStandby
}

func newSettingsFixture(t *testing.T) *settingsFixture {
	t.Helper()
	values := instanceValues()
	values["instance/attributes/clanker-env"] = "prod"
	f := &settingsFixture{
		metadata: &gcptest.Metadata{Token: "instance-token", Values: values},
		project: &gcptest.Project{Token: "instance-token", Secrets: map[string][]byte{
			"clanker-prod-CLANKER_ADMIN_EMAIL":    []byte("admin@example.test"),
			"clanker-prod-CLANKER_PUBLIC_URL":     []byte("https://clanker.example.test"),
			"clanker-prod-postgres-admin":         []byte("not a setting"),
			"clanker-staging-CLANKER_ADMIN_EMAIL": []byte("staging-admin@example.test"),
		}}}
	gcptest.Start(t, f.project)
	f.standby = testStandby(gcptest.StartMetadata(t, f.metadata), answeringDNS)
	f.standby.secretsURL = f.project.URL() + "/secretmanager/"
	for _, name := range []string{adminEmailEnv, publicURLEnv, store.URLEnv} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *settingsFixture) reads() []string {
	var paths []string
	for _, call := range f.project.Calls("secretmanager.secrets.versions.access") {
		paths = append(paths, call.Path)
	}
	return paths
}

// noDatabase is the error of a start of the control plane whose settings have no database:
// the settings of the fixture have none, so a start with them ends there.
const noDatabase = "the control plane for gcp needs a database: set " + store.URLEnv

// With its settings read, the core starts the control plane with them. It read the secrets
// of its own environment with the token of the metadata server, and no other secret.
func TestTheCoreOnGoogleCloudReadsItsSettingsFromSecretManager(t *testing.T) {
	log := captureLog(t)
	f := newSettingsFixture(t)
	err := f.standby.run(context.Background(), options{cloud: "gcp", addr: "127.0.0.1:0",
		env: "local"})
	if err == nil || !strings.Contains(err.Error(), noDatabase) {
		t.Fatalf("error = %v, want the start of the control plane to name %q", err, noDatabase)
	}
	if want := `msg="the control plane starts" env=prod`; !strings.Contains(log.String(), want) {
		t.Errorf("the log lacks %s:\n%s", want, log)
	}
	if got := os.Getenv(adminEmailEnv); got != "admin@example.test" {
		t.Errorf("%s = %q", adminEmailEnv, got)
	}
	if got := os.Getenv(publicURLEnv); got != "https://clanker.example.test" {
		t.Errorf("%s = %q", publicURLEnv, got)
	}
	want := `msg="settings read from Secret Manager" project=fixture-project env=prod ` +
		`names="[CLANKER_ADMIN_EMAIL CLANKER_PUBLIC_URL]"`
	if !strings.Contains(log.String(), want) {
		t.Errorf("the log lacks %s:\n%s", want, log)
	}
	if strings.Contains(log.String(), "admin@example.test") {
		t.Errorf("the log has a value of a setting:\n%s", log)
	}
	for _, path := range f.reads() {
		if !strings.Contains(path, "/secrets/clanker-prod-CLANKER_") {
			t.Errorf("read %s, which is not a setting of the environment", path)
		}
	}
	if len(f.reads()) != 2 {
		t.Errorf("reads: %v", f.reads())
	}
	for _, call := range f.project.Calls("") {
		if call.Token != "instance-token" {
			t.Errorf("%s was called with the token %q", call.Method, call.Token)
		}
	}
}

func TestTheCoreOnGoogleCloudTakesTheEnvironmentOfTheFlagOverTheAttribute(t *testing.T) {
	captureLog(t)
	f := newSettingsFixture(t)
	err := f.standby.run(context.Background(), options{cloud: "gcp", addr: "127.0.0.1:0",
		env: "staging"})
	if err == nil || !strings.Contains(err.Error(), noDatabase) {
		t.Fatalf("error = %v", err)
	}
	if got := os.Getenv(adminEmailEnv); got != "staging-admin@example.test" {
		t.Errorf("%s = %q", adminEmailEnv, got)
	}
	for _, call := range f.metadata.Calls() {
		if strings.Contains(call, "clanker-env") {
			t.Errorf("the attribute was read although --env was given")
		}
	}
}

// A failed read of the settings is a line, and the reason on /healthz. The core stays up.
func TestTheCoreOnGoogleCloudStandsByWhenItCannotReadItsSettings(t *testing.T) {
	cases := map[string]struct {
		change func(*settingsFixture)
		want   string
	}{
		"no secret of the environment": {func(f *settingsFixture) {
			f.project.Secrets = map[string][]byte{"clanker-staging-CLANKER_ADMIN_EMAIL": nil}
		}, "there is no secret named clanker-prod-<NAME> in the project fixture-project"},
		"access denied": {func(f *settingsFixture) {
			f.project.Fail("secretmanager.secrets.versions.access", gcptest.Error{
				Status: http.StatusForbidden, Reason: "forbidden", Message: "Permission denied"})
		}, "read the secret clanker-prod-CLANKER_ADMIN_EMAIL in the project fixture-project"},
		"list denied": {func(f *settingsFixture) {
			f.project.Fail("secretmanager.secrets.list", gcptest.Error{
				Status: http.StatusForbidden, Reason: "forbidden", Message: "Permission denied"})
		}, "The service account of the instance needs secretmanager.secrets.list on the project"},
		"no token": {func(f *settingsFixture) { f.metadata.Token = "" },
			"the instance has no service account, so the metadata server gives no access token"},
		"token refused": {func(f *settingsFixture) {
			f.metadata.TokenStatus = http.StatusForbidden
		}, "read the access token of the instance"},
		"token of another account": {func(f *settingsFixture) {
			f.project.Token = "another-token"
		}, "invalid authentication credentials"},
		"no environment": {func(f *settingsFixture) {
			delete(f.metadata.Values, "instance/attributes/clanker-env")
		}, "the core does not know its environment"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			log := captureLog(t)
			f := newSettingsFixture(t)
			c.change(f)
			standby := f.standby
			addr, _ := startStandby(t, standby, log)
			status, body := get(t, "http://"+addr+"/healthz")
			if status != http.StatusServiceUnavailable || !strings.Contains(body, c.want) {
				t.Errorf("/healthz = %d %q, want %q", status, body, c.want)
			}
			if status, _ := get(t, "http://"+addr+"/livez"); status != http.StatusOK {
				t.Errorf("/livez = %d", status)
			}
			if !strings.Contains(log.String(), `level=ERROR msg="the core cannot read its `+
				`settings"`) {
				t.Errorf("the log lacks the error:\n%s", log)
			}
			if got := os.Getenv(adminEmailEnv); got != "" {
				t.Errorf("a setting was applied after a failed read: %q", got)
			}
		})
	}
}

func TestTheCoreOnGoogleCloudRefusesASettingOfTheChecks(t *testing.T) {
	log := captureLog(t)
	f := newSettingsFixture(t)
	f.project.Secrets["clanker-prod-CLANKER_TEST_ENDPOINT"] = []byte("http://127.0.0.1:1")
	addr, _ := startStandby(t, f.standby, log)
	_, body := get(t, "http://"+addr+"/healthz")
	want := "the secret clanker-prod-CLANKER_TEST_ENDPOINT is for the checks only, and Secret " +
		"Manager cannot give it: remove the secret"
	if !strings.Contains(body, want) {
		t.Errorf("/healthz = %q", body)
	}
	if got := os.Getenv(adminEmailEnv); got != "" {
		t.Errorf("a setting was applied before the check: %q", got)
	}
}

func TestTheCoreOnGoogleCloudDoesNotReadSettingsWithoutTheMetadataServer(t *testing.T) {
	log := captureLog(t)
	f := newSettingsFixture(t)
	f.standby.metadata.URL = "http://127.0.0.1:1/computeMetadata/v1/"
	startStandby(t, f.standby, log)
	if n := len(f.project.Calls("")); n != 0 {
		t.Errorf("%d calls to Secret Manager without an instance", n)
	}
}

// The home stack makes the secrets of the settings that the core writes itself with no
// version. The core starts without them, and reads the value that its writer adds.
func TestTheCoreOnGoogleCloudReadsTheSettingsThatItWritesItself(t *testing.T) {
	log := captureLog(t)
	f := newSettingsFixture(t)
	for _, name := range ownsettings.Names() {
		f.project.Secrets["clanker-prod-"+name] = nil
	}
	f.project.Secrets["clanker-prod-"+slackChannelEnv] = []byte(" ")
	unsetOwnSettings(t)
	writer := ownsettings.Secrets{Service: f.service(t), Project: gcptest.DefaultID,
		Env: "prod"}
	writeSettings(t, writer, map[string]string{slackBotTokenEnv: "xoxb-1-2-abc"})
	err := f.standby.run(context.Background(), options{cloud: "gcp", addr: "127.0.0.1:0",
		env: "local"})
	if err == nil || !strings.Contains(err.Error(), noDatabase) {
		t.Fatalf("error = %v, want the start of the control plane to name %q", err, noDatabase)
	}
	wantSettings(t, map[string]string{slackBotTokenEnv: "xoxb-1-2-abc", slackAppTokenEnv: "",
		slackChannelEnv: ""})
	want := `names="[CLANKER_ADMIN_EMAIL CLANKER_PUBLIC_URL CLANKER_SLACK_BOT_TOKEN]"`
	if !strings.Contains(log.String(), want) {
		t.Errorf("the log lacks %s:\n%s", want, log)
	}
	if strings.Contains(log.String(), "xoxb-1-2-abc") {
		t.Errorf("the log has the token:\n%s", log)
	}
}

// service returns a client of Secret Manager of the project of the fixture.
func (f *settingsFixture) service(t *testing.T) *secretmanager.Service {
	t.Helper()
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "instance-token"})
	service, err := gcpsecrets.NewService(t.Context(), source, f.project.URL()+"/secretmanager/")
	if err != nil {
		t.Fatal(err)
	}
	return service
}
