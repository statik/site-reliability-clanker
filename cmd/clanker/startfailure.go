package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup"
	"github.com/statik/site-reliability-clanker/internal/tcprelay"
)

// runUp runs `clanker up`. A start that fails waits --exit-delay before it stops.
func runUp(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	o, err := parse("up", args)
	if err == nil {
		err = startUp(ctx, o)
	}
	return holdError(ctx, os.Stderr, o.exitDelay, err, time.After)
}

// gcpCore is the core on Compute Engine. A test replaces it.
var gcpCore = newGCPStandby

// startUp reads the settings of the control plane and starts it, with the relay port of the
// tunnel of the desktop app when its settings are set. The core on Google Cloud reads those
// settings from Secret Manager, so it starts the relay itself.
func startUp(ctx context.Context, o options) error {
	if err := loadEnvFiles(o); err != nil {
		return err
	}
	if o.cloud == "gcp" {
		return gcpCore().run(ctx, o)
	}
	stopRelay, err := startRelay(ctx, os.Getenv)
	if err != nil {
		return err
	}
	defer stopRelay()
	return startCloud(ctx, o)
}

// startRelay starts the relay port (internal/tcprelay) when both of its settings are set.
// With one of them only, it logs which one is missing and leaves the relay off.
func startRelay(ctx context.Context, getenv func(string) string) (stop func(), err error) {
	relay, err := tcprelay.FromEnv(getenv)
	if errors.Is(err, tcprelay.ErrIncomplete) {
		slog.Warn("the relay of the tunnel is off", "reason", err.Error())
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	if relay == nil {
		return func() {}, nil
	}
	return relay.Start(ctx)
}

// startCloud starts the core on the cloud of o.
func startCloud(ctx context.Context, o options) error {
	if o.cloud == "local" {
		if err := preflight(o, setup.TargetLocal); err != nil {
			return err
		}
	}
	var err error
	if o.aws, err = chooseAWSAPIs(o.fakeAWS, os.Getenv); err != nil {
		return err
	}
	if err := readInstanceSettings(ctx, &o); err != nil {
		return err
	}
	if err := loadParameters(ctx, o, o.aws.parameters); err != nil {
		return err
	}
	return up(ctx, o)
}

// printedError is an error that the command printed already, so main does not print it.
type printedError struct{ err error }

func (e printedError) Error() string { return e.err.Error() }

func (e printedError) Unwrap() error { return e.err }

// holdError prints the error of a failed start at once, then waits for delay, or until ctx
// ends, before the control plane stops. Nanos powers the instance of the core off when the
// program ends, and EC2 shows an empty console for a stopped instance: the wait keeps the
// error on the console. It returns err as it is when there is no error, no delay, or when
// ctx ended already, such as on a SIGTERM during the start; otherwise it returns err marked
// as printed. after is time.After, except in a test.
func holdError(ctx context.Context, out io.Writer, delay time.Duration, err error,
	after func(time.Duration) <-chan time.Time) error {
	if err == nil || delay <= 0 || ctx.Err() != nil {
		return err
	}
	fmt.Fprintln(out, "clanker:", err)
	// The watch of the core in internal/setup/corewatch.go stops the install at this line.
	fmt.Fprintf(out, "clanker: the control plane waits %s before it stops, so that the "+
		"console keeps this error\n", delay)
	select {
	case <-after(delay):
	case <-ctx.Done():
	}
	return printedError{err: err}
}
