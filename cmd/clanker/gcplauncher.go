package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/gcprunner"
	"github.com/statik/site-reliability-clanker/internal/gcptarget"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/runner"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// gcpRunnerEnv says where the runners run on Google Cloud, as JSON: the Cloud Run job and the
// runner account of each identity (gcpRunnerSetting). The home stack writes it. The core
// reads it from Secret Manager with its other settings, such as gcpBootstrapEnv, which the
// bootstrap of 00-bootstrap writes in `clanker install --cloud gcp` and `clanker bootstrap
// --cloud gcp`. Neither of them is a secret.
const gcpRunnerEnv = "CLANKER_GCP_RUNNER"

// cloudRunColdStart is how long Cloud Run can take from a launch to the start of the runner:
// it must start the task and pull the runner image, which takes up to about 3 minutes on a
// cold start.
const cloudRunColdStart = 3 * time.Minute

// cloudRunStartGrace is how long a runner on Cloud Run has from its launch to a first fetch
// that the core accepts: the cold start, then the 2 minutes in which the runner asks again
// while the core answers 503 or the network of the task does not connect yet
// (runner.FirstFetchFor). A refused fetch is no sign of life, so the grace covers both: 5
// minutes.
const cloudRunStartGrace = cloudRunColdStart + runner.FirstFetchFor

// googleEndpoints are the roots of the Google APIs that the core calls for its runners: IAM
// Credentials, Cloud Run and the keys of Google ID tokens. An empty root is Google's. Only
// tests give stand-ins.
type googleEndpoints struct{ iam, run, keys string }

// gcpAPIs are what the core on Google Cloud uses for its runners: the metadata server of its
// VM, which gives the access tokens of its service account, and the Google APIs.
type gcpAPIs struct {
	metadata  gcemetadata.Reader
	endpoints googleEndpoints
	// settings writes the Slack settings of the core into Secret Manager.
	settings ownsettings.Writer
}

