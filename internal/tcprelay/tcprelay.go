// Package tcprelay forwards raw TCP from one port of the core to one fixed address: the
// relay port of the tunnel of the desktop app on Google Cloud. The TCP forwarding of
// Identity-Aware Proxy reaches only a port of an instance, never a load balancer, so the
// tunnel ends at this port, and the relay connects each of its connections to the internal
// load balancer on 443. It reads no byte of the stream: TLS stays end to end between the
// web view of the app and the load balancer, with the real certificate.
//
// The relay is off unless both settings are set. It forwards to its one target only.
package tcprelay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// The settings of the relay: the address that it listens on, such as 0.0.0.0:8443, and the
// one address that it forwards to, such as 10.0.0.5:443.
const (
	AddrEnv   = "CLANKER_RELAY_ADDR"
	TargetEnv = "CLANKER_RELAY_TARGET"
)

// The limits of a relay that sets none. A browser opens up to six connections to each of
// the two names of the control plane, so 64 is enough for a few people at once. The event
// stream of the dashboard sends a heartbeat every 20 seconds, far inside the idle timeout.
const (
	DefaultMaxConns    = 64
	DefaultDialTimeout = 10 * time.Second
	DefaultIdleTimeout = 5 * time.Minute
)

// acceptPause is the wait after a failed accept, such as when the process has no file
// descriptor left, so that the loop does not spin.
const acceptPause = 100 * time.Millisecond

// ErrIncomplete says that only one of the two settings is set: the relay stays off.
var ErrIncomplete = errors.New("the relay needs both " + AddrEnv + " and " + TargetEnv)

// Relay forwards each connection to its listen address to Target.
type Relay struct {
	// Addr is the address that the relay listens on.
	Addr string
	// Target is the one address that the relay forwards to.
	Target string
	// MaxConns is how many connections the relay forwards at once, DefaultMaxConns when 0.
	// It closes a connection beyond that at once.
	MaxConns int
	// DialTimeout bounds the connection to Target, DefaultDialTimeout when 0.
	DialTimeout time.Duration
	// IdleTimeout ends a connection that carried no byte either way for that long,
	// DefaultIdleTimeout when 0.
	IdleTimeout time.Duration
	// Log gets a line for each connection, slog.Default() when nil.
	Log *slog.Logger
}

// FromEnv reads the settings. It returns nil when neither is set, ErrIncomplete when only
// one is set, and an error when an address is not a host and a port.
func FromEnv(getenv func(string) string) (*Relay, error) {
	addr, target := getenv(AddrEnv), getenv(TargetEnv)
	switch {
	case addr == "" && target == "":
		return nil, nil
	case addr == "":
		return nil, fmt.Errorf("%w: %s is not set", ErrIncomplete, AddrEnv)
	case target == "":
		return nil, fmt.Errorf("%w: %s is not set", ErrIncomplete, TargetEnv)
	}
	if err := checkAddress(addr, false); err != nil {
		return nil, fmt.Errorf("%s=%q: %w", AddrEnv, addr, err)
	}
	if err := checkAddress(target, true); err != nil {
		return nil, fmt.Errorf("%s=%q: %w", TargetEnv, target, err)
	}
	return &Relay{Addr: addr, Target: target}, nil
}

// checkAddress checks that address is a host and a port. A target needs a host and a port
// that is not 0.
func checkAddress(address string, target bool) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("not a host and a port, such as 10.0.0.5:443: %w", err)
	}
	lowest := 0
	if target {
		lowest = 1
	}
	if number, err := strconv.Atoi(port); err != nil || number < lowest || number > 65535 {
		return fmt.Errorf("the port %q is not a number from %d to 65535", port, lowest)
	}
	if target && host == "" {
		return errors.New("the target has no host")
	}
	return nil
}

// Start listens on Addr and forwards connections until ctx ends. stop closes the listener
// and each connection, and waits for them.
func (r *Relay) Start(ctx context.Context) (stop func(), err error) {
	listener, err := net.Listen("tcp", r.Addr)
	if err != nil {
		return nil, fmt.Errorf("the relay cannot listen on %s: %w", r.Addr, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Serve(ctx, listener)
	}()
	r.logger().Info("the relay forwards", "addr", listener.Addr().String(), "target", r.Target,
		"max_conns", r.maxConns(), "idle_timeout", r.idleTimeout().String())
	return func() {
		cancel()
		<-done
	}, nil
}

// Serve forwards the connections of listener until ctx ends, then closes the listener and
// each connection and waits for them.
func (r *Relay) Serve(ctx context.Context, listener net.Listener) {
	stopListening := context.AfterFunc(ctx, func() { listener.Close() })
	defer stopListening()
	slots := make(chan struct{}, r.maxConns())
	var connections sync.WaitGroup
	defer connections.Wait()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			r.logger().Warn("the relay did not accept a connection", "error", err)
			time.Sleep(acceptPause)
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			r.logger().Warn("the relay refused a connection: it forwards the most that it may",
				"from", conn.RemoteAddr().String(), "max_conns", r.maxConns())
			conn.Close()
			continue
		}
		connections.Go(func() {
			defer func() { <-slots }()
			r.forward(ctx, conn)
		})
	}
}

