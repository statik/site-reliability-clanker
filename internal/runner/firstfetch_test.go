package runner

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// shortWaits shortens the waits between the attempts of the first fetch and its time for one
// test.
func shortWaits(t *testing.T, total time.Duration) {
	t.Helper()
	wait, all := firstFetchWait, firstFetchTime
	firstFetchWait, firstFetchTime = total/400, total
	t.Cleanup(func() { firstFetchWait, firstFetchTime = wait, all })
}

func TestTheFirstFetchAsksAgainWhileTheCoreCannotCheckTheRunner(t *testing.T) {
	shortWaits(t, 2*time.Second)
	core := &fakeCore{t: t, refuse: http.StatusServiceUnavailable, refusals: 2}
	requests, printed, err := serveWithCore(t, core, identityOfTheRunner)
	if err != nil {
		t.Fatalf("the runner did not get its job after two answers 503: %v", err)
	}
	fetches := 0
	for _, seen := range requests {
		if seen.request != "GET /runner/v1/job" {
			if seen.identity != "" || seen.execution != "" {
				t.Errorf("%s carried the proof of the runner, which only a first fetch carries",
					seen.request)
			}
			continue
		}
		fetches++
		if seen.identity != testIDToken || seen.execution != testExecution ||
			seen.runnerKey != "" {
			t.Errorf("fetch %d carried the execution %q, the runner key %q and an ID token: "+
				"%t, want the proof alone", fetches, seen.execution, seen.runnerKey,
				seen.identity == testIDToken)
		}
	}
	if fetches != 3 {
		t.Errorf("the runner fetched its job %d times, want 3", fetches)
	}
	if !strings.Contains(printed, "the core cannot give the job now, so the runner asks again") {
		t.Error("the log of the runner does not say that it asks again")
	}
	checkNoIDToken(t, err, requests, printed)
}

func TestTheFirstFetchStopsAskingWhenItsTimeIsOver(t *testing.T) {
	shortWaits(t, 400*time.Millisecond)
	core := &fakeCore{t: t, refuse: http.StatusServiceUnavailable}
	start := time.Now()
	requests, printed, err := serveWithCore(t, core, identityOfTheRunner)
	if err == nil || !strings.Contains(err.Error(), "the core answered 503") ||
		!strings.Contains(err.Error(), "The runner asked ") {
		t.Fatalf("error = %v, want the last answer 503 and the number of attempts", err)
	}
	if took := time.Since(start); took > firstFetchTime+time.Second {
		t.Errorf("the first fetch took %s, more than its time of %s", took, firstFetchTime)
	}
	if len(requests) < 3 {
		t.Errorf("the runner sent %d requests in its time, want several fetches", len(requests))
	}
	checkNoIDToken(t, err, requests, printed)
}

// The real waits: 2, 4, 8, 16, 32, 32 and 32 seconds, of which the last would start the
// eighth attempt after the two minutes.
func TestTheFirstFetchAsksSevenTimesInItsTwoMinutes(t *testing.T) {
	if firstFetchTime != 2*time.Minute || firstFetchWait != 2*time.Second {
		t.Fatalf("the first fetch has %s and a first wait of %s, want 2m and 2s",
			firstFetchTime, firstFetchWait)
	}
	starts, at, wait := []time.Duration{0}, time.Duration(0), firstFetchWait
	for at+wait < firstFetchTime {
		at += wait
		starts = append(starts, at)
		wait = min(wait*2, 16*firstFetchWait)
	}
	if len(starts) != 7 || starts[6] != 94*time.Second {
		t.Errorf("the attempts start at %v, want 7 by 1m34s", starts)
	}
}

func TestAnotherRefusalOfTheFirstFetchIsNotAskedAgain(t *testing.T) {
	shortWaits(t, 2*time.Second)
	for _, status := range []int{http.StatusForbidden, http.StatusConflict,
		http.StatusInternalServerError, http.StatusBadGateway} {
		core := &fakeCore{t: t, refuse: status}
		requests, _, err := serveWithCore(t, core, identityOfTheRunner)
		if err == nil || len(requests) != 1 {
			t.Errorf("status %d: the runner sent %d requests and ended with %v, want one "+
				"fetch and an error", status, len(requests), err)
		}
	}
}

