package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// syncBuffer is a log that the standby writes from its goroutine while the test reads it.
type syncBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

// captureLog sends the log of the test to a buffer in the text form of the core.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	log := &syncBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return log
}

// instanceValues are what the metadata server of the tests knows about the instance.
func instanceValues() map[string]string {
	return map[string]string{
		"project/project-id":    "fixture-project",
		"instance/zone":         "projects/123/zones/us-central1-a",
		"instance/name":         "clanker-core",
		"instance/machine-type": "projects/123/machineTypes/c4a-standard-1",
		"instance/id":           "4567",
	}
}

// metadataServer stands in for the metadata server of Compute Engine, for an instance that
// has a service account and no attribute clanker-env.
func metadataServer(t *testing.T) string {
	t.Helper()
	return gcptest.StartMetadata(t, &gcptest.Metadata{Token: "instance-token",
		Values: instanceValues()})
}

func answeringDNS(_ context.Context, host string) ([]string, error) {
	if host == "metadata.google.internal" {
		return []string{"169.254.169.254"}, nil
	}
	return []string{"142.250.0.95"}, nil
}

func testStandby(metadataURL string,
	lookup func(context.Context, string) ([]string, error)) gcpStandby {
	return gcpStandby{metadata: gcemetadata.Reader{URL: metadataURL,
		Client: &http.Client{Timeout: time.Second}, Attempts: 1, Wait: time.Millisecond},
		lookup: lookup, tryFor: 500 * time.Millisecond, tryEvery: 10 * time.Millisecond,
		settingsFor: 5 * time.Second, every: 20 * time.Millisecond}
}

var addrPattern = regexp.MustCompile(`addr=(127\.0\.0\.1:\d+)`)

// startStandby runs the standby until the test ends, and returns the address that it serves
// once it stands by.
func startStandby(t *testing.T, standby gcpStandby, log *syncBuffer) (string, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- standby.run(ctx, options{cloud: "gcp", addr: "127.0.0.1:0", env: "local"}) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if match := addrPattern.FindStringSubmatch(log.String()); match != nil {
			return match[1], done
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the core did not stand by:\n%s", log)
	return "", done
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, strings.TrimSpace(string(body))
}

// On Compute Engine the core logs that it started, what the metadata server and DNS answer,
// and stands by: /livez answers 200 and /healthz names the reason.
func TestTheCoreOnGoogleCloudReportsWhatItFindsAndStandsBy(t *testing.T) {
	log := captureLog(t)
	addr, _ := startStandby(t, testStandby(metadataServer(t), answeringDNS), log)
	for _, want := range []string{
		`msg="the core started" version=dev cloud=gcp`,
		`msg="the metadata server answers" project=fixture-project zone=us-central1-a ` +
			`instance=clanker-core machine_type=c4a-standard-1 instance_id=4567`,
		`msg="DNS answers" metadata.google.internal=169.254.169.254 ` +
			`www.googleapis.com=142.250.0.95`,
		`level=WARN msg="the control plane stands by" cloud=gcp ` +
			`reason="the core does not know its environment: set the attribute clanker-env ` +
			`of the instance, or start the core with --env"`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
	if status, body := get(t, "http://"+addr+"/livez"); status != http.StatusOK {
		t.Errorf("/livez = %d %q", status, body)
	}
	status, body := get(t, "http://"+addr+"/healthz")
	if status != http.StatusServiceUnavailable || !strings.HasPrefix(body, "the core does not know its environment") {
		t.Errorf("/healthz = %d %q", status, body)
	}
	// The standby line comes again each period: each one is a step of the gate of /livez.
	waitForLines(t, log, gcpStandbyLine, 3)
}

// waitForLines waits up to 5 seconds until the log has count lines with text.
func waitForLines(t *testing.T, log *syncBuffer, text string, count int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(log.String(), text) < count && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Count(log.String(), text); got < count {
		t.Errorf("the log has %d lines with %q, want %d:\n%s", got, text, count, log)
	}
}

// A check that fails is a line and a part of the reason: the core stays up, so that the
// console shows the failure.
func TestTheCoreOnGoogleCloudStandsByWhenTheMetadataServerAndDNSDoNotAnswer(t *testing.T) {
	log := captureLog(t)
	notMetadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		_ *http.Request) {
		_, _ = io.WriteString(w, "a web page")
	}))
	t.Cleanup(notMetadata.Close)
	noDNS := func(context.Context, string) ([]string, error) {
		return nil, errors.New("no such host")
	}
	addr, _ := startStandby(t, testStandby(notMetadata.URL+"/", noDNS), log)
	for _, want := range []string{
		`level=ERROR msg="the metadata server does not answer"`,
		"without the header Metadata-Flavor: Google",
		`level=ERROR msg="DNS does not answer" error="resolve metadata.google.internal: ` +
			`no such host"`,
		`reason="the metadata server does not answer; DNS does not answer"`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
	if status, _ := get(t, "http://"+addr+"/livez"); status != http.StatusOK {
		t.Errorf("/livez = %d", status)
	}
}

// The DNS of a new instance can answer after the core starts: the check tries again.
func TestTheCoreOnGoogleCloudTriesDNSAgain(t *testing.T) {
	log := captureLog(t)
	var mu sync.Mutex
	failures := 2
	lateDNS := func(ctx context.Context, host string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if failures > 0 {
			failures--
			return nil, errors.New("network is unreachable")
		}
		return answeringDNS(ctx, host)
	}
	startStandby(t, testStandby(metadataServer(t), lateDNS), log)
	if !strings.Contains(log.String(), `msg="DNS answers"`) ||
		strings.Contains(log.String(), gcpNoDNSLine) {
		t.Errorf("the check did not try again:\n%s", log)
	}
}

func TestTheCoreOnGoogleCloudRefusesTheSettingsOfEC2(t *testing.T) {
	err := testStandby("", answeringDNS).run(context.Background(),
		options{cloud: "gcp", instanceSettings: true})
	if err == nil || !strings.Contains(err.Error(), "needs --cloud aws, not gcp") {
		t.Fatalf("error = %v", err)
	}
}

// The check of the boot on Compute Engine waits for the lines of the core: it must name each
// of them as the core writes it.
func TestTheBootCheckWaitsForTheLinesOfTheCore(t *testing.T) {
	script, err := os.ReadFile("../../scripts/verify/gcp-core-boot-check.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{gcpStartedLine, gcpMetadataLine, gcpNoMetadataLine,
		gcpDNSLine, gcpNoDNSLine, gcpStandbyLine} {
		if !strings.Contains(string(script), `msg="`+line+`"`) {
			t.Errorf("the script does not look for msg=%q", line)
		}
	}
}
