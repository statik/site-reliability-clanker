package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var errStart = errors.New("read the settings: no credentials")

const startFailureOutput = "clanker: read the settings: no credentials\n" +
	"clanker: the control plane waits 2m0s before it stops, so that the console keeps " +
	"this error\n"

func TestAFailedStartPrintsTheErrorBeforeItWaitsTheDelay(t *testing.T) {
	var out bytes.Buffer
	var waited time.Duration
	after := func(delay time.Duration) <-chan time.Time {
		waited = delay
		if out.String() != startFailureOutput {
			t.Errorf("output when the wait starts:\n%s\nwant:\n%s", out.String(),
				startFailureOutput)
		}
		fired := make(chan time.Time, 1)
		fired <- time.Time{}
		return fired
	}
	err := holdError(context.Background(), &out, 2*time.Minute, errStart, after)
	if waited != 2*time.Minute {
		t.Errorf("waited %s, want 2m0s", waited)
	}
	if !errors.Is(err, errStart) || !errors.As(err, new(printedError)) {
		t.Errorf("error %#v, want the error of the start, marked as printed", err)
	}
	if out.String() != startFailureOutput {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), startFailureOutput)
	}
}

func TestASignalEndsTheWaitOfAFailedStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := make(chan struct{})
	after := func(time.Duration) <-chan time.Time {
		close(waiting)
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- holdError(ctx, &bytes.Buffer{}, time.Hour, errStart, after) }()
	<-waiting
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errStart) || !errors.As(err, new(printedError)) {
			t.Errorf("error %#v, want the error of the start, marked as printed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait went on after the signal")
	}
}

func TestAStartThatDoesNotFailOrHasNoDelayNeverWaits(t *testing.T) {
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name  string
		ctx   context.Context
		delay time.Duration
		err   error
	}{
		{"successful start", context.Background(), 2 * time.Minute, nil},
		{"no delay", context.Background(), 0, errStart},
		{"negative delay", context.Background(), -time.Second, errStart},
		{"signal during the start", stopped, 2 * time.Minute, errStart},
	}
	for _, c := range cases {
		var out bytes.Buffer
		after := func(time.Duration) <-chan time.Time {
			t.Errorf("%s: the control plane waits", c.name)
			fired := make(chan time.Time, 1)
			fired <- time.Time{}
			return fired
		}
		err := holdError(c.ctx, &out, c.delay, c.err, after)
		if err != c.err {
			t.Errorf("%s: error %#v, want %#v as it is, for main to print", c.name, err, c.err)
		}
		if out.Len() != 0 {
			t.Errorf("%s: printed %q, want nothing", c.name, out.String())
		}
	}
}

func TestUpKeepsTheExitDelayWhenItsFilesAreMissing(t *testing.T) {
	data := t.TempDir()
	o, err := parse("up", []string{"--source", "../..", "--data", data})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if o.exitDelay != 0 {
		t.Errorf("default exit delay %s, want 0", o.exitDelay)
	}
	o, err = parse("up", []string{"--cloud", "aws", "--data", data, "--exit-delay=2m"})
	if err == nil || !strings.Contains(err.Error(), "remove --data") {
		t.Fatalf("parse error %v, want the one of --data", err)
	}
	if o.exitDelay != 2*time.Minute {
		t.Errorf("exit delay after the error %s, want 2m0s", o.exitDelay)
	}
}
