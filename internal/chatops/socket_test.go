package chatops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// socketRig is a Slack app on its own fake Slack, with short times. Its clicks come from a
// person with no link: the work of a click is the private answer with a link address.
type socketRig struct {
	t       *testing.T
	adapter *Slack
	server  *slacktest.Server
	base    string
	// done is closed when Run returns.
	done chan struct{}
	halt func()
}

// newSocketRig returns the rig with its Socket Mode connection not started. tune changes
// the times of the connection.
func newSocketRig(t *testing.T, tune func(*socket)) *socketRig {
	t.Helper()
	db := storetest.Open(t)
	service := New(db, nil, audit.New(db, fixedClock{}), "https://clanker.example")
	adapter, server, base := newSlackApp(t, service)
	if tune != nil {
		tune(adapter.socket)
	}
	return &socketRig{t: t, adapter: adapter, server: server, base: base,
		done: make(chan struct{})}
}

// start runs the Socket Mode connection until the test ends.
func (r *socketRig) start() *socketRig {
	r.halt = runLoop(r.t, func(ctx context.Context) {
		defer close(r.done)
		r.adapter.Run(ctx)
	})
	return r
}

func startSocketRig(t *testing.T, tune func(*socket)) *socketRig {
	t.Helper()
	return newSocketRig(t, tune).start()
}

// socket waits until the app has n sockets open, and returns the newest.
func (r *socketRig) socket(n int) *slacktest.Socket {
	r.t.Helper()
	if !waitFor(r.t, "the open sockets of the app", func() bool {
		return len(r.server.Sockets()) == n
	}) {
		r.t.FailNow()
	}
	return r.server.Newest()
}

