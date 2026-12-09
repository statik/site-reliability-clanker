// This file ports the client of the tunnel subprotocol from
// googlecloudsdk/api_lib/compute/iap_tunnel_websocket.py,
// iap_tunnel_websocket_helper.py and iap_tunnel_websocket_utils.py of the Google Cloud CLI
// 575.0.0.
//
//	Copyright 2018 Google LLC. All Rights Reserved.
//	Licensed under the Apache License, Version 2.0 (the "License"); you may not use this
//	file except in compliance with the License. You may obtain a copy of the License at
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Changes: rewritten in Go for S.R.C. (2026) on github.com/coder/websocket, as an
// io.ReadWriteCloser with goroutines in place of threads and queues. The connect and
// reconnect addresses, the headers, the acknowledgements, the resend after a reconnect and
// the handling of close code 4004 follow gcloud. The reconnect gives up after
// Dialer.ReconnectFor, one minute by default, where gcloud tries for 15 minutes.

// Package iaptunnel opens a TCP stream to a port of a Compute Engine instance through the
// TCP forwarding of Identity-Aware Proxy, as `gcloud compute start-iap-tunnel` does, with no
// gcloud. Each Dial is one stream: one WebSocket session of the service, which the client
// reconnects when the network drops it.
//
// The service only reaches an instance by name, zone and network interface, never a load
// balancer, and only from 35.235.240.0/20, which a firewall rule must admit to the port. The
// person needs the role roles/iap.tunnelResourceAccessor, whose condition can name the port.
package iaptunnel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/oauth2"
)

const (
	// openWait bounds a handshake and the wait for its first frame, as in gcloud.
	openWait = time.Minute
	// ackAfter is how many unacknowledged bytes the client lets the service send before it
	// acknowledges them at once: twice the largest frame, as in gcloud.
	ackAfter = 2 * MaxData
	// ackEvery acknowledges the rest while the stream is idle.
	ackEvery = time.Second
	// readLimit is the largest message that the client reads. gcloud sends DATA frames of
	// at most MaxData bytes, and the service is expected to do the same; the limit leaves
	// room, because a message above it ends the stream.
	readLimit = 1 << 20
	// The waits between reconnects double from firstRetryWait up to maxRetryWait.
	firstRetryWait      = 500 * time.Millisecond
	maxRetryWait        = 10 * time.Second
	defaultReconnectFor = time.Minute
	defaultInterface    = "nic0"
	userAgent           = "clanker"
)

// Target is the port of an instance that a tunnel reaches.
type Target struct {
	Project  string
	Zone     string
	Instance string
	// Interface is the network interface of the instance, "nic0" when empty.
	Interface string
	Port      int
}

func (t Target) check() error {
	if t.Project == "" || t.Zone == "" || t.Instance == "" {
		return fmt.Errorf("a tunnel needs a project, a zone and an instance, not %+v", t)
	}
	if t.Port < 1 || t.Port > 65535 {
		return fmt.Errorf("the port %d of the tunnel is not 1 to 65535", t.Port)
	}
	return nil
}

func (t Target) iface() string {
	if t.Interface == "" {
		return defaultInterface
	}
	return t.Interface
}

// Dialer opens tunnels.
type Dialer struct {
	// Tokens gives the access token of each connect and reconnect. It needs the scope
	// https://www.googleapis.com/auth/cloud-platform.
	Tokens oauth2.TokenSource
	// URL is the base address of the service, DefaultURL when empty.
	URL string
	// HTTPClient makes the handshakes, http.DefaultClient when nil.
	HTTPClient *http.Client
	// ReconnectFor is how long a dropped stream tries to reconnect, one minute when 0.
	ReconnectFor time.Duration
}

// Dial opens a stream to the port of the target. ctx bounds the opening only.
func (d *Dialer) Dial(ctx context.Context, target Target) (*Conn, error) {
	if d.Tokens == nil {
		return nil, errors.New("the IAP tunnel has no Google credentials")
	}
	if err := target.check(); err != nil {
		return nil, err
	}
	query := url.Values{"project": {target.Project}, "port": {strconv.Itoa(target.Port)},
		"newWebsocket": {"True"}, "zone": {target.Zone}, "instance": {target.Instance},
		"interface": {target.iface()}}
	ws, frame, err := d.open(ctx, d.address("connect", query), target.Port)
	if err == nil && frame.Tag != TagConnectSuccessSID {
		ws.CloseNow()
		err = fmt.Errorf("the service began with the frame %#04x, not CONNECT_SUCCESS_SID",
			frame.Tag)
	}
	if err != nil {
		return nil, fmt.Errorf("open the IAP tunnel to port %d of the instance %s: %w",
			target.Port, target.Instance, err)
	}
	return newConn(d, target, ws, frame.Data), nil
}

