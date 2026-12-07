package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// someLauncher is a launcher of runners that a test never calls.
type someLauncher struct{}

func (someLauncher) Launch(context.Context, string, jobspec.Spec) error { return nil }

func TestTheCoreOnAWSStandsByAndNamesEachMissingSetting(t *testing.T) {
	withBackend := orchestrator.EnvConfig{Name: "prod", Cloud: "aws",
		Backend: map[string]string{"bucket": "state"}}
	noBackend := orchestrator.EnvConfig{Name: "prod", Cloud: "aws"}
	fargate, none := someLauncher{}, noLauncher{cloud: "aws"}
	cases := []struct {
		name      string
		env       orchestrator.EnvConfig
		hasIssuer bool
		launcher  dispatch.Launcher
		want      string
	}{
		{"all present", withBackend, true, fargate, ""},
		{"no bootstrap", noBackend, false, fargate, "set " + bootstrapEnv},
		{"no issuer", withBackend, false, fargate, "set " + bootstrapEnv},
		{"no backend", noBackend, true, fargate, "set " + bootstrapEnv},
		{"no runner setting", withBackend, true, none, "set " + awsRunnerEnv},
		{"nothing", noBackend, false, none, "set " + bootstrapEnv + " and " + awsRunnerEnv},
	}
	for _, c := range cases {
		if got := standbyReason("aws", c.env, c.hasIssuer, c.launcher); got != c.want {
			t.Errorf("%s: reason %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTheLocalTargetNeverStandsByAndAnotherCloudAlwaysDoes(t *testing.T) {
	if got := standbyReason("local", orchestrator.EnvConfig{Cloud: "local"}, false,
		someLauncher{}); got != "" {
		t.Errorf("local: reason %q, want none", got)
	}
	want := "the control plane cannot plan a layer on azure yet"
	if got := standbyReason("azure", orchestrator.EnvConfig{Cloud: "azure"}, true,
		someLauncher{}); got != want {
		t.Errorf("azure: reason %q, want %q", got, want)
	}
	reason := gcpNoRunner(environment(nil))
	if got := standbyReason("gcp", orchestrator.EnvConfig{Cloud: "gcp", NoRunner: reason},
		true, someLauncher{}); got != reason {
		t.Errorf("gcp: reason %q, want %q", got, reason)
	}
	if got := standbyReason("gcp", orchestrator.EnvConfig{Cloud: "gcp"}, true,
		someLauncher{}); got != "" {
		t.Errorf("gcp with a runner: reason %q, want none", got)
	}
}

// Without the settings of its runners, the core on Google Cloud has no runner, and the
// reason names exactly the missing settings.
func TestTheReasonWithoutARunnerOnGoogleCloudNamesEachMissingSetting(t *testing.T) {
	cases := map[string][]string{
		gcpBootstrapEnv + " and " + gcpRunnerEnv: {"", ""},
		gcpRunnerEnv:                             {exampleGCPBootstrap, ""},
		gcpBootstrapEnv:                          {"", exampleGCPRunner},
	}
	for missing, settings := range cases {
		runnerSettings(t, settings[0], settings[1], "https://core.example.test", "")
		if reason := gcpNoRunner(os.Getenv); !strings.Contains(reason, "set "+missing+" (") {
			t.Errorf("the reason %q does not name %s", reason, missing)
		}
	}
}

// Without the bootstrap setting, the environment of the core on Google Cloud has no runner.
func TestTheCoreOnGoogleCloudWithoutTheBootstrapHasNoRunner(t *testing.T) {
	runnerSettings(t, "", exampleGCPRunner, "https://core.example.test", "")
	env, err := envConfig(context.Background(), nil, options{cloud: "gcp", env: "prod"},
		&target{})
	if err != nil || env.NoRunner != gcpNoRunner(os.Getenv) || env.NoRunner == "" ||
		env.Name != "prod" {
		t.Errorf("environment = %+v, %v; want no runner", env, err)
	}
}

// Without the runner setting, the core on Google Cloud has no launcher of runners: a job
// that reaches the dispatcher fails with the reason.
func TestTheCoreOnGoogleCloudWithoutTheRunnerSettingFailsEachJob(t *testing.T) {
	runnerSettings(t, exampleGCPBootstrap, "", "", "")
	d, err := newDispatcher(context.Background(), options{cloud: "gcp", addr: ":7070"})
	if err != nil {
		t.Fatal(err)
	}
	reason := gcpNoRunner(os.Getenv)
	if err := d.Launcher.Launch(context.Background(), "token", jobspec.Spec{}); err == nil ||
		err.Error() != reason || !strings.Contains(reason, "set "+gcpRunnerEnv+" (") {
		t.Errorf("launch: %v, want %q", err, reason)
	}
}

func TestACloudHasOnlyTheChannelsThatItsSettingsName(t *testing.T) {
	got := channelTargets("aws", "127.0.0.1:7071", environment(nil))
	if got != (targets{}) {
		t.Errorf("aws with no setting: %+v, want no channel", got)
	}
	got = channelTargets("aws", "127.0.0.1:7071", environment(map[string]string{
		"CLANKER_SMTP_ADDR": "smtp.example.com:587", "CLANKER_SLACK_WEBHOOK": "https://slack"}))
	if got != (targets{email: "smtp.example.com:587", slack: "https://slack"}) {
		t.Errorf("aws with email and Slack: %+v", got)
	}
}

func TestTheLocalTargetSendsToMailpitAndTheSinkWithoutASetting(t *testing.T) {
	got := channelTargets("local", "127.0.0.1:7071", environment(map[string]string{
		"CLANKER_TEAMS_WEBHOOK": "https://teams"}))
	want := targets{email: "127.0.0.1:1025", slack: "http://127.0.0.1:7071/slack",
		teams: "https://teams", discord: "http://127.0.0.1:7071/discord"}
	if got != want {
		t.Errorf("local: %+v, want %+v", got, want)
	}
}

func TestTheLinksOfNotificationsStartWithThePublicURL(t *testing.T) {
	public := environment(map[string]string{publicURLEnv: "https://src.example.com/"})
	if got := linkBase("10.0.1.5:7070", public); got != "https://src.example.com" {
		t.Errorf("with a public URL: %q", got)
	}
	if got := linkBase("127.0.0.1:7070", environment(nil)); got != "http://127.0.0.1:7070" {
		t.Errorf("without a public URL: %q", got)
	}
}
