// Package slacktest is a fake Slack for tests and for the checks in scripts/verify. It
// serves the methods of the Web API that the Slack app of internal/chatops calls, the
// response_url of a click and the Socket Mode WebSocket. It records each call and each ack,
// and a test drives the socket: it sends envelopes, asks for a new connection, drops a
// connection, stops answering pings and revokes the token. It never talks to the real
// Slack.
//
// The shapes follow the Slack documentation:
//   - https://docs.slack.dev/apis/events-api/using-socket-mode
//   - https://docs.slack.dev/reference/methods/apps.connections.open
//   - https://docs.slack.dev/apis/web-api/rate-limits
package slacktest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// Team is the ID of the workspace, and BotUser the ID of the user of the app, as
	// auth.test answers them.
	Team    = "T0ACME"
	BotUser = "U0BOT"
	// Channel is the channel ID of every message that the fake posts.
	Channel = "C0CHANGES"
	// ResponsePath is the path of the response_url of a click.
	ResponsePath = "/response"
)

// Call is one request to the Web API or to the response_url.
type Call struct {
	// Seq orders the calls and the acks of a server.
	Seq int `json:"seq"`
	// Method is the method of the Web API, such as chat.postMessage, or "response" for a
	// request to the response_url.
	Method string `json:"method"`
	// Token is the bearer token of the request, or "".
	Token string         `json:"token"`
	Body  map[string]any `json:"body"`
	Raw   string         `json:"raw"`
	// TS is the timestamp of the message that a call to chat.postMessage made.
	TS string    `json:"ts,omitempty"`
	At time.Time `json:"at"`
}

// Ack is one ack of an envelope that the app sent on a socket.
type Ack struct {
	Seq        int       `json:"seq"`
	EnvelopeID string    `json:"envelope_id"`
	Socket     int       `json:"socket"`
	At         time.Time `json:"at"`
}

// limit is an answer 429 that a method still has to give.
type limit struct {
	method, retryAfter string
}

// Server is the fake. Make it with New or Start.
type Server struct {
	botToken, appToken string

	mu      sync.Mutex
	seq     int
	calls   []Call
	acks    []Ack
	tickets map[string]bool
	sockets []*Socket
	// refuse is the error that apps.connections.open answers, or "".
	refuse string
	// address is the address that apps.connections.open answers in place of the socket of
	// the fake, or "".
	address string
	// silent sockets send no hello.
	silent bool
	limits []limit
	posts  int
	// opened counts the sockets that the app opened.
	opened int
}

// New returns a fake that accepts these two tokens. Serve its Handler.
func New(botToken, appToken string) *Server {
	return &Server{botToken: botToken, appToken: appToken, tickets: map[string]bool{}}
}

// Start serves a fake on a loopback address for the time of the test, and returns it with
// its base address. The address of the Web API is the base address and /api.
func Start(t testing.TB, botToken, appToken string) (*Server, string) {
	t.Helper()
	s := New(botToken, appToken)
	server := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		s.CloseAll()
		server.Close()
	})
	return s, server.URL
}

// Handler serves the Web API below /api/, the response_url and the WebSocket at /socket.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, method := range []string{"chat.postMessage", "chat.update", "auth.test"} {
		mux.HandleFunc("POST /api/"+method, s.web)
	}
	mux.HandleFunc("POST /api/apps.connections.open", s.open)
	mux.HandleFunc("POST "+ResponsePath, func(w http.ResponseWriter, r *http.Request) {
		s.record(r, "response", "")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /socket", s.socket)
	return mux
}

func answer(w http.ResponseWriter, body map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(body) // a test sees a broken answer in its own client
}

func refusal(w http.ResponseWriter, code string) {
	answer(w, map[string]any{"ok": false, "error": code})
}

// record keeps a call and returns it.
func (s *Server) record(r *http.Request, method, ts string) Call {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body) // a body that is not JSON stays in Raw
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	call := Call{Seq: s.seq, Method: method, Token: bearer(r), Body: body, Raw: string(raw),
		TS: ts, At: time.Now()}
	s.calls = append(s.calls, call)
	return call
}

