package tunnelproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	dashboard = "src-test.example.test"
	keycloak  = "src-test-idp.example.test"
)

// echoDial opens an in-memory stream that sends back what it gets, and counts the dials.
type echoDial struct{ count atomic.Int32 }

func (d *echoDial) dial(context.Context) (io.ReadWriteCloser, error) {
	d.count.Add(1)
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		io.Copy(server, server)
	}()
	return client, nil
}

func TestNormalizedHostsOnPort443AreAllowed(t *testing.T) {
	proxy, err := New([]string{dashboard, "SRC-Test-IdP.Example.Test."}, (&echoDial{}).dial, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, authority := range []string{dashboard + ":443", "SRC-TEST.example.test.:443",
		keycloak + ":443"} {
		if !proxy.Allowed(authority) {
			t.Errorf("Allowed(%q) = false, want true", authority)
		}
	}
	for _, authority := range []string{dashboard, dashboard + ":80", dashboard + ":8443",
		"evil.example.test:443", "test.example.test:443", "10.0.0.5:443",
		dashboard + ".evil.test:443", "[::1]:443", ":443"} {
		if proxy.Allowed(authority) {
			t.Errorf("Allowed(%q) = true, want false", authority)
		}
	}
}

func TestNewRefusesWhatIsNotAHostName(t *testing.T) {
	dial := (&echoDial{}).dial
	for _, hosts := range [][]string{nil, {""}, {"src.example.test:443"},
		{"https://src.example.test"}, {"a b"}} {
		if _, err := New(hosts, dial, nil); err == nil {
			t.Errorf("New(%q) succeeded", hosts)
		}
	}
	if _, err := New([]string{dashboard}, nil, nil); err == nil {
		t.Error("New without a dial succeeded")
	}
}

func TestACONNECTToAnAllowedHostTunnelsBothWays(t *testing.T) {
	dial := &echoDial{}
	addr := serve(t, dial.dial)
	conn, reader := connect(t, addr, dashboard+":443")
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(reader, got); err != nil || string(got) != "hello" {
		t.Fatalf("read %q, %v through the tunnel; want hello", got, err)
	}
	if dial.count.Load() != 1 {
		t.Fatalf("%d dials, want 1", dial.count.Load())
	}
}

// The bytes that a client sends right after its CONNECT, before the answer, still arrive.
func TestBytesRightAfterTheCONNECTArrive(t *testing.T) {
	addr := serve(t, (&echoDial{}).dial)
	conn := dialTCP(t, addr)
	fmt.Fprintf(conn, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\nearly", keycloak, keycloak)
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %v, %v", response, err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(reader, got); err != nil || string(got) != "early" {
		t.Fatalf("read %q, %v; want the early bytes", got, err)
	}
}

func TestOtherHostsAndOtherMethodsAreRefusedBeforeAnyDial(t *testing.T) {
	dial := &echoDial{}
	addr := serve(t, dial.dial)
	cases := []struct {
		request string
		status  int
	}{
		{"CONNECT evil.example.test:443 HTTP/1.1\r\nHost: evil.example.test:443\r\n\r\n",
			http.StatusForbidden},
		{"CONNECT " + dashboard + ":22 HTTP/1.1\r\nHost: " + dashboard + ":22\r\n\r\n",
			http.StatusForbidden},
		{"CONNECT 127.0.0.1:443 HTTP/1.1\r\nHost: 127.0.0.1:443\r\n\r\n", http.StatusForbidden},
		{"GET http://" + dashboard + "/ HTTP/1.1\r\nHost: " + dashboard + "\r\n\r\n",
			http.StatusMethodNotAllowed},
		{"GET / HTTP/1.1\r\nHost: " + dashboard + "\r\n\r\n", http.StatusMethodNotAllowed},
	}
	for _, c := range cases {
		conn := dialTCP(t, addr)
		io.WriteString(conn, c.request)
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || response.StatusCode != c.status {
			t.Errorf("%q answered %v, %v; want %d", c.request, response, err, c.status)
			continue
		}
		body, _ := io.ReadAll(response.Body)
		if !strings.Contains(string(body), "https://"+dashboard) {
			t.Errorf("the refusal %q does not name the allowed hosts", body)
		}
	}
	if n := dial.count.Load(); n != 0 {
		t.Fatalf("%d dials for refused requests, want none", n)
	}
}

func TestAFailedDialAnswers502WithTheReason(t *testing.T) {
	addr := serve(t, func(context.Context) (io.ReadWriteCloser, error) {
		return nil, errors.New("IAP refused: the person lacks the role")
	})
	conn := dialTCP(t, addr)
	fmt.Fprintf(conn, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", dashboard, dashboard)
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || response.StatusCode != http.StatusBadGateway {
		t.Fatalf("CONNECT answered %v, %v; want 502", response, err)
	}
	body, _ := io.ReadAll(response.Body)
	if !strings.Contains(string(body), "lacks the role") {
		t.Fatalf("the answer %q does not say why", body)
	}
}

func TestTheEndOfTheContextClosesOpenStreams(t *testing.T) {
	proxy, err := New([]string{dashboard}, (&echoDial{}).dial, nil)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- proxy.Serve(ctx, listener) }()
	conn, reader := connect(t, listener.Addr().String(), dashboard+":443")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve after the end of its context = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return")
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("the stream is still open after the end of the context")
	}
}

// serve runs a proxy for the dashboard and Keycloak on a loopback port.
func serve(t *testing.T, dial Dial) string {
	t.Helper()
	proxy, err := New([]string{dashboard, keycloak}, dial, nil)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		proxy.Serve(ctx, listener)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return listener.Addr().String()
}

func dialTCP(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	t.Cleanup(func() { conn.Close() })
	return conn
}

// connect sends a CONNECT and checks the answer 200.
func connect(t *testing.T, addr, authority string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn := dialTCP(t, addr)
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", authority, authority)
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT %s answered %v, %v; want 200", authority, response, err)
	}
	return conn, reader
}