func (d *Dialer) address(endpoint string, query url.Values) string {
	base := d.URL
	if base == "" {
		base = DefaultURL
	}
	return strings.TrimSuffix(base, "/") + "/" + endpoint + "?" + query.Encode()
}

// open makes a handshake and reads the first frame, which says that the service connected
// to the instance.
func (d *Dialer) open(ctx context.Context, address string, port int) (*websocket.Conn, Frame,
	error) {
	token, err := d.Tokens.Token()
	if err != nil {
		return nil, Frame{}, fatal(fmt.Errorf("get the Google access token: %w", err))
	}
	ctx, cancel := context.WithTimeout(ctx, openWait)
	defer cancel()
	header := http.Header{"Authorization": {token.Type() + " " + token.AccessToken},
		"Origin": {Origin}, "User-Agent": {userAgent}}
	ws, response, err := websocket.Dial(ctx, address, &websocket.DialOptions{
		HTTPClient: d.HTTPClient, HTTPHeader: header, Subprotocols: []string{Subprotocol}})
	if err != nil {
		if response != nil && response.StatusCode != http.StatusSwitchingProtocols {
			return nil, Frame{}, &HandshakeError{Status: response.StatusCode, Port: port}
		}
		return nil, Frame{}, err
	}
	if ws.Subprotocol() != Subprotocol {
		ws.CloseNow()
		return nil, Frame{}, fatal(fmt.Errorf("the service did not accept the subprotocol %s",
			Subprotocol))
	}
	ws.SetReadLimit(readLimit)
	_, message, err := ws.Read(ctx)
	if err != nil {
		ws.CloseNow()
		return nil, Frame{}, closeError(err, port)
	}
	frame, err := Decode(message)
	if err != nil {
		ws.CloseNow()
		return nil, Frame{}, fatal(err)
	}
	return ws, frame, nil
}

// Conn is one stream through a tunnel. Write sends DATA frames and keeps their bytes until
// the service acknowledges them, so that a reconnect sends them again. A read loop hands
// the DATA frames of the service to Read, acknowledges them, and reconnects when the
// network drops the WebSocket.
type Conn struct {
	dialer *Dialer
	target Target
	sid    []byte
	// ctx ends with Close.
	ctx    context.Context
	cancel context.CancelFunc
	// The read loop writes the bytes of the service into the pipe, so a slow reader holds
	// the service back.
	reader *io.PipeReader
	writer *io.PipeWriter
	ackNow chan struct{}

	// sendMu keeps the frames of Write and of a resend in order.
	sendMu sync.Mutex

	mu sync.Mutex
	// changed wakes the writers that wait for a reconnect.
	changed *sync.Cond
	// ws is the WebSocket of the session, nil during a reconnect.
	ws *websocket.Conn
	// err is why the stream ended, nil while it is open.
	err error
	// unconfirmed holds the bytes that the service did not acknowledge yet.
	unconfirmed [][]byte
	confirmed   uint64
	// received counts the bytes of the service that Read got, and acked the bytes of the
	// last ACK frame.
	received uint64
	acked    uint64
}

func newConn(d *Dialer, target Target, ws *websocket.Conn, sid []byte) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	reader, writer := io.Pipe()
	c := &Conn{dialer: d, target: target, sid: bytes.Clone(sid), ctx: ctx, cancel: cancel,
		reader: reader, writer: writer, ackNow: make(chan struct{}, 1), ws: ws}
	c.changed = sync.NewCond(&c.mu)
	go c.readLoop()
	go c.ackLoop()
	return c
}

// Read reads the bytes that the instance sent. It returns io.EOF when the service closed
// the stream normally.
func (c *Conn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// Write sends p in DATA frames. During a reconnect it waits for the new WebSocket.
func (c *Conn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		size := min(len(p), MaxData)
		if err := c.send(bytes.Clone(p[:size])); err != nil {
			return written, err
		}
		written += size
		p = p[size:]
	}
	return written, nil
}

