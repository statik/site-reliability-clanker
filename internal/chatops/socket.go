package chatops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// The Slack app gets each click over Socket Mode: the core opens a WebSocket to Slack, so
// Slack needs no address of the core. The protocol, as the Slack documentation describes it:
//   - https://docs.slack.dev/apis/events-api/using-socket-mode
//   - https://docs.slack.dev/reference/methods/apps.connections.open
//
// Slack sends hello on a new connection, then envelopes, each with an envelope_id that the
// app sends back at once as the ack. Slack sends disconnect with the reason warning about
// 10 seconds before it closes a connection, refresh_requested when it wants a new one, and
// link_disabled when Socket Mode is turned off for the app.
//
// Not confirmed in the documentation, and not tried against the real Slack:
//   - that Slack answers a WebSocket ping with a pong. The SDKs of Slack send pings.
//   - how long Slack waits for an ack before it sends an envelope again, and that it sends
//     it again with the same envelope_id.
//   - that Slack closes the old connection soon after refresh_requested.

const (
	// socketMethod names the connection in an error of Slack that comes on the socket.
	socketMethod = "the Socket Mode connection"
	// socketPing is how often the app pings Slack, and socketPingWait how long it waits for
	// the pong. A connection through NAT can die with no close, and only a ping finds out.
	socketPing     = 30 * time.Second
	socketPingWait = 10 * time.Second
	// socketHelloWait is how long the app waits for the dial and the hello of Slack.
	socketHelloWait = 10 * time.Second
	// socketRetryBase is the first wait before a new connection, and socketRetryCap the
	// longest one.
	socketRetryBase = time.Second
	socketRetryCap  = 60 * time.Second
	// socketGrace is how long the app still reads an old connection after Slack asked for a
	// new one. Slack closes it about 10 seconds after a warning.
	socketGrace     = time.Minute
	socketWriteWait = 5 * time.Second
	// socketDownLimit is how long the connection may be lost before the app reports it.
	socketDownLimit = 5 * time.Minute
	// socketReconnectWindow is the time of the reconnects that the status counts.
	socketReconnectWindow = 24 * time.Hour
	// socketSeen is how many envelope IDs the app remembers, to drop an envelope that comes
	// again.
	socketSeen = 1000
	// socketReadLimit is the largest message that the app reads. An interactive payload
	// holds the whole message with the button.
	socketReadLimit = 1 << 20
)

// socketStop are the errors after which a new connection cannot work: the app-level token
// is wrong, revoked or of another kind, the workspace is gone, or Socket Mode is off.
var socketStop = map[string]bool{"invalid_auth": true, "not_authed": true,
	"token_revoked": true, "token_expired": true, "account_inactive": true,
	"not_allowed_token_type": true, "link_disabled": true}

// SocketState is the state of the Socket Mode connection of the Slack app.
type SocketState string

const (
	// SocketConnecting means that the app has no connection yet, or lost it and tries
	// again.
	SocketConnecting SocketState = "connecting"
	SocketConnected  SocketState = "connected"
	// SocketDisconnected means that the app stopped and does not try again, because Slack
	// refused its token or Socket Mode is off. A click in Slack does nothing until an admin
	// fixes the app and saves the Slack settings again.
	SocketDisconnected SocketState = "disconnected"
)

// SocketStatus is the state of the Socket Mode connection, for a person to read.
type SocketStatus struct {
	State SocketState
	// Since is when the connection started with no break. A new connection that Slack asks
	// for is no break. Zero when the app is not connected.
	Since time.Time
	// Reconnects counts the connections that the app opened after it lost one, in the last
	// 24 hours.
	Reconnects int
	// Connections is the number of connections of the app that Slack counted in the hello of
	// the newest connection, and Own the number that this app had open then. More
	// connections than Own means that another program holds the app-level token.
	Connections, Own int
	// LastError is the last failure, with no token in it, and LastErrorAt is its time.
	LastError   string
	LastErrorAt time.Time
}

// socket keeps the Socket Mode connection of the Slack app. The tests make its times
// short.
type socket struct {
	slack                                       *Slack
	ping, pingWait, helloWait, retryBase, grace time.Duration
	downLimit                                   time.Duration
	seen                                        *seenIDs
	// count counts the open connections of the apps of one owner.
	count *connCount

	mu     sync.Mutex
	status SocketStatus
	// opened is set after the first connection.
	opened bool
	// reconnects are the times of the reconnects that Status still counts.
	reconnects []time.Time
	// down is when the connection was lost, and told is set when the owner heard of it.
	down time.Time
	told bool
}

