package tcprelay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFromEnvIsOffUnlessBothAreSet(t *testing.T) {
	cases := []struct {
		name, addr, target string
		missing            string
	}{
		{"neither", "", "", ""},
		{"only the address", "0.0.0.0:8443", "", TargetEnv},
		{"only the target", "", "10.0.0.5:443", AddrEnv},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			relay, err := FromEnv(env(c.addr, c.target))
			if relay != nil {
				t.Fatalf("FromEnv = %+v, want no relay", relay)
			}
			if c.missing == "" {
				if err != nil {
					t.Fatalf("FromEnv with neither setting = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, ErrIncomplete) || !strings.Contains(err.Error(), c.missing) {
				t.Fatalf("FromEnv = %v, want ErrIncomplete that names %s", err, c.missing)
			}
		})
	}
}

func TestFromEnvRefusesAddressesThatAreNotAHostAndAPort(t *testing.T) {
	cases := []struct{ addr, target, want string }{
		{"8443", "10.0.0.5:443", AddrEnv},
		{"0.0.0.0:http", "10.0.0.5:443", AddrEnv},
		{"0.0.0.0:8443", "10.0.0.5", TargetEnv},
		{"0.0.0.0:8443", ":443", TargetEnv},
		{"0.0.0.0:8443", "10.0.0.5:0", TargetEnv},
		{"0.0.0.0:8443", "10.0.0.5:70000", TargetEnv},
	}
	for _, c := range cases {
		relay, err := FromEnv(env(c.addr, c.target))
		if relay != nil || !invalidSetting(err, c.want) {
			t.Errorf("FromEnv(%q, %q) = %v, %v; want an error that names %s", c.addr,
				c.target, relay, err, c.want)
		}
	}
	relay, err := FromEnv(env("0.0.0.0:8443", "lb.internal:443"))
	if err != nil || relay.Addr != "0.0.0.0:8443" || relay.Target != "lb.internal:443" {
		t.Fatalf("FromEnv with both settings = %+v, %v", relay, err)
	}
}

// The relay does not read the stream: whatever the client sends, even a request for
// another host, goes to the one target.
func TestTheRelayForwardsEveryConnectionToItsOneTarget(t *testing.T) {
	received := make(chan string, 1)
	target := serve(t, func(conn net.Conn) {
		defer conn.Close()
		line := make([]byte, 64)
		n, _ := conn.Read(line)
		received <- string(line[:n])
		conn.Write([]byte("from the target"))
	})
	logs := &lines{}
	addr := start(t, &Relay{Target: target, Log: logs.logger()})
	conn := dial(t, addr)
	conn.Write([]byte("CONNECT elsewhere.example:22 HTTP/1.1\r\n\r\n"))
	if got := <-received; !strings.HasPrefix(got, "CONNECT elsewhere") {
		t.Fatalf("the target received %q", got)
	}
	reply, err := io.ReadAll(conn)
	if err != nil || string(reply) != "from the target" {
		t.Fatalf("the client read %q, %v", reply, err)
	}
	conn.Close()
	logs.waitFor(t, `msg="the relay closed a connection"`, "sent=41", "received=15")
}

// A client that ends its side still gets the whole answer, as an HTTP client that closes
// its write side after the request does.
func TestTheEndOfOneSideLetsTheOtherSideFinish(t *testing.T) {
	target := serve(t, func(conn net.Conn) {
		defer conn.Close()
		request, _ := io.ReadAll(conn)
		conn.Write(append([]byte("answer to "), request...))
	})
	addr := start(t, &Relay{Target: target})
	conn := dial(t, addr)
	conn.Write([]byte("question"))
	conn.(*net.TCPConn).CloseWrite()
	reply, err := io.ReadAll(conn)
	if err != nil || string(reply) != "answer to question" {
		t.Fatalf("the client read %q, %v", reply, err)
	}
}

