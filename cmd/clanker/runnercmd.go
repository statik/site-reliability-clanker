package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/launch"
	"github.com/statik/site-reliability-clanker/internal/runner"
)

// runRunner is the runner process: it runs the one job of its token and ends. The control
// plane starts it. A person does not.
func runRunner(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("clanker runner", flag.ContinueOnError)
	dir := fs.String("data", "", "directory of the runner: state, checkouts and provider cache")
	if err := fs.Parse(args); err != nil {
		return err
	}
	coreURL, token := os.Getenv(dispatch.CoreURLEnv), os.Getenv(dispatch.TokenEnv)
	if *dir == "" || coreURL == "" || token == "" {
		return fmt.Errorf("the runner needs --data, %s and %s: the control plane starts the "+
			"runner, a person does not", dispatch.CoreURLEnv, dispatch.TokenEnv)
	}
	absolute, err := filepath.Abs(*dir)
	if err != nil {
		return fmt.Errorf("resolve the runner directory: %w", err)
	}
	r, err := runner.New(absolute)
	if err != nil {
		return err
	}
	// A stop of the runner (SIGTERM from ECS or from the local launcher) ends ctx. The
	// program of the job then gets an interrupt and the grace that fits in the time that the
	// launcher gives the runner.
	r.StopGrace = runner.TaskStopGrace
	client := &runner.Client{CoreURL: coreURL, Token: token, Runner: r}
	return client.Serve(ctx)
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