func newSocket(s *Slack, conns *connCount) *socket {
	if conns == nil {
		conns = &connCount{}
	}
	return &socket{slack: s, ping: socketPing, pingWait: socketPingWait,
		helloWait: socketHelloWait, retryBase: socketRetryBase, grace: socketGrace,
		downLimit: socketDownLimit, seen: newSeenIDs(socketSeen), count: conns,
		status: SocketStatus{State: SocketConnecting}}
}

// connCount counts open connections to Slack.
type connCount struct {
	mu   sync.Mutex
	open int
}

// add counts one more open connection and returns the number.
func (c *connCount) add() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open++
	return c.open
}

func (c *connCount) done() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open--
}

// count returns the number of open connections.
func (c *connCount) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open
}

// connection is one WebSocket to Slack.
type connection struct {
	ws *websocket.Conn

	mu sync.Mutex
	// why is the reason when the app closed the connection itself.
	why error
}

// end closes the connection and keeps the first reason.
func (c *connection) end(why error) {
	c.mu.Lock()
	if c.why == nil {
		c.why = why
	}
	c.mu.Unlock()
	c.ws.CloseNow()
}

// reason returns why the connection ended: the reason of end, or else err.
func (c *connection) reason(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.why != nil {
		return c.why
	}
	return err
}

// connEvent is what a connection tells the loop: Slack asks for a new connection, or the
// connection ended, with the reason.
type connEvent struct {
	from    *connection
	refresh bool
	err     error
}

// session is one run of the loop: its connections, their events and the work of the
// envelopes.
type session struct {
	*socket
	events chan connEvent
	// conns tracks the goroutines of the connections and work the handlers of envelopes,
	// so that the run ends after them.
	conns, work sync.WaitGroup
}

// run keeps a connection open until ctx ends or Slack refuses the app for good. After a
// lost connection it waits a little longer before each new try.
func (k *socket) run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	r := &session{socket: k, events: make(chan connEvent)}
	defer r.work.Wait()
	defer r.conns.Wait()
	defer cancel()
	for failures := 0; ; failures++ {
		c, err := r.connect(ctx)
		if err == nil {
			failures = 0
			err = r.keep(ctx, c)
		}
		if ctx.Err() != nil {
			return
		}
		if stops(err) {
			k.stop(err)
			return
		}
		k.lost(err)
		if !pause(ctx, retryWait(failures, k.retryBase)) {
			return
		}
	}
}

// keep serves a connection until it is lost. Each time Slack asks for a new connection, it
// opens one while the old one still works. It returns why the last connection ended.
func (r *session) keep(ctx context.Context, c *connection) error {
	for {
		r.conns.Go(func() { r.serve(ctx, c) })
		e := r.next(ctx, c)
		if !e.refresh {
			return e.err
		}
		next, err := r.connect(ctx)
		if err != nil {
			return err
		}
		c = next
	}
}

// next waits for the next event of the current connection. An old connection that ends
// changes nothing, unless Slack stopped the app.
func (r *session) next(ctx context.Context, current *connection) connEvent {
	for {
		select {
		case <-ctx.Done():
			return connEvent{err: ctx.Err()}
		case e := <-r.events:
			if e.from == current || stops(e.err) {
				return e
			}
		}
	}
}

// tell gives an event to the loop. It does not block the reader of a connection, which
// must go on with the acks while the loop opens a new connection.
func (r *session) tell(ctx context.Context, e connEvent) {
	r.conns.Go(func() {
		select {
		case r.events <- e:
		case <-ctx.Done():
		}
	})
}

// connect opens a new connection and records it.
func (r *session) connect(ctx context.Context) (*connection, error) {
	ws, greeting, err := r.slack.dial(ctx, r.helloWait)
	if err != nil {
		return nil, err
	}
	r.connected(greeting.Connections, r.count.add())
	return &connection{ws: ws}, nil
}

// dial asks Slack for the address of a new connection with the app-level token, dials it
// and waits for hello, for the time of wait at most.
func (s *Slack) dial(ctx context.Context, wait time.Duration) (*websocket.Conn, greeting,
	error) {
	answer, err := s.call(ctx, s.config.AppToken, "apps.connections.open", map[string]any{})
	if err != nil {
		return nil, greeting{}, err
	}
	if !strings.HasPrefix(answer.URL, "wss://") && !strings.HasPrefix(answer.URL, "ws://") {
		return nil, greeting{}, errors.New("Slack answered apps.connections.open with no " +
			"WebSocket address")
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, answer.URL, nil)
	if err != nil {
		return nil, greeting{}, fmt.Errorf("dial the Socket Mode address of Slack: %w",
			withoutURL(err))
	}
	ws.SetReadLimit(socketReadLimit)
	g, err := hello(ctx, ws)
	if err != nil {
		ws.CloseNow()
		return nil, greeting{}, err
	}
	return ws, g, nil
}

