package main

import (
	"context"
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

// The reasons that the control plane answers while it is not ready: while it starts, and
// after the session of its writer lock ended, until it holds the lock again.
const (
	startingReason = "the control plane starts"
	lostReason     = "the database connection was lost; reconnecting"
)

// livePath is the path of liveness: the load balancer asks it, and the group of the core
// replaces a core that does not answer 200. /healthz is readiness: it answers 503 while the
// core starts, waits for the writer lock or connects again to its database.
const livePath = "/livez"

// stuckAfter is how long the core may make no progress before /livez answers 503. The longest
// normal gap between two signs of progress is about a minute: while the core waits for the
// writer lock, it reports the session that holds the lock every minute, and the keepalives
// and timeouts of a session end a statement or a connection on a dead network within about a
// minute (tcp_user_timeout of 60 s). Twice that leaves room for a slow step. With the 3
// failed checks 15 seconds apart of the load balancer, the group replaces a hung core about
// 3 minutes after it stopped making progress.
const stuckAfter = 2 * time.Minute

// checker is the watch of the session of the writer lock (store.Writer): the time of its last
// check moves while it makes progress.
type checker interface{ Checked() time.Time }

// startGate answers each request while the control plane is not ready: HTTP 503 with why,
// so that /healthz says, for example, that the core waits for the writer lock. open hands the
// requests to the handler of the control plane, and wait takes them back from it.
//
// The gate also answers /livez. Each change of the gate is a step of the supervisor of the
// control plane (up), and while the control plane serves, each check of the watch of its
// writer lock is one too. /livez answers 503 after stuckAfter without a step.
type startGate struct {
	mu      sync.RWMutex
	reason  string
	handler http.Handler
	// work is the context of the work of the control plane of handler. A request to handler
	// ends when it ends.
	work context.Context
	// watch is the watch of the writer lock of the control plane of handler.
	watch checker
	// progress is the time of the last step of the supervisor.
	progress time.Time
	now      func() time.Time
}

func newStartGate() *startGate {
	return &startGate{reason: startingReason, progress: time.Now(), now: time.Now}
}

// wait answers each request from now on with 503 and reason.
func (g *startGate) wait(reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reason, g.handler, g.watch, g.progress = reason, nil, nil, g.now()
}

// open hands each request from now on to handler, the handler of a control plane whose work
// runs until work ends and whose writer lock watch watches.
func (g *startGate) open(work context.Context, handler http.Handler, watch checker) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.handler, g.work, g.watch, g.progress = handler, work, watch, g.now()
}

// stalled returns how long the core made no progress: no step of the supervisor and, while
// the control plane serves, no check of the watch of its writer lock.
func (g *startGate) stalled() time.Duration {
	g.mu.RLock()
	last, watch, now := g.progress, g.watch, g.now()
	g.mu.RUnlock()
	if watch != nil {
		if checked := watch.Checked(); checked.After(last) {
			last = checked
		}
	}
	return now.Sub(last)
}

// live answers /livez: 200 while the core makes progress, also while it is not ready, and 503
// when it made none for stuckAfter.
func (g *startGate) live(w http.ResponseWriter) {
	w.Header().Set(release.VersionHeader, version)
	if stalled := g.stalled(); stalled >= stuckAfter {
		http.Error(w, fmt.Sprintf("the core made no progress for %s",
			stalled.Round(time.Second)), http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok")
}

func (g *startGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == livePath {
		g.live(w)
		return
	}
	g.mu.RLock()
	handler, reason, work := g.handler, g.reason, g.work
	g.mu.RUnlock()
	if handler == nil {
		w.Header().Set(release.VersionHeader, version)
		http.Error(w, reason, http.StatusServiceUnavailable)
		return
	}
	// A request that runs, such as an event stream of the dashboard, ends with the work of
	// its control plane: the client then asks the control plane that replaces it.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(work, cancel)
	defer stop()
	handler.ServeHTTP(w, r.WithContext(ctx))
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
	// stopped makes a second stop do nothing.
	stopped sync.Once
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

// serve serves until ctx ends, the server fails or lost is closed. It reports whether lost
// was closed.
func (f *httpFront) serve(ctx context.Context, lost <-chan struct{}) (bool, error) {
	select {
	case <-ctx.Done():
		return false, nil
	case err := <-f.served:
		return false, fmt.Errorf("control plane on %s: %w", f.addr, err)
	case <-lost:
		return true, nil
	}
}

// stop lets the requests that run end, for up to 5 seconds, and stops the server.
func (f *httpFront) stop() {
	f.stopped.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.server.Shutdown(ctx); err != nil {
			slog.Error("stop control plane", "error", err)
		}
	})
}