// gcpNoRunner says why the core on Google Cloud cannot start a runner: the settings of the
// runners that are missing. It is empty when both are set. Each step that needs a runner
// fails with it.
func gcpNoRunner(getenv func(string) string) string {
	missing := []string{}
	for _, name := range []string{gcpBootstrapEnv, gcpRunnerEnv} {
		if getenv(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return "the control plane has no runner on Google Cloud: set " +
		strings.Join(missing, " and ") + " (" + gcpBootstrapEnv + " is what `tofu output " +
		"-json` prints in layer 00-bootstrap, " + gcpRunnerEnv + " the Cloud Run jobs and " +
		"runner accounts of the home stack)"
}

// gcpEnvironment reads the outputs of layer 00-bootstrap on Google Cloud. With them, the
// control plane records them as the outputs of that layer, so that the layer above can be
// planned; the environment gets the gcs backend, the project and the region of its layers;
// and the broker gets an issuer of Google tokens of the agent accounts, which it mints with
// the token of the core from the metadata server. Without either setting of the runners the
// environment has no runner (gcpNoRunner). A setting that is not valid stops the start.
func gcpEnvironment(ctx context.Context, c *components, env orchestrator.EnvConfig,
	google gcpAPIs) (orchestrator.EnvConfig, broker.Issuer, error) {
	env.NoRunner = gcpNoRunner(os.Getenv)
	text := os.Getenv(gcpBootstrapEnv)
	if text == "" {
		slog.Warn("the control plane plans no layer and the broker issues no Google token: " +
			"set " + gcpBootstrapEnv + " to what `tofu output -json` prints in layer " +
			"00-bootstrap")
		return env, nil, nil
	}
	bootstrap, err := gcptarget.ParseBootstrap(text)
	if err != nil {
		return env, nil, fmt.Errorf("%s: %w", gcpBootstrapEnv, err)
	}
	if err := store.SetLayerOutputs(c.db, env.Name, orchestrator.Layers[0], bootstrap.Outputs,
		store.FormatTime(c.clock.Now())); err != nil {
		return env, nil, err
	}
	env.Backend, env.Project, env.Region = bootstrap.Backend, bootstrap.Project, bootstrap.Region
	issuer := gcptarget.New(google.metadata.TokenSource(ctx), bootstrap,
		func(e audit.Event) error {
			_, err := c.log.Append(e)
			return err
		})
	if google.endpoints.iam != "" {
		issuer.Endpoint = google.endpoints.iam
	}
	slog.Info("the layers keep their state in Cloud Storage", "env", env.Name,
		"project", env.Project, "region", env.Region, "bucket", env.Backend["bucket"])
	slog.Info("the broker issues Google tokens of the agent accounts",
		"identities", slices.Sorted(maps.Keys(bootstrap.Accounts)))
	return env, issuer, nil
}

// gcpDispatcher returns the dispatcher of the jobs on Google Cloud: each runner is an
// execution of the Cloud Run job of its identity. Without the setting of the runners, its
// launcher fails each job with the reason.
func gcpDispatcher(ctx context.Context, o options) (*dispatch.Dispatcher, error) {
	cloudRun, err := gcpLauncher(ctx, o.gcp)
	if err != nil {
		return nil, err
	}
	if cloudRun == nil {
		return dispatch.New(noLauncher{cloud: o.cloud, reason: gcpNoRunner(os.Getenv)}), nil
	}
	d := dispatch.New(cloudRun)
	d.StartGrace = cloudRunStartGrace
	return d, nil
}

// gcpLauncher returns the launcher of the runners on Cloud Run, which runs the jobs and
// checks the ID tokens of the runners with the token of the core from the metadata server.
// Without the setting it returns no launcher. A setting that is not valid stops the start.
func gcpLauncher(ctx context.Context, google gcpAPIs) (*gcprunner.Launcher, error) {
	text := os.Getenv(gcpRunnerEnv)
	if text == "" {
		slog.Warn("the control plane starts no runner on Google Cloud: set " + gcpRunnerEnv +
			" to the Cloud Run jobs and the runner accounts of the identities")
		return nil, nil
	}
	config, err := parseGCPRunner(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", gcpRunnerEnv, err)
	}
	if config.CoreURL, err = gcpCoreURL(os.Getenv); err != nil {
		return nil, err
	}
	launcher, err := gcprunner.New(config, google.metadata.TokenSource(ctx))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", gcpRunnerEnv, err)
	}
	if google.endpoints.run != "" {
		launcher.RunURL = google.endpoints.run
	}
	if google.endpoints.keys != "" {
		launcher.KeysURL = google.endpoints.keys
	}
	slog.Info("runners start as executions of Cloud Run jobs", "project", config.Project,
		"region", config.Region, "identities", slices.Sorted(maps.Keys(config.Runners)),
		"core_url", config.CoreURL)
	return launcher, nil
}

// gcpCoreURL returns the address of the core as a runner on Cloud Run reaches it, which is
// also the audience of the ID token of the runner: the setting CLANKER_CORE_URL, or else
// CLANKER_PUBLIC_URL, the name of the dashboard on the internal load balancer. A runner
// cannot reach the core directly, because the firewall of the core lets only the load
// balancer reach its port.
func gcpCoreURL(getenv func(string) string) (string, error) {
	if text := getenv(dispatch.CoreURLEnv); text != "" {
		return text, nil
	}
	if public := strings.TrimRight(getenv(publicURLEnv), "/"); public != "" {
		return public, nil
	}
	return "", fmt.Errorf("%s is set, so the control plane starts runners on Cloud Run: set "+
		"%s to the address of the dashboard on the internal load balancer, such as "+
		"https://src-prod.example.com, or %s to the address of the core that the runners "+
		"reach", gcpRunnerEnv, publicURLEnv, dispatch.CoreURLEnv)
}

// gcpRunnerSetting is the JSON of CLANKER_GCP_RUNNER, which the home stack writes:
//
//	{"project": "<project ID>", "region": "us-central1", "container": "runner",
//	 "runners": {
//	   "planner": {"job": "<Cloud Run job>", "email": "<runner account email>",
//	     "unique_id": "<unique ID of the runner account>"},
//	   "applier-10-network": {...}, ...}}
//
// project and region are where the Cloud Run jobs are, and container is the name of the
// runner container in each job, which gets the address of the core and the token of its
// job. runners has the job and the runner account of each identity: planner, and
// applier-<layer> for each layer that the control plane applies. Each identity needs a job
// and an account of its own: an ID token proves the account, not the execution. The unique ID
// is the number that is the sub claim of the ID tokens of the account; the core compares it,
// because a new account can get the email of a deleted one. Each field is required, and
// the setting refuses a field that it does not have.
type gcpRunnerSetting struct {
	Project   string                  `json:"project"`
	Region    string                  `json:"region"`
	Container string                  `json:"container"`
	Runners   map[string]gcpRunnerJob `json:"runners"`
}

// gcpRunnerJob is the Cloud Run job and the runner account of one identity.
type gcpRunnerJob struct {
	Job      string `json:"job"`
	Email    string `json:"email"`
	UniqueID string `json:"unique_id"`
}

// uniqueID is the unique ID of a service account: a number.
var uniqueID = regexp.MustCompile(`^[0-9]+$`)

// parseGCPRunner reads CLANKER_GCP_RUNNER into the config of the launcher, without the core
// URL. gcprunner.New checks the rest of the config.
func parseGCPRunner(text string) (gcprunner.Config, error) {
	var setting gcpRunnerSetting
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&setting); err != nil {
		return gcprunner.Config{}, fmt.Errorf("it is not the JSON of the Cloud Run jobs of the "+
			"runners, {\"project\", \"region\", \"container\", \"runners\": {<identity>: "+
			"{\"job\", \"email\", \"unique_id\"}}}: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return gcprunner.Config{}, errors.New("it has more text after its JSON object")
	}
	config := gcprunner.Config{Project: setting.Project, Region: setting.Region,
		Container: setting.Container, Runners: map[string]gcprunner.Runner{}}
	for identity, job := range setting.Runners {
		if !uniqueID.MatchString(job.UniqueID) {
			return gcprunner.Config{}, fmt.Errorf("the unique ID %q of the runner account of %s "+
				"is not a number: give the uniqueId of the service account, the sub claim of "+
				"its ID tokens", job.UniqueID, identity)
		}
		config.Runners[identity] = gcprunner.Runner{Job: job.Job, Email: job.Email,
			UniqueID: job.UniqueID}
	}
	return config, nil
}