func TestTheRelayClosesConnectionsBeyondItsLimit(t *testing.T) {
	release := make(chan struct{})
	target := serve(t, func(conn net.Conn) {
		defer conn.Close()
		conn.Write([]byte("hello"))
		<-release
	})
	logs := &lines{}
	addr := start(t, &Relay{Target: target, MaxConns: 2, Log: logs.logger()})
	first, second := dial(t, addr), dial(t, addr)
	readHello(t, first)
	readHello(t, second)
	third := dial(t, addr)
	third.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := third.Read(make([]byte, 5)); n != 0 || err == nil {
		t.Fatalf("the third connection read %d bytes, %v; want it closed", n, err)
	}
	logs.waitFor(t, "the relay refused a connection", "max_conns=2")
	first.Close()
	close(release)
	logs.waitFor(t, `msg="the relay closed a connection"`)
	// The slot of a connection frees just after its line, so a dial can come too early.
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn := dial(t, addr)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		got := make([]byte, 5)
		if _, err := io.ReadFull(conn, got); err == nil && string(got) == "hello" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no connection got through after one closed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAnIdleConnectionEnds(t *testing.T) {
	target := serve(t, func(conn net.Conn) {
		defer conn.Close()
		io.Copy(io.Discard, conn)
	})
	logs := &lines{}
	addr := start(t, &Relay{Target: target, IdleTimeout: 200 * time.Millisecond,
		Log: logs.logger()})
	conn := dial(t, addr)
	started := time.Now()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("an idle connection got a byte")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the idle connection ended after %s, want about 200ms", elapsed)
	}
	logs.waitFor(t, "idle_timeout=true")
}

// Bytes in one direction keep the connection open, though the other direction is quiet
// for longer than the idle timeout.
func TestTrafficOneWayKeepsTheConnectionOpen(t *testing.T) {
	target := serve(t, func(conn net.Conn) {
		defer conn.Close()
		for range 10 {
			if _, err := conn.Write([]byte("tick")); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	addr := start(t, &Relay{Target: target, IdleTimeout: 300 * time.Millisecond})
	conn := dial(t, addr)
	got, err := io.ReadAll(conn)
	if err != nil || len(got) != 40 {
		t.Fatalf("read %d bytes over a second, %v; want all 40", len(got), err)
	}
}

func TestATargetThatDoesNotAnswerClosesTheClient(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	listener.Close()
	logs := &lines{}
	addr := start(t, &Relay{Target: closed, Log: logs.logger()})
	conn := dial(t, addr)
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("read %d bytes, %v; want the connection closed", n, err)
	}
	logs.waitFor(t, "the relay did not reach its target", "target="+closed)
}

func TestStopClosesTheOpenConnections(t *testing.T) {
	target := serve(t, func(conn net.Conn) {
		defer conn.Close()
		io.Copy(conn, conn)
	})
	relay := &Relay{Addr: "127.0.0.1:0", Target: target}
	listener, err := net.Listen("tcp", relay.Addr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		relay.Serve(ctx, listener)
	}()
	conn := dial(t, listener.Addr().String())
	conn.Write([]byte("x"))
	readExactly(t, conn, "x")
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after the end of its context")
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("the connection is still open after the stop")
	}
}

func TestStartRefusesAnAddressInUse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	relay := &Relay{Addr: listener.Addr().String(), Target: "127.0.0.1:1"}
	if _, err := relay.Start(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "cannot listen") {
		t.Fatalf("Start on a used port = %v, want an error", err)
	}
}

// invalidSetting says whether err refuses the value of the setting name.
func invalidSetting(err error, name string) bool {
	return err != nil && !errors.Is(err, ErrIncomplete) && strings.Contains(err.Error(), name)
}

func env(addr, target string) func(string) string {
	return func(name string) string {
		return map[string]string{AddrEnv: addr, TargetEnv: target}[name]
	}
}

// start runs relay on a loopback port for the time of the test and returns its address.
func start(t *testing.T, relay *Relay) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		relay.Serve(ctx, listener)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return listener.Addr().String()
}

// serve serves each connection on a loopback port with handle.
func serve(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go handle(conn)
		}
	}()
	return listener.Addr().String()
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func readHello(t *testing.T, conn net.Conn) {
	t.Helper()
	readExactly(t, conn, "hello")
}

func readExactly(t *testing.T, conn net.Conn, want string) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != want {
		t.Fatalf("read %q, %v; want %q", got, err, want)
	}
	conn.SetReadDeadline(time.Time{})
}

// lines collects the log lines of a relay.
type lines struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lines) logger() *slog.Logger { return slog.New(slog.NewTextHandler(l, nil)) }

// waitFor waits for a line that has each of parts.
func (l *lines) waitFor(t *testing.T, parts ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		text := l.text.String()
		l.mu.Unlock()
		for line := range strings.SplitSeq(text, "\n") {
			if containsAll(line, parts) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t.Fatalf("no log line has %q; the log is:\n%s", parts, l.text.String())
}

func containsAll(line string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(line, part) {
			return false
		}
	}
	return true
}
