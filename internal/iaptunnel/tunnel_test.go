package iaptunnel_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/iaptunnel"
	"github.com/statik/site-reliability-clanker/internal/iaptunnel/iaptunneltest"
)

var target = iaptunnel.Target{Project: "fixture-project", Zone: "us-central1-a",
	Instance: "core-1", Interface: "nic0", Port: 8443}

// tokens is a token source whose token a test can change.
type tokens struct{ value atomic.Value }

func newTokens(token string) *tokens {
	ts := &tokens{}
	ts.value.Store(token)
	return ts
}

func (ts *tokens) Token() (*oauth2.Token, error) {
	return &oauth2.Token{AccessToken: ts.value.Load().(string)}, nil
}

// listen serves each connection on a loopback port with serve.
func listen(t *testing.T, serve func(net.Conn)) string {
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
			go serve(conn)
		}
	}()
	return listener.Addr().String()
}

func echo(conn net.Conn) {
	defer conn.Close()
	io.Copy(conn, conn)
}

// start serves a relay whose target is backend, and returns a dialer for it.
func start(t *testing.T, backend string, token string) (*iaptunneltest.Relay,
	*iaptunnel.Dialer) {
	t.Helper()
	relay := iaptunneltest.Start(t, &iaptunneltest.Relay{
		Backends: map[iaptunnel.Target]string{target: backend}}, token)
	return relay, &iaptunnel.Dialer{Tokens: newTokens(token), URL: relay.URL(),
		ReconnectFor: 5 * time.Second}
}

func dial(t *testing.T, d *iaptunnel.Dialer) *iaptunnel.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := d.Dial(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestHandshakeCarriesTheTargetTheTokenAndTheOriginOfGcloud(t *testing.T) {
	relay, dialer := start(t, listen(t, echo), "token-1")
	roundTrip(t, dial(t, dialer), "hello")
	handshakes := relay.Handshakes()
	if len(handshakes) != 1 || handshakes[0].Endpoint != "connect" {
		t.Fatalf("handshakes %+v, want one connect", handshakes)
	}
	want := map[string]string{"project": "fixture-project", "zone": "us-central1-a",
		"instance": "core-1", "interface": "nic0", "port": "8443", "newWebsocket": "True"}
	for key, value := range want {
		if got := handshakes[0].Query.Get(key); got != value {
			t.Errorf("query %s = %q, want %q", key, got, value)
		}
	}
	headers := map[string]string{"Authorization": "Bearer token-1",
		"Origin": "bot:iap-tunneler", "Sec-WebSocket-Protocol": "relay.tunnel.cloudproxy.app",
		"User-Agent": "clanker"}
	for key, value := range headers {
		if got := handshakes[0].Header.Get(key); got != value {
			t.Errorf("header %s = %q, want %q", key, got, value)
		}
	}
}

func TestDataGoesBothWaysAndTheClientAcknowledgesIt(t *testing.T) {
	const size = 1 << 20
	fromBackend := random(t, size)
	fromClient := make(chan []byte, 1)
	// The backend keeps its connection until the test ends: the relay forgets a session
	// whose backend closed, and with it the acknowledgements of the client.
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	backend := listen(t, func(conn net.Conn) {
		defer conn.Close()
		go conn.Write(fromBackend)
		got := make([]byte, size)
		io.ReadFull(conn, got)
		fromClient <- got
		<-hold
	})
	relay, dialer := start(t, backend, "")
	conn := dial(t, dialer)
	sent := random(t, size)
	go conn.Write(sent)
	got := make([]byte, size)
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, fromBackend) {
		t.Fatalf("the bytes of the backend did not arrive whole: %v", err)
	}
	if !bytes.Equal(<-fromClient, sent) {
		t.Fatal("the bytes of the client did not arrive whole")
	}
	waitFor(t, "the client acknowledges every byte", func() bool {
		acks := relay.ClientAcks()
		return len(acks) == 1 && acks[0] == size
	})
}

