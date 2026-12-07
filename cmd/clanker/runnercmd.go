package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/launch"
	"github.com/statik/site-reliability-clanker/internal/runner"
)

// cloudRunExecutionEnv names the execution of a task of a Cloud Run job. Cloud Run sets it
// in each task, so the runner is on Cloud Run when it is set.
const cloudRunExecutionEnv = "CLOUD_RUN_EXECUTION"

// runRunner is the runner process: it runs the one job of its token and ends. The control
// plane starts it. A person does not.
func runRunner(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("clanker runner", flag.ContinueOnError)
	dir := fs.String("data", "", "directory of the runner: state, checkouts and provider cache")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return serveRunner(ctx, *dir, runnerHost{getenv: os.Getenv, metadata: gcemetadata.New()})
}

// runnerHost is what the runner reads from the place where it runs: its variables, and the
// metadata server on Google Cloud. Tests replace them.
type runnerHost struct {
	getenv   func(string) string
	metadata gcemetadata.Reader
	// http makes the requests to the core. Nil is the default client of runner.Client.
	http *http.Client
}

// serveRunner runs the one job of the token of the variables of host, with dir as the
// directory of the runner.
func serveRunner(ctx context.Context, dir string, host runnerHost) error {
	client, err := runnerClient(dir, host)
	if err != nil {
		return err
	}
	return client.Serve(ctx)
}

// runnerClient returns the runner of the one job of the token of the variables of host.
func runnerClient(dir string, host runnerHost) (*runner.Client, error) {
	coreURL, token := host.getenv(dispatch.CoreURLEnv), host.getenv(dispatch.TokenEnv)
	if dir == "" || coreURL == "" || token == "" {
		return nil, fmt.Errorf("the runner needs --data, %s and %s: the control plane starts "+
			"the runner, a person does not", dispatch.CoreURLEnv, dispatch.TokenEnv)
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve the runner directory: %w", err)
	}
	r, err := runner.New(absolute)
	if err != nil {
		return nil, err
	}
	// A stop of the runner (SIGTERM from ECS, Cloud Run or the local launcher) ends ctx. The
	// program of the job then gets an interrupt and the grace that fits in the time that the
	// launcher gives the runner.
	r.StopGrace = runner.TaskStopGrace
	client := &runner.Client{CoreURL: coreURL, Token: token, Runner: r, HTTP: host.http}
	if execution := host.getenv(cloudRunExecutionEnv); execution != "" {
		onCloudRun(client, r, host.metadata, execution)
	}
	return client, nil
}

// onCloudRun makes the runner of a Cloud Run execution prove which runner it is, and fits
// its grace in the 10 seconds that Cloud Run gives a task after SIGTERM. The core reaches the
// runner through a load balancer, so it cannot tell the runner by its address: the first
// fetch carries an ID token of the runner account, whose audience is the core URL exactly as
// the runner got it, and the name of the execution.
func onCloudRun(client *runner.Client, r *runner.Runner, metadata gcemetadata.Reader,
	execution string) {
	r.StopGrace = runner.CloudRunStopGrace
	audience := client.CoreURL
	client.Identity = func(ctx context.Context) (string, string, error) {
		idToken, err := metadata.Identity(ctx, audience)
		return idToken, execution, err
	}
}

// recordRefusal returns the function that records in the audit log a request of a runner
// that the dispatcher refused. The request had the token of a running job, so someone other
// than the runner of the job can have the token.
func recordRefusal(log *audit.Log) func(dispatch.Refusal) {
	return func(refusal dispatch.Refusal) {
		_, err := log.Append(audit.Event{Type: "runner.refused", Actor: "dispatcher",
			Env: refusal.Env, Layer: refusal.Layer,
			Summary: fmt.Sprintf("A request %s for the %s job from %s was refused: %s",
				refusal.Request, refusal.Kind, refusal.Remote, refusal.Reason),
			Data: map[string]any{"request": refusal.Request, "kind": refusal.Kind,
				"checkout": refusal.CheckoutID, "remote": refusal.Remote,
				"reason": refusal.Reason}})
		if err != nil {
			slog.Error("record a refused request of a runner", "request", refusal.Request,
				"error", err)
		}
	}
}

// fargateStartGrace is how long a runner task on Fargate has from its launch to its first
// request.
const fargateStartGrace = 5 * time.Minute

// gcpNoRunner is why the core on Google Cloud starts no runner: the runners are Cloud Run
// jobs, which slice 6 of #388 builds. Each step that needs a runner fails with it.
const gcpNoRunner = "Google Cloud has no runner yet: slice 6 of #388"

// noLauncher is the launcher of a cloud that has none yet, and of AWS without the setting
// of the runners.
type noLauncher struct{ cloud string }

func (n noLauncher) Launch(context.Context, string, jobspec.Spec) error {
	if n.cloud == "gcp" {
		return errors.New(gcpNoRunner)
	}
	return errors.New("the control plane cannot start a runner on " + n.cloud + " yet")
}

// newDispatcher returns the dispatcher of the jobs. On the local target each runner is a
// process on this machine. On AWS each runner is a task on Fargate.
func newDispatcher(ctx context.Context, o options) (*dispatch.Dispatcher, error) {
	switch o.cloud {
	case "local":
		binary, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("find the clanker program to start runners: %w", err)
		}
		return dispatch.New(launch.Local{Binary: binary, Dir: o.dataDir,
			CoreURL: "http://" + o.addr}), nil
	case "aws":
		fargate, err := awsLauncher(ctx, o, awsClients{ecs: o.aws.ecs, metadata: o.aws.metadata})
		if err != nil {
			return nil, err
		}
		if fargate != nil {
			d := dispatch.New(fargate)
			// A task must get a machine and pull the runner image before its first request.
			d.StartGrace = fargateStartGrace
			return d, nil
		}
	}
	return dispatch.New(noLauncher{cloud: o.cloud}), nil
}
