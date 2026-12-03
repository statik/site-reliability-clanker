// Package tunnelproxy is the HTTP CONNECT proxy of `clanker tunnel` on the loopback
// interface. Only the web view of the desktop app uses it: the app shows the dashboard in
// its own window and sends that window's traffic here, so the public names of the control
// plane, its certificate, its issuer and its redirect URIs stay as they are.
//
// The proxy tunnels a CONNECT to one of its host names on port 443 through a new stream of
// the tunnel, and refuses every other request before it opens anything. It reads no byte
// of a stream: TLS goes end to end between the web view and the load balancer.
package tunnelproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Port is the only port that the proxy tunnels to: HTTPS of the load balancer.
const Port = "443"

// dialWait bounds the opening of a stream of the tunnel for one CONNECT.
const dialWait = time.Minute

// Dial opens one stream of the tunnel to the load balancer.
type Dial func(ctx context.Context) (io.ReadWriteCloser, error)

// Proxy serves the CONNECT requests of the web view.
type Proxy struct {
	hosts []string
	dial  Dial
	log   *slog.Logger

	mu      sync.Mutex
	streams map[io.Closer]struct{}
	closed  bool
}

// New returns the proxy for the host names of the control plane, such as the dashboard and
// Keycloak. dial opens each stream. log gets a line for each request, slog.Default() when
// nil.
func New(hosts []string, dial Dial, log *slog.Logger) (*Proxy, error) {
	if len(hosts) == 0 || dial == nil {
		return nil, errors.New("the tunnel proxy needs host names and a dial")
	}
	normal := make([]string, 0, len(hosts))
	for _, host := range hosts {
		name := normalize(host)
		if name == "" || strings.ContainsAny(name, ":/ ") {
			return nil, fmt.Errorf("the tunnel proxy needs a host name such as "+
				"src-prod.example.com, not %q", host)
		}
		normal = append(normal, name)
	}
	if log == nil {
		log = slog.Default()
	}
	return &Proxy{hosts: normal, dial: dial, log: log, streams: map[io.Closer]struct{}{}}, nil
}

// normalize compares host names without case and without the dot of a fully qualified name.
func normalize(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// Allowed says whether the proxy tunnels a CONNECT to authority, a host and a port.
func (p *Proxy) Allowed(authority string) bool {
	host, port, err := net.SplitHostPort(authority)
	return err == nil && port == Port && slices.Contains(p.hosts, normalize(host))
}

// Serve serves the proxy on listener until ctx ends. Then it closes the listener and each
// open stream.
func (p *Proxy) Serve(ctx context.Context, listener net.Listener) error {
	server := &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: slog.NewLogLogger(p.log.Handler(), slog.LevelWarn)}
	stop := context.AfterFunc(ctx, func() {
		server.Close()
		p.closeStreams()
	})
	defer stop()
	err := server.Serve(listener)
	if ctx.Err() != nil && errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ServeHTTP tunnels a CONNECT to an allowed host and port, and refuses every other request.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	allowed := "https://" + strings.Join(p.hosts, " and https://")
	if r.Method != http.MethodConnect {
		p.log.Warn("the tunnel proxy refused a request that is not CONNECT",
			"method", r.Method, "host", r.Host)
		http.Error(w, "this proxy only tunnels CONNECT to "+allowed, http.StatusMethodNotAllowed)
		return
	}
	if !p.Allowed(r.Host) {
		p.log.Warn("the tunnel proxy refused a host", "host", r.Host)
		http.Error(w, "this proxy only tunnels to "+allowed, http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dialWait)
	defer cancel()
	stream, err := p.dial(ctx)
	if err != nil {
		p.log.Error("the tunnel did not open a stream", "host", r.Host, "error", err)
		http.Error(w, "the tunnel did not open: "+err.Error(), http.StatusBadGateway)
		return
	}
	p.relay(w, r.Host, stream)
}

// relay answers 200 and copies the bytes both ways until one side ends.
func (p *Proxy) relay(w http.ResponseWriter, host string, stream io.ReadWriteCloser) {
	defer stream.Close()
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.log.Error("the tunnel proxy cannot take over the connection", "error", err)
		http.Error(w, "the proxy cannot tunnel this connection", http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	// The server may leave the deadline of the request header on the connection.
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return
	}
	if !p.track(stream) {
		return
	}
	defer p.untrack(stream)
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	started := time.Now()
	var sent, received int64
	var copies sync.WaitGroup
	// The buffer may hold the first bytes of the client, such as its TLS hello.
	copies.Go(func() {
		sent, _ = io.Copy(stream, buffered.Reader)
		stream.Close()
		conn.Close()
	})
	copies.Go(func() {
		received, _ = io.Copy(conn, stream)
		stream.Close()
		conn.Close()
	})
	copies.Wait()
	p.log.Info("the tunnel proxy closed a stream", "host", host, "sent", sent,
		"received", received, "duration", time.Since(started).Round(time.Millisecond).String())
}

func (p *Proxy) track(stream io.Closer) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.streams[stream] = struct{}{}
	return true
}

func (p *Proxy) untrack(stream io.Closer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.streams, stream)
}

func (p *Proxy) closeStreams() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for stream := range p.streams {
		stream.Close()
	}
}
