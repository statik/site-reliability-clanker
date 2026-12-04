// Package iaptunneltest stands in for the TCP forwarding of Identity-Aware Proxy in tests:
// a WebSocket server on the loopback interface that speaks the subprotocol of
// internal/iaptunnel and connects each stream to an address on this machine. It
// acknowledges the bytes of the client, sends no more than Window bytes that the client did
// not acknowledge, keeps a session through a dropped WebSocket and sends its bytes again
// after a reconnect.
package iaptunneltest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
)

// DefaultWindow is the Window of a relay that sets none.
const DefaultWindow = 64 << 10

// ackEvery is how often a session acknowledges the bytes of the client that it did not
// acknowledge yet.
const ackEvery = 20 * time.Millisecond

// Relay is the stand-in. Set its fields before Start.
type Relay struct {
	// Backends maps the port of an instance to an address on this machine. The relay closes
	// a stream to a port that is not here with 4047, and one whose address does not answer
	// with 4003, as the service does.
	Backends map[iaptunnel.Target]string
	// Window is how many bytes a session sends before the client acknowledges them,
	// DefaultWindow when 0.
	Window int
	// Refuse, when not 0, closes each new stream with this code, such as 4033.
	Refuse int

	mu         sync.Mutex
	token      string
	server     *httptest.Server
	sessions   map[string]*session
	handshakes []Handshake
}

// Handshake is one handshake that the relay accepted or refused.
type Handshake struct {
	// Endpoint is "connect" or "reconnect".
	Endpoint string
	Query    url.Values
	Header   http.Header
}

// Start serves the relay on a loopback address for the time of the test. token is the
// access token that each handshake must carry; "" admits any.
func Start(t testing.TB, r *Relay, token string) *Relay {
	t.Helper()
	r.token = token
	r.sessions = map[string]*session{}
	if r.Window == 0 {
		r.Window = DefaultWindow
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v4/connect", r.connect)
	mux.HandleFunc("GET /v4/reconnect", r.reconnect)
	r.server = httptest.NewServer(mux)
	t.Cleanup(func() {
		r.endAll()
		r.server.Close()
	})
	return r
}

// URL is the base address of the relay, the Dialer.URL of a client.
func (r *Relay) URL() string { return "ws" + strings.TrimPrefix(r.server.URL, "http") + "/v4" }

// SetBackends replaces Backends while the relay serves, as when a core is replaced by an
// instance with a new name.
func (r *Relay) SetBackends(backends map[iaptunnel.Target]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Backends = backends
}

// SetToken changes the access token that a handshake must carry.
func (r *Relay) SetToken(token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.token = token
}

// Handshakes returns the handshakes so far.
func (r *Relay) Handshakes() []Handshake {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.handshakes)
}

// Drop closes the WebSocket of each session without a close frame, as a network that
// fails. The sessions wait for the client to reconnect. It returns how many WebSockets it
// closed: none while each session waits for its reconnect.
func (r *Relay) Drop() int {
	dropped := 0
	for _, s := range r.live() {
		if ws := s.detach(nil); ws != nil {
			ws.CloseNow()
			dropped++
		}
	}
	return dropped
}

// Reauth closes the WebSocket of each session with the code 4004, which asks the client to
// reconnect with a new access token.
func (r *Relay) Reauth() {
	for _, s := range r.live() {
		if ws := s.detach(nil); ws != nil {
			go ws.Close(4004, "reauthentication required")
		}
	}
}

// ClientAcks returns the last count that the client of each session acknowledged.
func (r *Relay) ClientAcks() []uint64 {
	acks := []uint64{}
	for _, s := range r.live() {
		s.mu.Lock()
		acks = append(acks, s.clientAck)
		s.mu.Unlock()
	}
	return acks
}

func (r *Relay) live() []*session {
	r.mu.Lock()
	defer r.mu.Unlock()
	sessions := []*session{}
	for _, s := range r.sessions {
		sessions = append(sessions, s)
	}
	return sessions
}