// forward connects client to Target and copies the bytes both ways until both sides end,
// the connection is idle for IdleTimeout, or ctx ends.
func (r *Relay) forward(ctx context.Context, client net.Conn) {
	defer client.Close()
	from := client.RemoteAddr().String()
	started := time.Now()
	dialer := net.Dialer{Timeout: r.dialTimeout()}
	target, err := dialer.DialContext(ctx, "tcp", r.Target)
	if err != nil {
		r.logger().Warn("the relay did not reach its target", "from", from, "target", r.Target,
			"error", err)
		return
	}
	defer target.Close()
	endBoth := func() {
		client.Close()
		target.Close()
	}
	stopOnEnd := context.AfterFunc(ctx, endBoth)
	defer stopOnEnd()
	idle := newIdleWatch(r.idleTimeout(), client, target)
	var sent, received int64
	var copies sync.WaitGroup
	copies.Go(func() { sent = pipe(target, client, idle, endBoth) })
	copies.Go(func() { received = pipe(client, target, idle, endBoth) })
	copies.Wait()
	r.logger().Info("the relay closed a connection", "from", from, "sent", sent,
		"received", received, "duration", time.Since(started).Round(time.Millisecond).String(),
		"idle_timeout", idle.expired.Load())
}

// pipe copies src to dst. At the end of src it closes the write side of dst, so that the
// other direction can finish. After an error or an idle timeout it ends both connections.
func pipe(dst, src net.Conn, idle *idleWatch, endBoth func()) int64 {
	buffer := make([]byte, 32<<10)
	var total int64
	for {
		n, err := src.Read(buffer)
		if n > 0 {
			idle.touch()
			written, writeErr := dst.Write(buffer[:n])
			total += int64(written)
			if writeErr != nil {
				endBoth()
				return total
			}
		}
		if errors.Is(err, io.EOF) {
			closeWrite(dst)
			return total
		}
		if err != nil {
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				idle.expired.Store(true)
			}
			endBoth()
			return total
		}
	}
}

// closeWrite ends the write side of a TCP connection, or the whole of another connection.
func closeWrite(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		// A peer that is gone already makes this fail; the copy ends either way.
		_ = tcp.CloseWrite()
		return
	}
	conn.Close()
}

// idleWatch moves the read deadline of both connections forward whenever a byte passes
// either way, so a long download with a quiet upload does not time out.
type idleWatch struct {
	timeout time.Duration
	conns   []net.Conn
	// last is when the deadlines last moved, in Unix nanoseconds.
	last    atomic.Int64
	expired atomic.Bool
}

func newIdleWatch(timeout time.Duration, conns ...net.Conn) *idleWatch {
	w := &idleWatch{timeout: timeout, conns: conns}
	w.move(time.Now())
	return w
}

// touch moves the deadlines, at most ten times in each timeout.
func (w *idleWatch) touch() {
	now := time.Now()
	if now.UnixNano()-w.last.Load() < int64(w.timeout/10) {
		return
	}
	w.move(now)
}

func (w *idleWatch) move(now time.Time) {
	w.last.Store(now.UnixNano())
	for _, conn := range w.conns {
		// A closed connection refuses a deadline; its copy ends by itself.
		_ = conn.SetReadDeadline(now.Add(w.timeout))
	}
}

func (r *Relay) maxConns() int {
	if r.MaxConns <= 0 {
		return DefaultMaxConns
	}
	return r.MaxConns
}

func (r *Relay) dialTimeout() time.Duration {
	if r.DialTimeout <= 0 {
		return DefaultDialTimeout
	}
	return r.DialTimeout
}

func (r *Relay) idleTimeout() time.Duration {
	if r.IdleTimeout <= 0 {
		return DefaultIdleTimeout
	}
	return r.IdleTimeout
}

func (r *Relay) logger() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}
