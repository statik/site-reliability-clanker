package iaptunneltest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
)

// session is one stream: a connection to the backend and the WebSocket of the client, which
// a reconnect replaces.
type session struct {
	relay   *Relay
	sid     string
	backend net.Conn
	ctx     context.Context
	cancel  context.CancelFunc

	// sendMu keeps the bytes of the backend in order across a reconnect.
	sendMu sync.Mutex
	// clientMu makes a frame of the client and a reconnect exclude each other, so a frame
	// of a dropped WebSocket never reaches the backend after the reconnect counted it out.
	clientMu sync.Mutex

	mu      sync.Mutex
	changed *sync.Cond
	ws      *websocket.Conn
	ended   bool
	// fromClient counts the bytes of the client written to the backend, and ackedClient the
	// count of the last ACK to the client.
	fromClient  uint64
	ackedClient uint64
	// sent counts the bytes of the backend sent to the client, clientAck the bytes that the
	// client acknowledged, and unacked holds the bytes between them.
	sent      uint64
	clientAck uint64
	unacked   []byte
	// inbox holds the bytes of the client that the relay received and did not write to the
	// backend yet. The relay reads the frames of the client while the backend is slow, so
	// it always sees an ACK: a relay that stopped reading could deadlock with a backend
	// that waits to send. closing says that the client closed normally: the relay writes
	// the inbox, then ends the session.
	inbox   [][]byte
	closing bool
}

// detach takes ws, or the current WebSocket when ws is nil, out of the session.
func (s *session) detach(ws *websocket.Conn) *websocket.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ws == nil || (ws != nil && s.ws != ws) {
		return nil
	}
	old := s.ws
	s.ws = nil
	s.changed.Broadcast()
	return old
}

// end closes the backend and the WebSocket with code, and forgets the session.
func (s *session) end(code websocket.StatusCode) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	ws := s.ws
	s.ws = nil
	s.changed.Broadcast()
	s.mu.Unlock()
	s.relay.mu.Lock()
	delete(s.relay.sessions, s.sid)
	s.relay.mu.Unlock()
	s.backend.Close()
	if ws != nil {
		s.sendMu.Lock()
		ws.Close(code, "")
		s.sendMu.Unlock()
	}
	s.cancel()
}

// serve reads the frames of the client on ws until it closes or drops.
func (s *session) serve(ws *websocket.Conn) {
	for {
		_, message, err := ws.Read(s.ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				s.finish()
			} else {
				s.detach(ws)
			}
			return
		}
		if !s.handle(ws, message) {
			return
		}
	}
}

// handle reads one frame of the client. It returns false when ws is no longer the
// WebSocket of the session.
func (s *session) handle(ws *websocket.Conn, message []byte) bool {
	frame, err := iaptunnel.Decode(message)
	if err != nil {
		s.end(websocket.StatusProtocolError)
		return false
	}
	switch frame.Tag {
	case iaptunnel.TagData:
		return s.toBackend(ws, frame.Data)
	case iaptunnel.TagAck:
		if err := s.acknowledged(frame.Ack); err != nil {
			s.end(websocket.StatusProtocolError)
			return false
		}
	}
	return true
}

// toBackend puts bytes of the client into the inbox of the backend, unless ws left the
// session. The relay counts them as received.
func (s *session) toBackend(ws *websocket.Conn, data []byte) bool {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ws != ws {
		return false
	}
	s.inbox = append(s.inbox, data)
	s.fromClient += uint64(len(data))
	s.changed.Broadcast()
	return true
}

// finish ends the session once the backend has the bytes of the inbox.
func (s *session) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = true
	s.changed.Broadcast()
}