func (r *Relay) endAll() {
	for _, s := range r.live() {
		s.end(websocket.StatusGoingAway)
	}
}

// admit records a handshake and checks its token and Origin. It answers a refusal itself.
func (r *Relay) admit(w http.ResponseWriter, req *http.Request, endpoint string) bool {
	r.mu.Lock()
	r.handshakes = append(r.handshakes, Handshake{Endpoint: endpoint, Query: req.URL.Query(),
		Header: req.Header.Clone()})
	token := r.token
	r.mu.Unlock()
	if token != "" && req.Header.Get("Authorization") != "Bearer "+token {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return false
	}
	if req.Header.Get("Origin") != iaptunnel.Origin {
		http.Error(w, "unexpected origin", http.StatusForbidden)
		return false
	}
	return true
}

func (r *Relay) accept(w http.ResponseWriter, req *http.Request) (*websocket.Conn, bool) {
	ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{
		Subprotocols: []string{iaptunnel.Subprotocol}, InsecureSkipVerify: true})
	if err != nil {
		return nil, false
	}
	if ws.Subprotocol() != iaptunnel.Subprotocol {
		ws.Close(websocket.StatusPolicyViolation, "the subprotocol is missing")
		return nil, false
	}
	return ws, true
}

// connect opens a session to the backend of the target in the query.
func (r *Relay) connect(w http.ResponseWriter, req *http.Request) {
	if !r.admit(w, req, "connect") {
		return
	}
	ws, ok := r.accept(w, req)
	if !ok {
		return
	}
	query := req.URL.Query()
	port, _ := strconv.Atoi(query.Get("port"))
	target := iaptunnel.Target{Project: query.Get("project"), Zone: query.Get("zone"),
		Instance: query.Get("instance"), Interface: query.Get("interface"), Port: port}
	r.mu.Lock()
	address, found := r.Backends[target]
	refuse := r.Refuse
	r.mu.Unlock()
	switch {
	case refuse != 0:
		ws.Close(websocket.StatusCode(refuse), "refused")
		return
	case !found:
		ws.Close(4047, "Failed to lookup instance")
		return
	}
	backend, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		ws.Close(4003, "failed to connect to backend")
		return
	}
	s := r.newSession(backend, ws)
	if ws.Write(req.Context(), websocket.MessageBinary, iaptunnel.Frame{
		Tag: iaptunnel.TagConnectSuccessSID, Data: []byte(s.sid)}.Encode()) != nil {
		s.end(websocket.StatusGoingAway)
		return
	}
	go s.pumpBackend()
	go s.drainInbox()
	go s.ackLoop()
	s.serve(ws)
}

// reconnect attaches a new WebSocket to a session. It sends the count of the bytes of the
// client that reached the backend, then the bytes of the backend after the ack of the
// query, before any new bytes.
func (r *Relay) reconnect(w http.ResponseWriter, req *http.Request) {
	if !r.admit(w, req, "reconnect") {
		return
	}
	ws, ok := r.accept(w, req)
	if !ok {
		return
	}
	r.mu.Lock()
	s := r.sessions[req.URL.Query().Get("sid")]
	r.mu.Unlock()
	ack, err := strconv.ParseUint(req.URL.Query().Get("ack"), 10, 64)
	if s == nil || err != nil {
		ws.Close(4000, "unknown session")
		return
	}
	if err := s.resume(ws, ack); err != nil {
		ws.Close(4000, err.Error())
		return
	}
	s.serve(ws)
}

func (r *Relay) newSession(backend net.Conn, ws *websocket.Conn) *session {
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		panic(fmt.Sprintf("iaptunneltest: read random bytes: %v", err))
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{relay: r, sid: hex.EncodeToString(id), backend: backend, ws: ws, ctx: ctx,
		cancel: cancel}
	s.changed = sync.NewCond(&s.mu)
	r.mu.Lock()
	r.sessions[s.sid] = s
	r.mu.Unlock()
	return s
}