func bearer(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}

// limited returns the Retry-After of the next answer 429 of a method, if one is due.
func (s *Server) limited(method string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, l := range s.limits {
		if l.method == method {
			s.limits = slices.Delete(s.limits, i, i+1)
			return l.retryAfter, true
		}
	}
	return "", false
}

// tokenError returns the error of Slack for a token, or "" when the token is the one
// that the method needs.
func (s *Server) tokenError(got, want, other string) string {
	switch got {
	case want:
		return ""
	case other:
		return "not_allowed_token_type"
	default:
		return "invalid_auth"
	}
}

// web serves chat.postMessage, chat.update and auth.test with the bot token.
func (s *Server) web(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	if retryAfter, ok := s.limited(method); ok {
		s.record(r, method, "")
		w.Header().Set("Retry-After", retryAfter)
		w.WriteHeader(http.StatusTooManyRequests)
		refusal(w, "ratelimited")
		return
	}
	if code := s.tokenError(bearer(r), s.botToken, s.appToken); code != "" {
		s.record(r, method, "")
		refusal(w, code)
		return
	}
	switch method {
	case "auth.test":
		s.record(r, method, "")
		answer(w, map[string]any{"ok": true, "url": "https://acme.slack.com/", "team": "Acme",
			"user": "src", "team_id": Team, "user_id": BotUser, "bot_id": "B0BOT"})
	case "chat.postMessage":
		s.mu.Lock()
		s.posts++
		ts := fmt.Sprintf("1700000000.%06d", s.posts)
		s.mu.Unlock()
		s.record(r, method, ts)
		answer(w, map[string]any{"ok": true, "channel": Channel, "ts": ts})
	default:
		call := s.record(r, method, "")
		ts, _ := call.Body["ts"].(string)
		answer(w, map[string]any{"ok": true, "channel": Channel, "ts": ts})
	}
}

// open serves apps.connections.open: with the app-level token it answers the address of
// the WebSocket with a ticket that works once.
func (s *Server) open(w http.ResponseWriter, r *http.Request) {
	s.record(r, "apps.connections.open", "")
	code := s.tokenError(bearer(r), s.appToken, s.botToken)
	s.mu.Lock()
	if code == "" {
		code = s.refuse
	}
	s.mu.Unlock()
	if code != "" {
		refusal(w, code)
		return
	}
	ticket := randomID()
	s.mu.Lock()
	s.tickets[ticket] = true
	address := s.address
	s.mu.Unlock()
	if address == "" {
		address = "ws://" + r.Host + "/socket?ticket=" + ticket
	}
	answer(w, map[string]any{"ok": true, "url": address})
}

func randomID() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw) // crypto/rand.Read does not fail
	return hex.EncodeToString(raw)
}

// Calls returns the calls to a method, or every call for "", in their order.
func (s *Server) Calls(method string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := []Call{}
	for _, call := range s.calls {
		if method == "" || call.Method == method {
			found = append(found, call)
		}
	}
	return found
}

// Acks returns the acks so far, in their order.
func (s *Server) Acks() []Ack {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.acks)
}

// Acked returns the ack of an envelope, if the app sent one.
func (s *Server) Acked(envelopeID string) (Ack, bool) {
	for _, ack := range s.Acks() {
		if ack.EnvelopeID == envelopeID {
			return ack, true
		}
	}
	return Ack{}, false
}

// RateLimit makes the next answers of a method 429, times times, with this Retry-After.
func (s *Server) RateLimit(method string, times int, retryAfter string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for range times {
		s.limits = append(s.limits, limit{method: method, retryAfter: retryAfter})
	}
}

// Revoke makes apps.connections.open answer this error from now on, such as
// token_revoked. An empty code lets it answer again.
func (s *Server) Revoke(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = code
}

// Answer makes apps.connections.open answer this address in place of the socket of the
// fake, such as an address where nothing listens. An empty address ends it.
func (s *Server) Answer(address string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.address = address
}

// Silent makes the sockets that open from now on send no hello, or send it again.
func (s *Server) Silent(silent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silent = silent
}
