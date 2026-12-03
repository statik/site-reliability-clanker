package iaptunnel

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// The frames are the struct formats of gcloud: '>HQ' for an ACK and '>HI%ds' for DATA.
func TestEncodeMatchesTheFormatsOfGcloud(t *testing.T) {
	cases := []struct {
		name  string
		frame Frame
		want  []byte
	}{
		{"ack", Frame{Tag: TagAck, Ack: 0x1234567890},
			[]byte{0, 7, 0, 0, 0, 0x12, 0x34, 0x56, 0x78, 0x90}},
		{"reconnect ack", Frame{Tag: TagReconnectSuccessAck, Ack: 5},
			[]byte{0, 2, 0, 0, 0, 0, 0, 0, 0, 5}},
		{"data", Frame{Tag: TagData, Data: []byte("hi")}, []byte{0, 4, 0, 0, 0, 2, 'h', 'i'}},
		{"empty data", Frame{Tag: TagData}, []byte{0, 4, 0, 0, 0, 0}},
		{"session ID", Frame{Tag: TagConnectSuccessSID, Data: []byte("abc")},
			[]byte{0, 1, 0, 0, 0, 3, 'a', 'b', 'c'}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.frame.Encode()
			if !bytes.Equal(got, c.want) {
				t.Fatalf("Encode() = % x, want % x", got, c.want)
			}
			decoded, err := Decode(got)
			if err != nil {
				t.Fatal(err)
			}
			if decoded.Tag != c.frame.Tag || decoded.Ack != c.frame.Ack ||
				!bytes.Equal(decoded.Data, c.frame.Data) {
				t.Fatalf("Decode(Encode()) = %+v, want %+v", decoded, c.frame)
			}
		})
	}
}

func TestDecodeRefusesAFrameThatEndsEarly(t *testing.T) {
	for _, message := range [][]byte{nil, {0}, {0, 7, 0, 0, 0, 0, 0, 0, 0}, {0, 4, 0, 0, 0},
		{0, 4, 0, 0, 0, 3, 'a', 'b'}, {0, 1, 0, 0, 0, 1}} {
		if _, err := Decode(message); !errors.Is(err, errIncomplete) {
			t.Errorf("Decode(% x) = %v, want errIncomplete", message, err)
		}
	}
}

func TestDecodeIgnoresTrailingBytesAndUnknownTags(t *testing.T) {
	frame, err := Decode([]byte{0, 4, 0, 0, 0, 1, 'x', 'y', 'z'})
	if err != nil || string(frame.Data) != "x" {
		t.Fatalf("Decode with trailing bytes = %+v, %v; want the data x", frame, err)
	}
	frame, err = Decode([]byte{0, 9, 1, 2, 3})
	if err != nil || frame.Tag != 9 || frame.Data != nil {
		t.Fatalf("Decode of tag 9 = %+v, %v; want the tag and no data", frame, err)
	}
}

func TestConfirmDropsAcknowledgedBytesAlsoInsideAChunk(t *testing.T) {
	c := &Conn{unconfirmed: [][]byte{[]byte("abc"), []byte("defg")}}
	if err := c.confirm(5); err != nil {
		t.Fatal(err)
	}
	if c.confirmed != 5 || len(c.unconfirmed) != 1 || string(c.unconfirmed[0]) != "fg" {
		t.Fatalf("after confirm(5): confirmed %d, unconfirmed %q", c.confirmed, c.unconfirmed)
	}
	if err := c.confirm(7); err != nil || len(c.unconfirmed) != 0 {
		t.Fatalf("confirm(7) = %v with %q left", err, c.unconfirmed)
	}
}

func TestConfirmRefusesAnAckThatGoesBackOrPastTheBytesSent(t *testing.T) {
	c := &Conn{unconfirmed: [][]byte{[]byte("abc")}, confirmed: 10}
	if err := c.confirm(9); err == nil || !strings.Contains(err.Error(), "after 10") {
		t.Fatalf("confirm(9) after 10 = %v, want an error", err)
	}
	if err := c.confirm(14); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("confirm(14) with 13 sent = %v, want an error", err)
	}
}

func TestTargetNeedsEveryField(t *testing.T) {
	good := Target{Project: "p", Zone: "z", Instance: "i", Port: 8443}
	if err := good.check(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Target{{Zone: "z", Instance: "i", Port: 1},
		{Project: "p", Instance: "i", Port: 1}, {Project: "p", Zone: "z", Port: 1},
		{Project: "p", Zone: "z", Instance: "i"}, {Project: "p", Zone: "z", Instance: "i",
			Port: 70000}} {
		if bad.check() == nil {
			t.Errorf("check(%+v) = nil, want an error", bad)
		}
	}
	if good.iface() != "nic0" {
		t.Fatalf("the default interface is %q, want nic0", good.iface())
	}
}
