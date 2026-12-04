package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
)

// The messages of the lines that the core on Google Cloud writes to the serial console of
// its instance. scripts/verify/gcp-core-boot-check.sh waits for them.
const (
	gcpStartedLine    = "the core started"
	gcpMetadataLine   = "the metadata server answers"
	gcpNoMetadataLine = "the metadata server does not answer"
	gcpDNSLine        = "DNS answers"
	gcpNoDNSLine      = "DNS does not answer"
	gcpStandbyLine    = "the control plane stands by"
	gcpSettingsLine   = "settings read from Secret Manager"
	gcpNoSettingsLine = "the core cannot read its settings"
)

// gcpReadingReason is what /healthz says while the core reads its instance and its settings.
const gcpReadingReason = "the core is reading its instance and its settings"

// gcpEnvAttribute is the attribute of the instance that names the environment of the core.
// The disk image is the same for each installation, so the home stack sets it on the
// instance. --env replaces it.
const gcpEnvAttribute = "clanker-env"

// errGCPPartsMissing ends a start of the core on Google Cloud whose settings were read: the
// parts that are specific to a cloud are not built for Google Cloud yet. Slice numbers are
// those of issue #388.
var errGCPPartsMissing = errors.New("the core on Google Cloud cannot start yet, and its " +
	"settings were read: it has no model client (Claude on Vertex AI, slice 5), no runner " +
	"launcher (Cloud Run jobs, slice 6) and no state backend (Cloud Storage, slice 6)")

// gceNames are the names that the check of DNS resolves: the metadata server, which the DNS
// of Compute Engine answers itself, and a name of the Google APIs, which it forwards.
var gceNames = []string{"metadata.google.internal", "www.googleapis.com"}

// gcpStandby is the core on Google Cloud: it reads its instance and its settings and reports
// what it finds. When a read fails it stands by with the reason on /healthz, while /livez
// answers 200, so that the console of the instance shows the reason. When the settings are
// read, it stops with the parts that Google Cloud lacks (errGCPPartsMissing).
type gcpStandby struct {
	// metadata reads the metadata server of the instance.
	metadata gcemetadata.Reader
	// secretsURL is the address of a stand-in for Secret Manager, or "" for Google.
	secretsURL string
	lookup     func(ctx context.Context, host string) ([]string, error)
	// tryFor is how long a check tries again, every tryEvery: the network of a new instance
	// can come up after the core starts.
	tryFor, tryEvery time.Duration
	// settingsFor limits the read of the settings.
	settingsFor time.Duration
	// every is the period of the standby line. Each one is a step of the gate, so /livez
	// keeps answering 200.
	every time.Duration
}

// newGCPStandby returns the core of an instance of Compute Engine.
func newGCPStandby() gcpStandby {
	return gcpStandby{metadata: gcemetadata.New(), lookup: net.DefaultResolver.LookupHost,
		tryFor: 30 * time.Second, tryEvery: 2 * time.Second, settingsFor: 30 * time.Second,
		every: time.Minute}
}

// run logs the start, serves /livez and /healthz on o.addr, checks the metadata server and
// DNS, reads the settings and stands by until ctx ends. A failed check is a line in the log
// and a part of the reason, not an end: the console then shows it.
func (s gcpStandby) run(ctx context.Context, o options) error {
	if o.instanceSettings {
		return errors.New("--instance-settings reads the user data of an EC2 instance: it " +
			"needs --cloud aws, not gcp")
	}
	slog.Info(gcpStartedLine, "version", version, "cloud", o.cloud)
	gate := newStartGate()
	gate.wait(gcpReadingReason)
	front, err := listen(o.addr, gate)
	if err != nil {
		return err
	}
	defer front.stop()
	var reasons []string
	instance, err := s.readInstance(ctx)
	if err != nil {
		slog.Error(gcpNoMetadataLine, "url", s.metadata.URL, "error", err)
		reasons = append(reasons, gcpNoMetadataLine)
	}
	gate.wait(gcpReadingReason)
	if err := s.resolve(ctx); err != nil {
		slog.Error(gcpNoDNSLine, "error", err)
		reasons = append(reasons, gcpNoDNSLine)
	}
	if slices.Contains(reasons, gcpNoMetadataLine) {
		return s.standBy(ctx, front, gate, strings.Join(reasons, "; "))
	}
	gate.wait(gcpReadingReason)
	return s.startWithSettings(ctx, o, instance, front, gate, reasons)
}

// standBy answers each request with the reason, and logs it every period, until ctx ends or
// the server fails.
func (s gcpStandby) standBy(ctx context.Context, front *httpFront, gate *startGate,
	reason string) error {
	ticker := time.NewTicker(s.every)
	defer ticker.Stop()
	for {
		gate.wait(reason)
		slog.Warn(gcpStandbyLine, "cloud", "gcp", "reason", reason, "addr", front.addr)
		select {
		case <-ctx.Done():
			return nil
		case err := <-front.served:
			return fmt.Errorf("control plane on %s: %w", front.addr, err)
		case <-ticker.C:
		}
	}
}

// readInstance reads the project, the zone, the name, the machine type and the ID of the
// instance from the metadata server and logs them.
func (s gcpStandby) readInstance(ctx context.Context) (gcemetadata.Instance, error) {
	var instance gcemetadata.Instance
	err := s.retry(ctx, func(ctx context.Context) error {
		var err error
		instance, err = s.metadata.Instance(ctx)
		return err
	})
	if err != nil {
		return gcemetadata.Instance{}, err
	}
	values := map[string]string{}
	for _, key := range []string{"instance/machine-type", "instance/id"} {
		err := s.retry(ctx, func(ctx context.Context) error {
			var err error
			values[key], err = s.metadata.Get(ctx, key)
			return err
		})
		if err != nil {
			return gcemetadata.Instance{}, err
		}
	}
	// The machine type is a path such as projects/123/machineTypes/c4a-standard-1.
	slog.Info(gcpMetadataLine, "project", instance.Project, "zone", instance.Zone,
		"instance", instance.Name, "machine_type", path.Base(values["instance/machine-type"]),
		"instance_id", values["instance/id"])
	return instance, nil
}

// resolve resolves each name of gceNames and logs the addresses.
func (s gcpStandby) resolve(ctx context.Context) error {
	answers := []any{}
	for _, name := range gceNames {
		var addresses []string
		err := s.retry(ctx, func(ctx context.Context) error {
			var err error
			addresses, err = s.lookup(ctx, name)
			return err
		})
		if err != nil {
			return fmt.Errorf("resolve %s: %w", name, err)
		}
		answers = append(answers, name, strings.Join(addresses, ","))
	}
	slog.Info(gcpDNSLine, answers...)
	return nil
}

// retry calls check until it succeeds, for up to tryFor, every tryEvery. It returns the last
// error that the end of tryFor did not cause, so that the log says why the check failed.
func (s gcpStandby) retry(ctx context.Context, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, s.tryFor)
	defer cancel()
	var last error
	for {
		err := check(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() == nil || last == nil {
			last = err
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(s.tryEvery):
		}
	}
}
