// This file ports the constants and the frames of the tunnel subprotocol from
// googlecloudsdk/api_lib/compute/iap_tunnel_websocket_utils.py of the Google Cloud CLI
// 575.0.0.
//
//	Copyright 2018 Google LLC. All Rights Reserved.
//	Licensed under the Apache License, Version 2.0 (the "License"); you may not use this
//	file except in compliance with the License. You may obtain a copy of the License at
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Changes: rewritten in Go for S.R.C. (2026). Only the frames of a tunnel to an instance are
// kept; the Cloud Run, host and mTLS variants are left out.

package iaptunnel

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The service and the subprotocol of the tunnels.
const (
	// DefaultURL is the base address of the TCP forwarding of Identity-Aware Proxy.
	DefaultURL = "wss://tunnel.cloudproxy.app/v4"
	// Subprotocol is the WebSocket subprotocol of a tunnel.
	Subprotocol = "relay.tunnel.cloudproxy.app"
	// Origin is the Origin header of the handshake of gcloud, which the service expects.
	Origin = "bot:iap-tunneler"
	// MaxData is the largest payload of one DATA frame.
	MaxData = 16384
)

// Tag is the first field of a frame: its kind.
type Tag uint16

// The kinds of frames. A tunnel starts with CONNECT_SUCCESS_SID, which carries the ID of
// the session, or after a reconnect with RECONNECT_SUCCESS_ACK, which carries how many bytes
// of the client the service received. DATA carries bytes. ACK confirms how many bytes the
// other side received in total.
const (
	TagConnectSuccessSID   Tag = 0x0001
	TagReconnectSuccessAck Tag = 0x0002
	TagData                Tag = 0x0004
	TagAck                 Tag = 0x0007
)

// Frame is one binary WebSocket message of the subprotocol. Data is the session ID of
// TagConnectSuccessSID or the bytes of TagData. Ack is the count of TagAck and
// TagReconnectSuccessAck.
type Frame struct {
	Tag  Tag
	Data []byte
	Ack  uint64
}

// errIncomplete says that a message ends inside a frame.
var errIncomplete = errors.New("the message ends inside a frame of the tunnel")

// Encode returns the message of the frame: the tag, then a 32-bit length and the bytes, or
// a 64-bit count, all big-endian.
func (f Frame) Encode() []byte {
	switch f.Tag {
	case TagAck, TagReconnectSuccessAck:
		return binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint16(nil, uint16(f.Tag)),
			f.Ack)
	default:
		message := binary.BigEndian.AppendUint16(make([]byte, 0, 6+len(f.Data)), uint16(f.Tag))
		message = binary.BigEndian.AppendUint32(message, uint32(len(f.Data)))
		return append(message, f.Data...)
	}
}

// Decode reads one frame from a message. Bytes after the frame are ignored, as gcloud
// ignores them. A tag that the subprotocol does not define comes back with no data: the
// caller discards it.
func Decode(message []byte) (Frame, error) {
	if len(message) < 2 {
		return Frame{}, errIncomplete
	}
	frame := Frame{Tag: Tag(binary.BigEndian.Uint16(message))}
	rest := message[2:]
	switch frame.Tag {
	case TagAck, TagReconnectSuccessAck:
		if len(rest) < 8 {
			return Frame{}, fmt.Errorf("frame %#04x: %w", frame.Tag, errIncomplete)
		}
		frame.Ack = binary.BigEndian.Uint64(rest)
	case TagConnectSuccessSID, TagData:
		if len(rest) < 4 {
			return Frame{}, fmt.Errorf("frame %#04x: %w", frame.Tag, errIncomplete)
		}
		size := binary.BigEndian.Uint32(rest)
		if uint64(len(rest)-4) < uint64(size) {
			return Frame{}, fmt.Errorf("frame %#04x of %d bytes: %w", frame.Tag, size,
				errIncomplete)
		}
		frame.Data = rest[4 : 4+size]
	}
	return frame, nil
}
