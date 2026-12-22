package slacktest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// writeWait is how long the fake waits to write a message on a socket.
const writeWait = 5 * time.Second

// Socket is one Socket Mode connection of the app to the fake.
type Socket struct {
	server *Server
	// ID counts the sockets of a server from 1.
	ID int
	ws *websocket.Conn

	// peers is how many sockets were open, this one too, when it sent its hello. The mutex
	// of the server guards it.
	peers int
	// greeted is set when the socket sent hello. A test sees only these sockets.
	greeted bool

	mu sync.Mutex
	// mute stops the pongs, as a connection that a NAT dropped in one direction.
	mute  bool
	pings int
	open  bool
}

// socket accepts a WebSocket with a ticket of apps.connections.open, sends hello and reads
// the acks until the socket closes.
func (s *Server) socket(w http.ResponseWriter, r *http.Request) {
	ticket := r.URL.Query().Get("ticket")
	s.mu.Lock()
	appID, valid := s.tickets[ticket]
	delete(s.tickets, ticket)
	silent := s.silent
	s.mu.Unlock()
	if !valid {
		http.Error(w, "no valid ticket", http.StatusUnauthorized)
		return
	}
	k := &Socket{server: s, open: true}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OnPingReceived: func(context.Context, []byte) bool { return k.pinged() }})
	if err != nil {
		return
	}
	k.ws = ws
	defer k.closed()
	// The lock covers the hello and the registration: the app that read its hello has a socket
	// that Send finds, and no envelope comes before the hello.
	s.mu.Lock()
	s.opened++
	k.ID = s.opened
	k.peers = len(s.openSockets()) + 1
	k.greeted = !silent
	if !silent {
		hello := map[string]any{"type": "hello", "num_connections": k.peers,
			"connection_info": map[string]any{"app_id": appID},
			"debug_info": map[string]any{"host": "fake-slack", "build_number": 1,
				"approximate_connection_time": 3600}}
		if err := k.write(hello); err != nil {
			s.mu.Unlock()
			return
		}
	}
	s.sockets = append(s.sockets, k)
	s.mu.Unlock()
	k.readAcks(r.Context())
}

// readAcks records each ack until the socket closes.
func (k *Socket) readAcks(ctx context.Context) {
	for {
		_, raw, err := k.ws.Read(ctx)
		if err != nil {
			return
		}
		var ack struct {
			EnvelopeID string          `json:"envelope_id"`
			Payload    json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(raw, &ack) != nil || ack.EnvelopeID == "" {
			continue
		}
		s := k.server
		s.mu.Lock()
		s.seq++
		s.acks = append(s.acks, Ack{Seq: s.seq, EnvelopeID: ack.EnvelopeID,
			Payload: ack.Payload, Socket: k.ID, At: time.Now()})
		s.mu.Unlock()
	}
}

func (k *Socket) pinged() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.pings++
	return !k.mute
}

func (k *Socket) closed() {
	k.mu.Lock()
	k.open = false
	k.mu.Unlock()
	k.ws.CloseNow()
}

// openSockets returns the sockets that sent hello and are open. The caller holds s.mu.
func (s *Server) openSockets() []*Socket {
	open := []*Socket{}
	for _, k := range s.sockets {
		if k.greeted && k.Open() {
			open = append(open, k)
		}
	}
	return open
}

// Sockets returns the open sockets that sent hello, the oldest first.
func (s *Server) Sockets() []*Socket {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.openSockets()
}

// Opened returns how many sockets the app opened so far, with a hello or not.
func (s *Server) Opened() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opened
}

// Newest returns the newest open socket, or nil.
func (s *Server) Newest() *Socket {
	open := s.Sockets()
	if len(open) == 0 {
		return nil
	}
	return open[len(open)-1]
}

// Send sends an envelope on the newest open socket and returns its envelope_id.
func (s *Server) Send(kind string, payload any) (string, error) {
	k := s.Newest()
	if k == nil {
		return "", errors.New("the app has no open socket")
	}
	return k.Send(kind, payload)
}

// CloseAll drops every socket, with a hello or not. Start calls it at the end of the
// test.
func (s *Server) CloseAll() {
	s.mu.Lock()
	all := slices.Clone(s.sockets)
	s.mu.Unlock()
	for _, k := range all {
		k.Drop()
	}
}

// Open reports whether the socket is still open.
func (k *Socket) Open() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.open
}

// Peers returns how many sockets were open, this one too, when it sent its hello.
func (k *Socket) Peers() int {
	k.server.mu.Lock()
	defer k.server.mu.Unlock()
	return k.peers
}

// Pings returns how many pings the app sent on the socket.
func (k *Socket) Pings() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.pings
}

func (k *Socket) write(message any) error {
	raw, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode a message of the fake Slack: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeWait)
	defer cancel()
	return k.ws.Write(ctx, websocket.MessageText, raw)
}

// Send sends an envelope with a new envelope_id and returns the ID. kind is the type of
// the envelope, such as interactive or events_api.
func (k *Socket) Send(kind string, payload any) (string, error) {
	id := randomID()
	return id, k.SendID(id, kind, payload)
}

// SendID sends an envelope with this envelope_id, as Slack does when it sends one again.
// The trigger_id of its payload can open one view from now on, for TriggerLife.
func (k *Socket) SendID(id, kind string, payload any) error {
	k.server.keepTrigger(payload)
	return k.write(map[string]any{"envelope_id": id, "type": kind, "payload": payload,
		"accepts_response_payload": kind != "events_api"})
}

// keepTrigger notes the trigger_id of a payload and the moment the fake sends it.
func (s *Server) keepTrigger(payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	var p struct {
		TriggerID string `json:"trigger_id"`
	}
	if json.Unmarshal(raw, &p) != nil || p.TriggerID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, sent := s.triggers[p.TriggerID]; !sent {
		s.triggers[p.TriggerID] = &trigger{sent: time.Now()}
	}
}

// Disconnect sends a disconnect message with a reason: warning, refresh_requested or
// link_disabled. The socket stays open; Close or Drop ends it.
func (k *Socket) Disconnect(reason string) error {
	return k.write(map[string]any{"type": "disconnect", "reason": reason,
		"debug_info": map[string]any{"host": "fake-slack"}})
}

// Close ends the socket with a close frame, as Slack does after a refresh.
func (k *Socket) Close() {
	_ = k.ws.Close(websocket.StatusNormalClosure, "") // a peer that is gone leaves an error
}

// Drop ends the socket with no close frame, as a network that fails.
func (k *Socket) Drop() { k.ws.CloseNow() }

// Mute stops the answers to pings on this socket. Everything else goes on.
func (k *Socket) Mute() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.mute = true
}
