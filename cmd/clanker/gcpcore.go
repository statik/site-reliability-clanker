package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strings"
	"time"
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
)

// gcpStandbyReason is why the core on Google Cloud stands by: it does not read the settings
// of an installation there yet.
const gcpStandbyReason = "the core reads no settings on Google Cloud yet"

// gceMetadataURL is the metadata server of Compute Engine at its address, so that a look
// at it does not need DNS.
const gceMetadataURL = "http://169.254.169.254/computeMetadata/v1/"

// gceNames are the names that the check of DNS resolves: the metadata server, which the DNS
// of Compute Engine answers itself, and a name of the Google APIs, which it forwards.
var gceNames = []string{"metadata.google.internal", "www.googleapis.com"}

// gcpStandby is the core on Google Cloud until it reads settings there: it reports what it
// finds and stands by with the reason on /healthz, while /livez answers 200.
type gcpStandby struct {
	// metadataURL is the root of the metadata server, gceMetadataURL.
	metadataURL string
	client      *http.Client
	lookup      func(ctx context.Context, host string) ([]string, error)
	// tryFor is how long a check tries again, every tryEvery: the network of a new instance
	// can come up after the core starts.
	tryFor, tryEvery time.Duration
	// every is the period of the standby line. Each one is a step of the gate, so /livez
	// keeps answering 200.
	every time.Duration
}

// newGCPStandby returns the standby of a core on Compute Engine.
func newGCPStandby() gcpStandby {
	return gcpStandby{metadataURL: gceMetadataURL,
		client: &http.Client{Timeout: 5 * time.Second}, lookup: net.DefaultResolver.LookupHost,
		tryFor: 30 * time.Second, tryEvery: 2 * time.Second, every: time.Minute}
}

// run logs the start, serves /livez and /healthz on o.addr, checks the metadata server and
// DNS and stands by until ctx ends. A failed check is a line in the log and a part of the
// reason, not an end: the console then shows it.
func (s gcpStandby) run(ctx context.Context, o options) error {
	if o.instanceSettings {
		return errors.New("--instance-settings reads the user data of an EC2 instance: it " +
			"needs --cloud aws, not gcp")
	}
	slog.Info(gcpStartedLine, "version", version, "cloud", o.cloud)
	gate := newStartGate()
	gate.wait(gcpStandbyReason)
	front, err := listen(o.addr, gate)
	if err != nil {
		return err
	}
	defer front.stop()
	reasons := []string{gcpStandbyReason}
	if err := s.readInstance(ctx); err != nil {
		slog.Error(gcpNoMetadataLine, "url", s.metadataURL, "error", err)
		reasons = append(reasons, gcpNoMetadataLine)
	}
	gate.wait(gcpStandbyReason)
	if err := s.resolve(ctx); err != nil {
		slog.Error(gcpNoDNSLine, "error", err)
		reasons = append(reasons, gcpNoDNSLine)
	}
	return s.standBy(ctx, front, gate, strings.Join(reasons, "; "))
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

// readInstance reads the project, the zone, the machine type and the ID of the instance
// from the metadata server and logs them.
func (s gcpStandby) readInstance(ctx context.Context) error {
	values := map[string]string{}
	for _, key := range []string{"project/project-id", "instance/zone",
		"instance/machine-type", "instance/id"} {
		err := s.retry(ctx, func(ctx context.Context) error {
			value, err := s.metadata(ctx, key)
			values[key] = value
			return err
		})
		if err != nil {
			return err
		}
	}
	// The zone and the machine type are paths such as projects/123/zones/us-central1-a.
	slog.Info(gcpMetadataLine, "project", values["project/project-id"],
		"zone", path.Base(values["instance/zone"]),
		"machine_type", path.Base(values["instance/machine-type"]),
		"instance_id", values["instance/id"])
	return nil
}

// metadata reads one value from the metadata server. The server answers only a request with
// the header Metadata-Flavor, and names itself with the same header.
func (s gcpStandby) metadata(ctx context.Context, key string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.metadataURL+key, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Metadata-Flavor", "Google")
	response, err := s.client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", key, err)
	}
	if response.StatusCode != http.StatusOK ||
		response.Header.Get("Metadata-Flavor") != "Google" {
		return "", fmt.Errorf("%s answered %s without the header Metadata-Flavor: Google: "+
			"this is not the metadata server of Compute Engine", key, response.Status)
	}
	return strings.TrimSpace(string(body)), nil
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
