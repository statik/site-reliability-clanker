// This file ports the reconnect of the tunnel client from
// googlecloudsdk/api_lib/compute/iap_tunnel_websocket.py and
// iap_tunnel_websocket_helper.py of the Google Cloud CLI 575.0.0.
//
//	Copyright 2018 Google LLC. All Rights Reserved.
//	Licensed under the Apache License, Version 2.0 (the "License"); you may not use this
//	file except in compliance with the License. You may obtain a copy of the License at
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Changes: rewritten in Go for S.R.C. (2026), with Go errors in place of exceptions and a
// shorter limit on the time of a reconnect.

package iaptunnel

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/coder/websocket"
)

// statusReauth is the close code of a service that wants a new access token. The stream
// reconnects with one, as gcloud does.
const statusReauth websocket.StatusCode = 4004

// HandshakeError is an HTTP answer with which the service refused a handshake.
type HandshakeError struct {
	Status int
	Port   int
}

func (e *HandshakeError) Error() string {
	text := fmt.Sprintf("the IAP tunnel service answered HTTP %d", e.Status)
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		text += fmt.Sprintf(": the access token is not valid, or the person lacks the role "+
			"roles/iap.tunnelResourceAccessor for port %d of the instance", e.Port)
	}
	return text
}

// CloseError is a close frame with which the service refused or ended a stream.
type CloseError struct {
	Code   int
	Reason string
	Port   int
}

func (e *CloseError) Error() string {
	text := fmt.Sprintf("the IAP tunnel service closed the stream with %d %q", e.Code,
		e.Reason)
	// The meanings are those of the FAQ of Identity-Aware Proxy.
	switch e.Code {
	case 4003:
		text += fmt.Sprintf(": it did not reach port %d of the instance. Check that the port "+
			"listens and that a firewall rule admits 35.235.240.0/20 to it", e.Port)
	case 4010:
		text += ": the instance closed the connection"
	case 4033:
		text += fmt.Sprintf(": the person may lack the role roles/iap.tunnelResourceAccessor "+
			"for port %d, or the instance does not exist or does not run", e.Port)
	case 4047:
		text += ": the instance does not exist in that project and zone, or it is stopped"
	}
	return text
}

// closeError returns the CloseError of a close frame, or err itself.
func closeError(err error, port int) error {
	var closed websocket.CloseError
	if errors.As(err, &closed) {
		return &CloseError{Code: int(closed.Code), Reason: closed.Reason, Port: port}
	}
	return err
}

// fatalError is an error that a reconnect cannot repair.
type fatalError struct{ err error }

func fatal(err error) error { return &fatalError{err: err} }

func (e *fatalError) Error() string { return e.err.Error() }

func (e *fatalError) Unwrap() error { return e.err }

// retryable says whether another reconnect can succeed after err: after a network error, a
// refusal of the server that is not about the request, or a demand for a new token.
func retryable(err error) bool {
	var refused *HandshakeError
	var closed *CloseError
	var hopeless *fatalError
	switch {
	case errors.As(err, &hopeless), errors.Is(err, net.ErrClosed):
		return false
	case errors.As(err, &refused):
		return refused.Status >= 500 || refused.Status == http.StatusTooManyRequests
	case errors.As(err, &closed):
		return closed.Code == int(statusReauth)
	}
	return true
}

// afterDrop handles the end of the WebSocket ws: a normal close ends the stream, and a drop
// of the network or a demand for a new token reconnects. Another close code ends the stream
// with its CloseError.
func (c *Conn) afterDrop(ws *websocket.Conn, readErr error) error {
	c.mu.Lock()
	closing := c.err != nil
	c.mu.Unlock()
	if closing {
		return net.ErrClosed
	}
	switch status := websocket.CloseStatus(readErr); status {
	case websocket.StatusNormalClosure:
		return io.EOF
	case statusReauth, -1:
	default:
		return closeError(readErr, c.target.Port)
	}
	c.mu.Lock()
	if c.ws == ws {
		c.ws = nil
	}
	c.mu.Unlock()
	ws.CloseNow()
	return c.reconnect()
}

// reconnect opens a new WebSocket for the session until one opens, a refusal makes another
// try useless, or the time of Dialer.ReconnectFor ends.
func (c *Conn) reconnect() error {
	limit := c.dialer.ReconnectFor
	if limit <= 0 {
		limit = defaultReconnectFor
	}
	deadline := time.Now().Add(limit)
	wait := firstRetryWait
	for {
		err := c.resume()
		if err == nil {
			return nil
		}
		if !retryable(err) || time.Now().Add(wait).After(deadline) {
			return fmt.Errorf("reconnect the IAP tunnel to port %d of the instance %s: %w",
				c.target.Port, c.target.Instance, err)
		}
		select {
		case <-c.ctx.Done():
			return net.ErrClosed
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetryWait)
	}
}

// resume opens a WebSocket for the session. The service answers with the count of the bytes
// of the client that it received; the client drops those and sends the rest again, before
// any new frame.
func (c *Conn) resume() error {
	c.mu.Lock()
	received := c.received
	c.mu.Unlock()
	query := url.Values{"sid": {string(c.sid)}, "ack": {strconv.FormatUint(received, 10)},
		"newWebsocket": {"True"}, "zone": {c.target.Zone}}
	ws, frame, err := c.dialer.open(c.ctx, c.dialer.address("reconnect", query), c.target.Port)
	if err != nil {
		return err
	}
	if frame.Tag != TagReconnectSuccessAck {
		ws.CloseNow()
		return fatal(fmt.Errorf("the service began a reconnect with the frame %#04x, not "+
			"RECONNECT_SUCCESS_ACK", frame.Tag))
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.mu.Lock()
	err = c.confirm(frame.Ack)
	pending := slices.Clone(c.unconfirmed)
	c.mu.Unlock()
	if err != nil {
		ws.CloseNow()
		return fatal(err)
	}
	for _, data := range pending {
		message := Frame{Tag: TagData, Data: data}.Encode()
		if err := ws.Write(c.ctx, websocket.MessageBinary, message); err != nil {
			ws.CloseNow()
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		ws.CloseNow()
		return net.ErrClosed
	}
	c.ws, c.acked = ws, received
	c.changed.Broadcast()
	return nil
}