// probe opens one connection, reads its hello and closes the connection.
func (s *Slack) probe(ctx context.Context) (greeting, error) {
	ws, g, err := s.dial(ctx, socketHelloWait)
	if err != nil {
		return greeting{}, err
	}
	ws.CloseNow()
	return g, nil
}

// withoutURL removes the address from an error of the HTTP client. The address of a
// connection holds a ticket, which works as a credential once.
func withoutURL(err error) error {
	var address *url.Error
	if errors.As(err, &address) {
		return address.Err
	}
	return err
}

// socketMessage is a message of Slack on a connection: hello, disconnect or an envelope.
type socketMessage struct {
	Type       string          `json:"type"`
	EnvelopeID string          `json:"envelope_id"`
	Payload    json.RawMessage `json:"payload"`
	Reason     string          `json:"reason"`
	greeting
}

// greeting is what hello says: the number of connections of the app, this one too, and the
// ID of the app.
type greeting struct {
	Connections int `json:"num_connections"`
	Info        struct {
		App string `json:"app_id"`
	} `json:"connection_info"`
}

// hello reads the first message of a new connection, which must be hello.
func hello(ctx context.Context, ws *websocket.Conn) (greeting, error) {
	_, raw, err := ws.Read(ctx)
	if err != nil {
		return greeting{}, fmt.Errorf("Slack sent no hello on the new Socket Mode "+
			"connection: %w", err)
	}
	var m socketMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return greeting{}, errors.New("the first message of Slack on the Socket Mode " +
			"connection is not JSON")
	}
	if m.Type == "disconnect" && socketStop[m.Reason] {
		return greeting{}, &slackError{method: socketMethod, code: m.Reason}
	}
	if m.Type != "hello" {
		return greeting{}, fmt.Errorf("the first message of Slack on the Socket Mode "+
			"connection is %q, not hello", m.Type)
	}
	return m.greeting, nil
}

// serve reads a connection until it ends, and pings Slack while it reads. After Slack asks
// for a new connection, it reads the old one for the time of socketGrace at most.
func (r *session) serve(ctx context.Context, c *connection) {
	defer r.count.done()
	pingCtx, stopPings := context.WithCancel(ctx)
	defer stopPings()
	r.conns.Go(func() { r.pings(pingCtx, c) })
	read := ctx
	for {
		_, raw, err := c.ws.Read(read)
		if err != nil {
			c.end(nil)
			r.tell(ctx, connEvent{from: c, err: c.reason(fmt.Errorf("Slack closed the Socket "+
				"Mode connection: %w", err))})
			return
		}
		e, ok := r.message(ctx, c, raw)
		if !ok {
			continue
		}
		r.tell(ctx, e)
		if e.refresh && read == ctx {
			var cancel context.CancelFunc
			read, cancel = context.WithTimeout(ctx, r.grace)
			defer cancel()
		}
	}
}

// message handles one message of Slack and returns the event for the loop, if there is one.
func (r *session) message(ctx context.Context, c *connection, raw []byte) (connEvent, bool) {
	var m socketMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		slog.Warn("slack: a Socket Mode message is not JSON; the app ignores it")
		return connEvent{}, false
	}
	if m.EnvelopeID != "" {
		r.envelope(ctx, c, m)
		return connEvent{}, false
	}
	if m.Type != "disconnect" {
		return connEvent{}, false
	}
	if socketStop[m.Reason] {
		return connEvent{from: c, err: &slackError{method: socketMethod, code: m.Reason}}, true
	}
	// warning, refresh_requested or a reason that is new: a new connection replaces this one.
	slog.Info("slack: Slack asks for a new Socket Mode connection", "reason", m.Reason)
	return connEvent{from: c, refresh: true}, true
}