// send sends one DATA frame. A frame that the WebSocket fails to send stays unconfirmed:
// the read loop sees the drop, reconnects and sends it again.
func (c *Conn) send(data []byte) error {
	for {
		if err := c.waitOpen(); err != nil {
			return err
		}
		c.sendMu.Lock()
		c.mu.Lock()
		ws, err := c.ws, c.err
		if ws != nil && err == nil {
			c.unconfirmed = append(c.unconfirmed, data)
		}
		c.mu.Unlock()
		if err != nil || ws == nil {
			c.sendMu.Unlock()
			continue
		}
		// An error here is a drop, which the read loop handles.
		_ = ws.Write(c.ctx, websocket.MessageBinary, Frame{Tag: TagData, Data: data}.Encode())
		c.sendMu.Unlock()
		return nil
	}
}

// waitOpen waits until the stream has a WebSocket or has ended.
func (c *Conn) waitOpen() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.ws == nil && c.err == nil {
		c.changed.Wait()
	}
	return c.err
}

// Close ends the stream. It sends a close frame, so that the service closes the connection
// to the instance at once.
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return nil
	}
	c.err = net.ErrClosed
	ws := c.ws
	c.changed.Broadcast()
	c.mu.Unlock()
	if ws != nil {
		// The service may be gone already; the stream ends either way.
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}
	c.cancel()
	return c.reader.Close()
}

// readLoop reads the frames of the service until the stream ends.
func (c *Conn) readLoop() {
	for {
		c.mu.Lock()
		ws := c.ws
		c.mu.Unlock()
		if ws == nil {
			return
		}
		_, message, err := ws.Read(c.ctx)
		if err == nil {
			err = c.handle(message)
		} else if c.ctx.Err() == nil {
			err = c.afterDrop(ws, err)
		}
		if err != nil {
			c.end(err)
			return
		}
	}
}

// handle reads one frame of the service.
func (c *Conn) handle(message []byte) error {
	frame, err := Decode(message)
	if err != nil {
		return err
	}
	switch frame.Tag {
	case TagData:
		if _, err := c.writer.Write(frame.Data); err != nil {
			return err
		}
		c.mu.Lock()
		c.received += uint64(len(frame.Data))
		due := c.received-c.acked > ackAfter
		c.mu.Unlock()
		if due {
			select {
			case c.ackNow <- struct{}{}:
			default:
			}
		}
	case TagAck:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.confirm(frame.Ack)
	case TagConnectSuccessSID, TagReconnectSuccessAck:
		return fmt.Errorf("the service sent the frame %#04x after the stream opened",
			frame.Tag)
	}
	return nil
}

// confirm drops the bytes that the service acknowledged: ack counts every byte that it
// received. The caller holds mu.
func (c *Conn) confirm(ack uint64) error {
	if ack < c.confirmed {
		return fmt.Errorf("the service acknowledged %d bytes after %d", ack, c.confirmed)
	}
	for c.confirmed < ack && len(c.unconfirmed) > 0 {
		chunk := c.unconfirmed[0]
		if left := ack - c.confirmed; uint64(len(chunk)) > left {
			c.unconfirmed[0] = chunk[left:]
			c.confirmed = ack
		} else {
			c.unconfirmed = c.unconfirmed[1:]
			c.confirmed += uint64(len(chunk))
		}
	}
	if c.confirmed < ack {
		return fmt.Errorf("the service acknowledged %d bytes, more than the %d sent", ack,
			c.confirmed)
	}
	return nil
}

// ackLoop acknowledges the bytes of the service: at once after ackAfter of them, else
// every ackEvery.
func (c *Conn) ackLoop() {
	ticker := time.NewTicker(ackEvery)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
		case <-c.ackNow:
		}
		c.sendAck()
	}
}

func (c *Conn) sendAck() {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.mu.Lock()
	ws, received := c.ws, c.received
	due := received > c.acked
	c.mu.Unlock()
	if ws == nil || !due {
		return
	}
	if ws.Write(c.ctx, websocket.MessageBinary, Frame{Tag: TagAck, Ack: received}.Encode()) !=
		nil {
		return
	}
	c.mu.Lock()
	c.acked = max(c.acked, received)
	c.mu.Unlock()
}

// end ends the stream with err: Read returns it, or io.EOF for a normal close.
func (c *Conn) end(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	ws := c.ws
	c.ws = nil
	c.changed.Broadcast()
	c.mu.Unlock()
	if ws != nil {
		ws.CloseNow()
	}
	c.cancel()
	c.writer.CloseWithError(err)
}