// click sends a click of a person with no link on a socket and returns its envelope_id.
func (r *socketRig) click(on *slacktest.Socket) string {
	r.t.Helper()
	id, err := on.Send("interactive", slackPayload(r.base, "alice", slackApprove,
		"WI-0001 binding"))
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

// answered waits until the app made n private answers.
func (r *socketRig) answered(n int) {
	r.t.Helper()
	if !waitFor(r.t, "the private answers", func() bool {
		return len(r.server.Calls("response")) == n
	}) {
		r.t.FailNow()
	}
}

// stopped reports whether Run returned within 10 seconds.
func (r *socketRig) stopped() bool {
	select {
	case <-r.done:
		return true
	case <-time.After(10 * time.Second):
		return false
	}
}

func TestSocketModeAcksAnEnvelopeBeforeItsWork(t *testing.T) {
	r := startSocketRig(t, nil)
	id := r.click(r.socket(1))
	r.answered(1)
	ack, acked := r.server.Acked(id)
	answer := r.server.Calls("response")[0]
	if !acked || ack.Seq > answer.Seq {
		t.Errorf("the ack (%v, sequence %d) did not come before the work (sequence %d)", acked,
			ack.Seq, answer.Seq)
	}
	if text, _ := answer.Body["text"].(string); !strings.Contains(text, "Nothing was decided") {
		t.Errorf("the work of the click: %s", text)
	}
	if status := r.adapter.Status(); status.State != SocketConnected || status.Since.IsZero() {
		t.Errorf("the status of a connected app: %+v", status)
	}
}

func TestSocketModeDropsAnEnvelopeThatComesAgain(t *testing.T) {
	r := startSocketRig(t, nil)
	socket := r.socket(1)
	id := r.click(socket)
	r.answered(1)
	payload := slackPayload(r.base, "alice", slackApprove, "WI-0001 binding")
	for range 2 {
		if err := socket.SendID(id, "interactive", payload); err != nil {
			t.Fatal(err)
		}
	}
	r.click(socket)
	r.answered(2)
	// The stop waits for the work of every envelope that came.
	r.halt()
	if n := len(r.server.Calls("response")); n != 2 {
		t.Errorf("%d private answers, want 2: an envelope that came again did its work", n)
	}
	acks := 0
	for _, ack := range r.server.Acks() {
		if ack.EnvelopeID == id {
			acks++
		}
	}
	if acks != 3 {
		t.Errorf("the envelope that came three times got %d acks, want 3", acks)
	}
}

func TestTheSeenEnvelopeIDsAreBounded(t *testing.T) {
	seen := newSeenIDs(3)
	steps := []struct {
		id  string
		new bool
	}{
		{"a", true}, {"b", true}, {"c", true},
		// a came again.
		{"a", false},
		// d takes the place of the oldest ID, a, which is new again after it.
		{"d", true}, {"a", true},
		// c and d are within the limit.
		{"d", false}, {"c", false},
	}
	for i, step := range steps {
		if got := seen.first(step.id); got != step.new {
			t.Errorf("step %d: %s is new: %v, want %v", i, step.id, got, step.new)
		}
	}
	if len(seen.ids) != 3 {
		t.Errorf("%d IDs remembered, want 3", len(seen.ids))
	}
}

func TestSocketModeOpensTheNewConnectionBeforeTheOldOneCloses(t *testing.T) {
	for _, reason := range []string{"refresh_requested", "warning", "a reason that is new"} {
		t.Run(reason, func(t *testing.T) {
			r := startSocketRig(t, nil)
			old := r.socket(1)
			if err := old.Disconnect(reason); err != nil {
				t.Fatal(err)
			}
			fresh := r.socket(2)
			if fresh.Peers() != 2 {
				t.Errorf("the new socket said hello with %d open, want 2", fresh.Peers())
			}
			// An envelope on either socket is acked and does its work.
			r.click(old)
			r.click(fresh)
			r.answered(2)
			old.Close()
			r.click(r.socket(1))
			r.answered(3)
			if n := r.server.Opened(); n != 2 {
				t.Errorf("the app opened %d sockets, want 2", n)
			}
			status := r.adapter.Status()
			if status.State != SocketConnected || status.Reconnects != 0 || status.LastError != "" {
				t.Errorf("a refresh is no break: %+v", status)
			}
		})
	}
}

func TestSocketModeReadsAnOldConnectionForAShortTimeOnly(t *testing.T) {
	r := startSocketRig(t, func(k *socket) { k.grace = 100 * time.Millisecond })
	old := r.socket(1)
	if err := old.Disconnect("refresh_requested"); err != nil {
		t.Fatal(err)
	}
	r.socket(2)
	// Slack does not close the old socket. The app closes it after the grace.
	if !waitFor(t, "the end of the old socket", func() bool { return !old.Open() }) {
		t.FailNow()
	}
	if n := len(r.server.Sockets()); n != 1 || r.server.Opened() != 2 {
		t.Errorf("%d sockets open and %d opened, want 1 and 2", n, r.server.Opened())
	}
}

func TestSocketModeConnectsAgainAfterADrop(t *testing.T) {
	r := startSocketRig(t, nil)
	first := r.socket(1)
	// Slack fails for a while after the drop: the app goes on trying.
	r.server.Revoke("internal_error")
	first.Drop()
	if !waitFor(t, "three tries", func() bool {
		return len(r.server.Calls("apps.connections.open")) >= 3
	}) {
		t.FailNow()
	}
	status := r.adapter.Status()
	if status.State != SocketConnecting || !strings.Contains(status.LastError, "internal_error") {
		t.Errorf("the status while Slack fails: %+v", status)
	}
	r.server.Revoke("")
	r.click(r.socket(1))
	r.answered(1)
	status = r.adapter.Status()
	if status.State != SocketConnected || status.Reconnects != 1 || status.LastError == "" {
		t.Errorf("the status after the drop: %+v", status)
	}
}

// disconnected checks that the app stopped for good with an error that has want.
func (r *socketRig) disconnected(want string) {
	r.t.Helper()
	if !r.stopped() {
		r.t.Fatal("the app goes on after Slack refused it for good")
	}
	status := r.adapter.Status()
	if status.State != SocketDisconnected || !strings.Contains(status.LastError, want) ||
		strings.Contains(status.LastError, slackAppToken) {
		r.t.Errorf("the status: %+v, want disconnected with %q and no token", status, want)
	}
}

func TestSocketModeTriesAgainWhenTheAddressOfSlackFails(t *testing.T) {
	r := startSocketRig(t, nil)
	first := r.socket(1)
	cases := []struct{ address, want string }{
		// Nothing listens on port 1. The error of the dial must not show the ticket.
		{"ws://127.0.0.1:1/link/?ticket=ticket-of-one-use", "dial the Socket Mode address"},
		{"https://127.0.0.1:1/link/", "no WebSocket address"},
	}
	for i, tc := range cases {
		r.server.Answer(tc.address)
		if i == 0 {
			first.Drop()
		}
		if !waitFor(t, "a try with "+tc.address, func() bool {
			return strings.Contains(r.adapter.Status().LastError, tc.want)
		}) {
			t.FailNow()
		}
		if status := r.adapter.Status(); status.State != SocketConnecting ||
			strings.Contains(status.LastError, "ticket-of-one-use") {
			t.Errorf("the status with the address %s: %+v", tc.address, status)
		}
	}
	r.server.Answer("")
	r.click(r.socket(1))
	r.answered(1)
}

func TestSocketModeStopsWhenSlackRefusesTheToken(t *testing.T) {
	for _, code := range []string{"invalid_auth", "token_revoked", "account_inactive"} {
		t.Run(code, func(t *testing.T) {
			r := startSocketRig(t, nil)
			first := r.socket(1)
			r.server.Revoke(code)
			first.Drop()
			r.disconnected(code)
			if n := len(r.server.Calls("apps.connections.open")); n != 2 {
				t.Errorf("%d calls of apps.connections.open, want 2", n)
			}
		})
	}
}

func TestSocketModeStopsWhenSocketModeIsTurnedOff(t *testing.T) {
	r := startSocketRig(t, nil)
	if err := r.socket(1).Disconnect("link_disabled"); err != nil {
		t.Fatal(err)
	}
	r.disconnected("Turn Socket Mode on")
	if n := r.server.Opened(); n != 1 {
		t.Errorf("%d sockets opened, want 1", n)
	}
}

func TestSocketModeReplacesAConnectionThatAnswersNoPing(t *testing.T) {
	r := startSocketRig(t, func(k *socket) {
		k.ping = 50 * time.Millisecond
		k.pingWait = 100 * time.Millisecond
	})
	first := r.socket(1)
	if !waitFor(t, "two pings", func() bool { return first.Pings() >= 2 }) {
		t.FailNow()
	}
	first.Mute()
	if !waitFor(t, "a new socket", func() bool { return r.server.Opened() == 2 }) {
		t.FailNow()
	}
	r.click(r.socket(1))
	r.answered(1)
	if first.Open() {
		t.Error("the socket with no pong is still open")
	}
	if status := r.adapter.Status(); !strings.Contains(status.LastError, "answered no ping") ||
		status.Reconnects != 1 {
		t.Errorf("the status after a connection with no pong: %+v", status)
	}
}

func TestSocketModeWaitsForHello(t *testing.T) {
	r := newSocketRig(t, func(k *socket) { k.helloWait = 100 * time.Millisecond })
	r.server.Silent(true)
	r.start()
	if !waitFor(t, "two sockets with no hello", func() bool { return r.server.Opened() >= 2 }) {
		t.FailNow()
	}
	status := r.adapter.Status()
	if status.State != SocketConnecting || !strings.Contains(status.LastError, "no hello") {
		t.Errorf("the status with no hello: %+v", status)
	}
	r.server.Silent(false)
	r.click(r.socket(1))
	r.answered(1)
	if status := r.adapter.Status(); status.State != SocketConnected || status.Reconnects != 0 {
		t.Errorf("the status after the first hello: %+v", status)
	}
}

func TestTheWaitBeforeANewConnectionGrowsToTheCapWithJitter(t *testing.T) {
	for failures := range 100 {
		if wait := retryWait(failures, time.Second); wait <= 0 || wait > socketRetryCap {
			t.Errorf("after %d failures the wait is %s, want at most %s", failures, wait,
				socketRetryCap)
		}
	}
	if wait := retryWait(0, time.Second); wait < time.Second/2 || wait > time.Second {
		t.Errorf("the first wait is %s, want from 0.5s to 1s", wait)
	}
	if wait := retryWait(30, time.Second); wait < socketRetryCap/2 {
		t.Errorf("after 30 failures the wait is %s, want from 30s to 60s", wait)
	}
}

func TestTheWaitBeforeANewConnectionHasARandomPart(t *testing.T) {
	waits := map[time.Duration]bool{}
	for range 20 {
		waits[retryWait(6, time.Second)] = true
	}
	if len(waits) == 1 {
		t.Error("the wait has no random part")
	}
}