// drainInbox writes the inbox to the backend until the session ends.
func (s *session) drainInbox() {
	for {
		s.mu.Lock()
		for !s.ended && !s.closing && len(s.inbox) == 0 {
			s.changed.Wait()
		}
		if s.ended || len(s.inbox) == 0 {
			s.mu.Unlock()
			s.end(websocket.StatusNormalClosure)
			return
		}
		chunk := s.inbox[0]
		s.inbox = s.inbox[1:]
		s.mu.Unlock()
		if _, err := s.backend.Write(chunk); err != nil {
			s.end(websocket.StatusGoingAway)
			return
		}
	}
}

// acknowledged drops the bytes of the backend that the client acknowledged.
func (s *session) acknowledged(ack uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ack < s.clientAck || ack > s.sent {
		return fmt.Errorf("the client acknowledged %d bytes; %d were acknowledged and %d sent",
			ack, s.clientAck, s.sent)
	}
	s.unacked = s.unacked[ack-s.clientAck:]
	s.clientAck = ack
	s.changed.Broadcast()
	return nil
}

// ackLoop acknowledges the bytes of the client.
func (s *session) ackLoop() {
	ticker := time.NewTicker(ackEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		s.mu.Lock()
		ws, count := s.ws, s.fromClient
		due := count > s.ackedClient
		s.mu.Unlock()
		if ws == nil || !due {
			continue
		}
		frame := iaptunnel.Frame{Tag: iaptunnel.TagAck, Ack: count}
		if ws.Write(s.ctx, websocket.MessageBinary, frame.Encode()) == nil {
			s.mu.Lock()
			s.ackedClient = max(s.ackedClient, count)
			s.mu.Unlock()
		}
	}
}

// pumpBackend sends the bytes of the backend to the client, and closes the stream normally
// when the backend closes.
func (s *session) pumpBackend() {
	buffer := make([]byte, iaptunnel.MaxData)
	for {
		n, err := s.backend.Read(buffer)
		if n > 0 && !s.forward(bytes.Clone(buffer[:n])) {
			return
		}
		if err != nil {
			s.end(websocket.StatusNormalClosure)
			return
		}
	}
}

// forward sends bytes of the backend once the client acknowledged enough of the earlier
// ones. Bytes that do not reach the client go again after a reconnect.
func (s *session) forward(data []byte) bool {
	s.mu.Lock()
	for !s.ended && (s.ws == nil || s.sent-s.clientAck >= uint64(s.relay.Window)) {
		s.changed.Wait()
	}
	ended := s.ended
	s.mu.Unlock()
	if ended {
		return false
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.mu.Lock()
	ws := s.ws
	s.unacked = append(s.unacked, data...)
	s.sent += uint64(len(data))
	s.mu.Unlock()
	if ws != nil {
		_ = ws.Write(s.ctx, websocket.MessageBinary, iaptunnel.Frame{Tag: iaptunnel.TagData,
			Data: data}.Encode())
	}
	return true
}

// resume attaches ws after a reconnect whose client received ack bytes of the backend.
func (s *session) resume(ws *websocket.Conn, ack uint64) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	s.mu.Lock()
	if s.ended || ack < s.clientAck || ack > s.sent {
		s.mu.Unlock()
		return errors.New("the session ended, or the ack of the reconnect is wrong")
	}
	s.unacked = s.unacked[ack-s.clientAck:]
	s.clientAck = ack
	pending, received := bytes.Clone(s.unacked), s.fromClient
	old := s.ws
	s.ws = nil
	s.mu.Unlock()
	if old != nil {
		old.CloseNow()
	}
	frames := [][]byte{iaptunnel.Frame{Tag: iaptunnel.TagReconnectSuccessAck,
		Ack: received}.Encode()}
	for len(pending) > 0 {
		size := min(len(pending), iaptunnel.MaxData)
		frames = append(frames, iaptunnel.Frame{Tag: iaptunnel.TagData,
			Data: pending[:size]}.Encode())
		pending = pending[size:]
	}
	for _, frame := range frames {
		if err := ws.Write(s.ctx, websocket.MessageBinary, frame); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.ws, s.ackedClient = ws, received
	s.changed.Broadcast()
	s.mu.Unlock()
	return nil
}
