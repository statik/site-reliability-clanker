package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// startingReason is what the control plane answers while it starts.
const startingReason = "the control plane starts"

// startGate answers each request while the control plane starts: HTTP 503 with why it is
// not ready, so that /healthz behind the load balancer says, for example, that the core
// waits for the writer lock. open hands the requests to the handler of the control plane.
type startGate struct {
	mu      sync.RWMutex
	reason  string
	handler http.Handler
}

func newStartGate() *startGate { return &startGate{reason: startingReason} }

// wait sets why the control plane is not ready.
func (g *startGate) wait(reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reason = reason
}

// open hands each request from now on to handler.
func (g *startGate) open(handler http.Handler) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.handler = handler
}

func (g *startGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.RLock()
	handler, reason := g.handler, g.reason
	g.mu.RUnlock()
	if handler != nil {
		handler.ServeHTTP(w, r)
		return
	}
	w.Header().Set(release.VersionHeader, version)
	http.Error(w, reason, http.StatusServiceUnavailable)
}

// writerHeld reports the session that holds the writer lock of the database while this
// control plane waits for it: in the log and on /healthz. It names no secret and no SQL.
func (g *startGate) writerHeld(holder store.Holder) {
	slog.Warn("another control plane holds the writer lock of this database; waiting until "+
		"it stops", "holder_pid", holder.PID, "holder_since", timeText(holder.Since),
		"holder_last_active", timeText(holder.LastActive), "holder_client", holder.Client)
	g.wait("waiting for the writer lock; held by " + holderText(holder))
}

// holderText names the session that holds the writer lock by its start and its last
// activity: a last activity that stays old is a holder that stopped without closing its
// session. PostgreSQL hides both for a session of another user; then the process names it.
func holderText(holder store.Holder) string {
	if holder.Since.IsZero() {
		return fmt.Sprintf("the session of process %d", holder.PID)
	}
	return fmt.Sprintf("a session since %s, last active %s", timeText(holder.Since),
		timeText(holder.LastActive))
}

func timeText(at time.Time) string {
	if at.IsZero() {
		return "unknown"
	}
	return at.UTC().Format(time.RFC3339)
}

// holdWriter takes the writer lock of the database at url. While it waits, the log and gate
// name the session that holds the lock. Then it logs the keepalives of the session of the
// lock, with a warning for each one that PostgreSQL does not apply.
func holdWriter(ctx context.Context, url string, gate *startGate) (*store.Writer, error) {
	writer, err := store.HoldWriter(ctx, url, gate.writerHeld)
	if err != nil {
		return nil, err
	}
	gate.wait(startingReason)
	applied := []string{}
	for _, setting := range writer.Settings() {
		applied = append(applied, setting.Name+"="+setting.Have)
		if setting.Have != setting.Want {
			slog.Warn("PostgreSQL does not apply a keepalive of the session of the writer "+
				"lock: a control plane that stops without closing its session blocks the next "+
				"one for longer", "setting", setting.Name, "want", setting.Want,
				"have", setting.Have)
		}
	}
	slog.Info("database answers; this control plane holds the writer lock",
		"keepalives", strings.Join(applied, " "))
	return writer, nil
}

// httpFront is the HTTP server of the control plane. It listens from the start of `up`.
type httpFront struct {
	addr   string
	server *http.Server
	// served gets the error of the server when it stops.
	served chan error
}

// listen serves handler on addr.
func listen(addr string, handler http.Handler) (*httpFront, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("control plane on %s: %w", addr, err)
	}
	// A stop does not end the requests that run by itself, such as an event stream of the
	// dashboard. Their contexts end at the stop, so that the stop does not wait for them
	// before the core ends its session of the writer lock.
	requests, cancel := context.WithCancel(context.Background())
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return requests }}
	server.RegisterOnShutdown(cancel)
	front := &httpFront{addr: listener.Addr().String(), server: server,
		served: make(chan error, 1)}
	go func() { front.served <- front.server.Serve(listener) }()
	return front, nil
}

// wait serves until ctx ends or the server fails. When ctx ended for a cause other than a
// cancel, such as a lost writer lock, it returns that cause.
func (f *httpFront) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case err := <-f.served:
		return fmt.Errorf("control plane on %s: %w", f.addr, err)
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return nil
}

// stop lets the requests that run end, for up to 5 seconds, and stops the server.
func (f *httpFront) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.server.Shutdown(ctx); err != nil {
		slog.Error("stop control plane", "error", err)
	}
}