// envelope sends the ack of an envelope at once and then hands the payload to the adapter.
// Slack sends an envelope again when its ack is late, so the work comes after the ack, and
// an envelope_id that came before is dropped after its ack. The ack of a form that the app
// refuses carries the errors of the form, and only the record of a form from another
// workspace follows it.
func (r *session) envelope(ctx context.Context, c *connection, m socketMessage) {
	reply, next := r.slack.ackPayload(m.Type, m.Payload)
	fields := map[string]any{"envelope_id": m.EnvelopeID}
	if reply != nil {
		fields["payload"] = reply
	}
	ack, err := json.Marshal(fields)
	if err == nil {
		write, cancel := context.WithTimeout(ctx, socketWriteWait)
		err = c.ws.Write(write, websocket.MessageText, ack)
		cancel()
	}
	if err != nil {
		// Slack sends the envelope again, and the copy is dropped below. The work still runs.
		slog.Warn("slack: the ack of an envelope failed", "type", m.Type, "error", err)
	}
	if !r.seen.first(m.EnvelopeID) {
		slog.Info("slack: an envelope came again and is dropped", "type", m.Type)
		return
	}
	if next == nil {
		return
	}
	// A click that came is decided also when the control plane stops during the work.
	work := context.WithoutCancel(ctx)
	r.work.Go(func() { next(work) })
}

// pings pings Slack every r.ping and ends the connection when no pong comes in time.
func (r *session) pings(ctx context.Context, c *connection) {
	ticker := time.NewTicker(r.ping)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		wait, cancel := context.WithTimeout(ctx, r.pingWait)
		err := c.ws.Ping(wait)
		cancel()
		if err != nil && ctx.Err() == nil {
			c.end(fmt.Errorf("Slack answered no ping in %s", r.pingWait))
			return
		}
	}
}

// stops reports whether an error means that a new connection cannot work.
func stops(err error) bool {
	var refused *slackError
	return errors.As(err, &refused) && socketStop[refused.code]
}

// retryWait is the wait before a new connection after failures tries that failed. It
// doubles from base up to socketRetryCap. A random part of up to half the wait keeps the
// cores from all trying at the same moment after Slack drops them all.
func retryWait(failures int, base time.Duration) time.Duration {
	wait := base
	for range failures {
		if wait >= socketRetryCap {
			break
		}
		wait *= 2
	}
	wait = min(wait, socketRetryCap)
	return wait - rand.N(wait/2+1)
}

// pause waits for d, or less when ctx ends. It reports whether the whole wait passed.
func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// connected records a new connection, with the connections that Slack counts and the
// number that the app has open.
func (k *socket) connected(connections, own int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.status.Connections, k.status.Own = connections, own
	if k.status.State == SocketConnected {
		return
	}
	if k.opened {
		k.reconnects = append(k.reconnects, time.Now())
	}
	k.opened = true
	k.down, k.told = time.Time{}, false
	k.status.State = SocketConnected
	k.status.Since = time.Now()
}

func (k *socket) failed(state SocketState, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.status.State = state
	k.status.Since = time.Time{}
	k.status.LastError = err.Error()
	k.status.LastErrorAt = time.Now()
}

// lost records a lost connection, or a new one that failed. When the connection is lost
// for downLimit, the owner hears of it once.
func (k *socket) lost(err error) {
	slog.Warn("slack: the Socket Mode connection is lost; the app tries again", "error", err)
	k.failed(SocketConnecting, err)
	k.mu.Lock()
	if k.down.IsZero() {
		k.down = time.Now()
	}
	tell := !k.told && time.Since(k.down) >= k.downLimit
	k.told = k.told || tell
	down := k.down
	k.mu.Unlock()
	if tell {
		k.slack.tell(slackNotice{kind: noticeDown, err: err, since: down})
	}
}

func (k *socket) stop(err error) {
	slog.Error("slack: the Socket Mode connection stopped and the app does not try again. "+
		"A click in Slack does nothing until an admin fixes the app and saves the Slack "+
		"settings again", "error", err)
	k.failed(SocketDisconnected, err)
	k.slack.tell(slackNotice{kind: noticeStopped, err: err})
}

// Status returns the state of the connection.
func (k *socket) Status() SocketStatus {
	k.mu.Lock()
	defer k.mu.Unlock()
	start := 0
	for start < len(k.reconnects) && time.Since(k.reconnects[start]) > socketReconnectWindow {
		start++
	}
	k.reconnects = k.reconnects[start:]
	status := k.status
	status.Reconnects = len(k.reconnects)
	return status
}

// seenIDs remembers the last envelope IDs, at most limit of them.
type seenIDs struct {
	mu  sync.Mutex
	ids map[string]bool
	// ring holds the IDs in their order. next is the place of the next one, where the
	// oldest one is forgotten.
	ring []string
	next int
}

func newSeenIDs(limit int) *seenIDs {
	return &seenIDs{ids: map[string]bool{}, ring: make([]string, limit)}
}

// first records an ID and reports whether it is new.
func (s *seenIDs) first(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids[id] {
		return false
	}
	delete(s.ids, s.ring[s.next])
	s.ring[s.next] = id
	s.next = (s.next + 1) % len(s.ring)
	s.ids[id] = true
	return true
}