// refusingDialer refuses the first connections, as the network of a new Cloud Run task does
// before Direct VPC egress connects, and then dials the address. With hang it then waits
// for the end of the attempt instead, as a dial that gets no answer does.
type refusingDialer struct {
	refusals atomic.Int32
	dials    atomic.Int32
	hang     bool
}

func (d *refusingDialer) client() *http.Client {
	var dialer net.Dialer
	transport := &http.Transport{DialContext: func(ctx context.Context, network,
		address string) (net.Conn, error) {
		d.dials.Add(1)
		if d.refusals.Add(-1) >= 0 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		if d.hang {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return dialer.DialContext(ctx, network, address)
	}}
	return &http.Client{Transport: transport, Timeout: time.Minute}
}

func TestTheFirstFetchAsksAgainWhileTheNetworkDoesNotConnect(t *testing.T) {
	shortWaits(t, 2*time.Second)
	core := &fakeCore{t: t}
	core.checkout = archive(t, entry{name: "jobs/env.sh", body: "#!/bin/bash\nenv\n",
		mode: 0o755})
	server := httptest.NewServer(core)
	defer server.Close()
	dialer := &refusingDialer{}
	dialer.refusals.Store(3)
	printed, err := serveAt(t, server.URL, dialer.client(), identityOfTheRunner)
	if err != nil {
		t.Fatalf("the runner did not get its job after three refused connections: %v", err)
	}
	requests := core.requests()
	if len(requests) == 0 || requests[0].request != "GET /runner/v1/job" ||
		requests[0].identity != testIDToken {
		t.Fatalf("the core saw %d requests, want the first fetch with the proof first",
			len(requests))
	}
	if dials := dialer.dials.Load(); dials < 4 {
		t.Errorf("the runner dialed %d times, want 3 refusals and a connection", dials)
	}
	if !strings.Contains(printed, "the runner does not reach the core now, so it asks again") {
		t.Error("the log of the runner does not say that it asks again")
	}
	checkNoIDToken(t, err, requests, printed)
}

func TestTheFirstFetchStopsAskingWhenTheNetworkNeverConnects(t *testing.T) {
	shortWaits(t, 400*time.Millisecond)
	dialer := &refusingDialer{}
	dialer.refusals.Store(1 << 20)
	start := time.Now()
	_, err := serveAt(t, "http://core.example.test", dialer.client(), identityOfTheRunner)
	if err == nil || !errors.Is(err, syscall.ECONNREFUSED) ||
		!strings.Contains(err.Error(), "The runner asked ") {
		t.Fatalf("error = %v, want the refused connection and the number of attempts", err)
	}
	if took := time.Since(start); took > firstFetchTime+time.Second {
		t.Errorf("the first fetch took %s, more than its time of %s", took, firstFetchTime)
	}
	if dials := dialer.dials.Load(); dials < 3 {
		t.Errorf("the runner dialed %d times in its time, want several attempts", dials)
	}
}

// When the end of its time stops an attempt that waits for a connection, the error names the
// refused connection of the attempt before it, not the end of the time.
func TestTheFirstFetchNamesTheLastRefusalWhenItsTimeStopsAnAttempt(t *testing.T) {
	shortWaits(t, 400*time.Millisecond)
	dialer := &refusingDialer{hang: true}
	dialer.refusals.Store(2)
	_, err := serveAt(t, "http://core.example.test", dialer.client(), identityOfTheRunner)
	if err == nil || !errors.Is(err, syscall.ECONNREFUSED) ||
		!strings.Contains(err.Error(), "The runner asked 3 times") {
		t.Fatalf("error = %v, want the refused connection after 3 attempts", err)
	}
}

// A certificate that the runner does not trust is the same after a wait: the runner asks
// once.
func TestTheFirstFetchDoesNotAskAgainAfterACertificateThatItDoesNotTrust(t *testing.T) {
	shortWaits(t, 2*time.Second)
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(&fakeCore{t: t})
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()
	printed, err := serveAt(t, server.URL, &http.Client{Timeout: time.Minute},
		identityOfTheRunner)
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("error = %v, want the certificate that the runner does not trust", err)
	}
	if count := connections.Load(); count != 1 || strings.Contains(printed, "asks again") {
		t.Errorf("the runner connected %d times, want once", count)
	}
}
