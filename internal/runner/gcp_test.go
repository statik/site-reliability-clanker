package runner

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

const exampleGoogleSecret = "ya29.example-secret-of-the-job"

var exampleGoogleToken = &jobspec.GCPToken{AccessToken: exampleGoogleSecret,
	ServiceAccount: "applier-10@project.example",
	Expires:        time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}

// googleSignIns are the variables that give a program a Google sign-in of its own.
var googleSignIns = []string{"GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS",
	"GOOGLE_CLOUD_KEYFILE_JSON", "GCLOUD_KEYFILE_JSON", "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT",
	"GOOGLE_BACKEND_CREDENTIALS", "CLOUDSDK_AUTH_ACCESS_TOKEN", "CLOUDSDK_CORE_PROJECT"}

// envTofu stands in for tofu: it writes the Google variables of its environment to the file
// $FAKE_TOFU_ENV, one NAME=value on each line.
const envTofu = `#!/bin/sh
env | grep -E '^(GOOGLE_|GCLOUD_|CLOUDSDK_)' | sort >> "$FAKE_TOFU_ENV" || true
case "$1" in output) echo '{}' ;; esac
`

func googleJobSetup(t *testing.T) (Job, string) {
	t.Helper()
	bin, files := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(envTofu), 0o755); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(files, "env")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TOFU_ENV", seen)
	for _, name := range googleSignIns {
		t.Setenv(name, "from-the-runner")
	}
	t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "from-the-runner")
	checkout := t.TempDir()
	if err := os.MkdirAll(filepath.Join(checkout, "platform", "stacks", "gcp", "00-bootstrap"),
		0o755); err != nil {
		t.Fatal(err)
	}
	job := Job{Env: "prod", Cloud: "gcp", Layer: "00-bootstrap", Checkout: Checkout{Dir: checkout},
		Backend: GCSBackend("state-of-prod", "prod", "00-bootstrap"), Log: &bytes.Buffer{}}
	return job, seen
}

func TestTofuGetsTheTokenOfTheJobAndNoOtherGoogleSignIn(t *testing.T) {
	job, seen := googleJobSetup(t)
	job.GCP = exampleGoogleToken
	if _, err := newRunner(t).ApplyDirect(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(text))
	want := "GOOGLE_OAUTH_ACCESS_TOKEN=" + exampleGoogleSecret
	for _, line := range lines {
		if line != want {
			t.Errorf("tofu saw %q, want only %q", line, want)
		}
	}
	if len(lines) == 0 {
		t.Fatal("tofu was not run or saw no Google variable")
	}
	if strings.Contains(job.Log.(*bytes.Buffer).String(), exampleGoogleSecret) {
		t.Errorf("the log of the job holds the token")
	}
}

func TestAJobWithoutATokenKeepsTheGoogleEnvironmentOfTheRunner(t *testing.T) {
	job, seen := googleJobSetup(t)
	if _, err := newRunner(t).ApplyDirect(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(seen)
	if err != nil ||
		!strings.Contains(string(text), "GOOGLE_APPLICATION_CREDENTIALS=from-the-runner") {
		t.Errorf("tofu saw %q, %v: a job without a token keeps the environment", text, err)
	}
}

func TestTheGoogleTokenReplacesTheSignInsOfTheRunnerAndKeepsOtherVariables(t *testing.T) {
	env := gcpEnv([]string{"PATH=/bin", "GOOGLE_CREDENTIALS=x", "CLOUDSDK_CORE_PROJECT=p",
		"GOOGLE_OAUTH_ACCESS_TOKEN=old", "GOOGLE_REGION=keep"}, exampleGoogleToken)
	want := []string{"PATH=/bin", "GOOGLE_REGION=keep",
		"GOOGLE_OAUTH_ACCESS_TOKEN=" + exampleGoogleSecret}
	if !reflect.DeepEqual(env, want) {
		t.Errorf("env = %q, want %q", env, want)
	}
}

func TestNoGoogleTokenInTheTextOrLogFormsOfAJobOrAnError(t *testing.T) {
	spec := jobspec.Spec{Kind: jobspec.KindApply, Env: "prod", GCP: exampleGoogleToken}
	things := map[string]any{"token": exampleGoogleToken, "value": *exampleGoogleToken,
		"spec": spec, "job": Job{Env: "prod", GCP: exampleGoogleToken},
		"jobspec job": jobspec.Job{Spec: spec}}
	for name, thing := range things {
		var text, jsonLog bytes.Buffer
		slog.New(slog.NewTextHandler(&text, nil)).Info("job", "thing", thing)
		slog.New(slog.NewJSONHandler(&jsonLog, nil)).Info("job", "thing", thing)
		forms := []string{fmt.Sprintf("%v", thing), fmt.Sprintf("%+v", thing),
			fmt.Sprintf("%#v", thing), fmt.Errorf("failed: %v: %w", thing,
				fmt.Errorf("inner %+v", thing)).Error(), text.String(), jsonLog.String()}
		for i, form := range forms {
			if strings.Contains(form, exampleGoogleSecret) {
				t.Errorf("%s, form %d holds the token: %s", name, i, form)
			}
		}
	}
}

func TestTheGCSBackendHasExactlyABucketAndAPrefix(t *testing.T) {
	want := map[string]string{"bucket": "state-of-prod", "prefix": "prod/30-data"}
	if got := GCSBackend("state-of-prod", "prod", "30-data"); !reflect.DeepEqual(got, want) {
		t.Errorf("GCSBackend = %v, want %v", got, want)
	}
	if err := checkGCSBackend(want); err != nil {
		t.Errorf("checkGCSBackend refused its own settings: %v", err)
	}
}

func TestCheckGCSBackendNamesTheSignInSettingsItRefuses(t *testing.T) {
	for _, name := range []string{"access_token", "credentials", "impersonate_service_account",
		"key"} {
		settings := GCSBackend("state-of-prod", "prod", "10-network")
		settings[name] = "x"
		err := checkGCSBackend(settings)
		if err == nil || !strings.Contains(err.Error(), `"`+name+`"`) ||
			!strings.Contains(err.Error(), "token of the job") {
			t.Errorf("setting %s: error = %v, want a refusal that says the job signs in", name, err)
		}
	}
}

func TestAGCSBackendThatIsNotExactlyABucketAndAPrefixRunsNoTofu(t *testing.T) {
	cases := map[string]func(map[string]string){
		"access_token": func(b map[string]string) { b["access_token"] = "ya29.x" },
		"credentials":  func(b map[string]string) { b["credentials"] = "{}" },
		"impersonate_service_account": func(b map[string]string) {
			b["impersonate_service_account"] = "a@b"
		},
		"key":             func(b map[string]string) { b["key"] = "prod/layer.tfstate" },
		"a local path":    func(b map[string]string) { b["path"] = "/tmp/state" },
		"no prefix":       func(b map[string]string) { delete(b, "prefix") },
		"an empty bucket": func(b map[string]string) { b["bucket"] = "" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			job, seen := googleJobSetup(t)
			job.GCP = exampleGoogleToken
			change(job.Backend)
			_, err := newRunner(t).ApplyDirect(context.Background(), job)
			if err == nil || !strings.Contains(err.Error(), "gcs backend") {
				t.Fatalf("error = %v, want a refusal of the gcs settings", err)
			}
			if strings.Contains(err.Error(), "ya29") {
				t.Errorf("the error holds a secret: %v", err)
			}
			if _, statErr := os.Stat(seen); statErr == nil {
				t.Error("tofu was called")
			}
		})
	}
}