// The relay sends no more than its window before an ACK, so a client that acknowledged
// only once a second would need minutes for this.
func TestALargeTransferKeepsEveryByte(t *testing.T) {
	const size = 32 << 20
	_, dialer := start(t, listen(t, echo), "")
	conn := dial(t, dialer)
	sent := random(t, size)
	go func() {
		for chunk := range slices(sent, 100_000) {
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	}()
	hash := sha256.New()
	start := time.Now()
	if _, err := io.CopyN(hash, conn, size); err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256(sent); !bytes.Equal(hash.Sum(nil), want[:]) {
		t.Fatal("the echo of 32 MiB differs from what was sent")
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("32 MiB took %s: the client does not acknowledge in time", elapsed)
	}
}

func TestAStreamReconnectsAfterDropsAndLosesNoByte(t *testing.T) {
	const size = 4 << 20
	relay, dialer := start(t, listen(t, echo), "")
	conn := dial(t, dialer)
	sent := random(t, size)
	var drops sync.WaitGroup
	drops.Go(func() { writeWithDrops(conn, sent, relay) })
	got := make([]byte, size)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	drops.Wait()
	if !bytes.Equal(got, sent) {
		t.Fatal("the echo after the drops differs from what was sent")
	}
	handshakes := relay.Handshakes()
	if handshakes[0].Endpoint != "connect" || len(handshakes) < 4 {
		t.Fatalf("%d handshakes, want one connect and at least 3 reconnects", len(handshakes))
	}
	for _, h := range handshakes[1:] {
		if !isReconnect(h) {
			t.Fatalf("a handshake after the connect is %+v, want a reconnect", h)
		}
	}
}

// writeWithDrops writes data and drops the WebSocket of the relay after each MiB.
func writeWithDrops(conn *iaptunnel.Conn, data []byte, relay *iaptunneltest.Relay) {
	written := 0
	for chunk := range slices(data, 50_000) {
		if _, err := conn.Write(chunk); err != nil {
			return
		}
		written += len(chunk)
		if written%(1<<20) < len(chunk) {
			dropAndWait(relay)
		}
	}
}

// dropAndWait drops a live WebSocket of the relay and waits for the reconnect, so that each
// drop breaks a WebSocket: a drop during a reconnect would find none.
func dropAndWait(relay *iaptunneltest.Relay) {
	deadline := time.Now().Add(10 * time.Second)
	before := len(relay.Handshakes())
	for relay.Drop() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	for len(relay.Handshakes()) == before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
}

// isReconnect says whether a handshake is a reconnect of a session of the target, as
// gcloud makes it: the session, the count of the bytes received and the zone.
func isReconnect(h iaptunneltest.Handshake) bool {
	return h.Endpoint == "reconnect" && h.Query.Get("sid") != "" &&
		h.Query.Get("zone") == target.Zone && h.Query.Get("ack") != ""
}

func TestCode4004ReconnectsWithANewToken(t *testing.T) {
	relay, dialer := start(t, listen(t, echo), "token-1")
	conn := dial(t, dialer)
	roundTrip(t, conn, "before")
	relay.SetToken("token-2")
	dialer.Tokens.(*tokens).value.Store("token-2")
	relay.Reauth()
	roundTrip(t, conn, "after")
	last := relay.Handshakes()[len(relay.Handshakes())-1]
	if last.Endpoint != "reconnect" || last.Header.Get("Authorization") != "Bearer token-2" {
		t.Fatalf("the last handshake %s carried %q, want a reconnect with token-2",
			last.Endpoint, last.Header.Get("Authorization"))
	}
}

func TestAWrongTokenFailsAtOnceAndNamesTheRole(t *testing.T) {
	relay, dialer := start(t, listen(t, echo), "token-1")
	dialer.Tokens = newTokens("someone-else")
	_, err := dialer.Dial(t.Context(), target)
	var refused *iaptunnel.HandshakeError
	if !errors.As(err, &refused) || refused.Status != 401 ||
		!strings.Contains(err.Error(), "roles/iap.tunnelResourceAccessor") {
		t.Fatalf("Dial with a wrong token = %v, want HTTP 401 that names the role", err)
	}
	if n := len(relay.Handshakes()); n != 1 {
		t.Fatalf("%d handshakes, want 1: a refusal is not retried", n)
	}
}

func TestRefusalsOfTheServiceExplainThemselves(t *testing.T) {
	backend := listen(t, echo)
	cases := []struct {
		name   string
		relay  *iaptunneltest.Relay
		code   int
		advice string
	}{
		{"no instance", &iaptunneltest.Relay{}, 4047, "does not exist"},
		{"port closed", &iaptunneltest.Relay{Backends: map[iaptunnel.Target]string{
			target: "127.0.0.1:1"}}, 4003, "35.235.240.0/20"},
		{"not authorized", &iaptunneltest.Relay{Refuse: 4033,
			Backends: map[iaptunnel.Target]string{target: backend}}, 4033,
			"roles/iap.tunnelResourceAccessor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			relay := iaptunneltest.Start(t, c.relay, "")
			dialer := &iaptunnel.Dialer{Tokens: newTokens("t"), URL: relay.URL()}
			_, err := dialer.Dial(t.Context(), target)
			var refused *iaptunnel.CloseError
			if !errors.As(err, &refused) || refused.Code != c.code ||
				!strings.Contains(err.Error(), c.advice) {
				t.Fatalf("Dial = %v, want the close code %d with %q", err, c.code, c.advice)
			}
		})
	}
}

func TestTheBackendClosingEndsTheStreamAfterItsBytes(t *testing.T) {
	_, dialer := start(t, listen(t, func(conn net.Conn) {
		conn.Write([]byte("bye"))
		conn.Close()
	}), "")
	conn := dial(t, dialer)
	got, err := io.ReadAll(conn)
	if err != nil || string(got) != "bye" {
		t.Fatalf("ReadAll = %q, %v; want bye and io.EOF", got, err)
	}
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("Write after the end succeeded")
	}
}

func TestCloseClosesTheConnectionToTheBackend(t *testing.T) {
	closed := make(chan struct{})
	_, dialer := start(t, listen(t, func(conn net.Conn) {
		io.Copy(io.Discard, conn)
		close(closed)
	}), "")
	conn := dial(t, dialer)
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the backend still has its connection after Close")
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("Read after Close succeeded")
	}
}

func TestAReconnectThatTheServiceRefusesEndsTheStream(t *testing.T) {
	relay, dialer := start(t, listen(t, echo), "token-1")
	conn := dial(t, dialer)
	roundTrip(t, conn, "before")
	relay.SetToken("token-2")
	relay.Drop()
	_, err := io.ReadAll(conn)
	var refused *iaptunnel.HandshakeError
	if !errors.As(err, &refused) || refused.Status != 401 {
		t.Fatalf("Read after a refused reconnect = %v, want HTTP 401", err)
	}
}

func roundTrip(t *testing.T, conn *iaptunnel.Conn, text string) {
	t.Helper()
	if _, err := conn.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(text))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != text {
		t.Fatalf("read %q, %v; want the echo %q", got, err, text)
	}
}

func random(t *testing.T, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

// slices yields data in chunks of size bytes.
func slices(data []byte, size int) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for len(data) > 0 {
			n := min(size, len(data))
			if !yield(data[:n]) {
				return
			}
			data = data[n:]
		}
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
