// Package launcherclient speaks the ADR-0010 frame protocol on a byte stream.
// It does not open a Docker client. The broker owns that.
package launcherclient

import (
	"encoding/binary"
	"fmt"

	"google.golang.org/protobuf/proto"
)

const (
	// Magic is the frame resynchronization marker from ADR-0010.
	Magic = "AIC1"
	// MaxFramePayload is the largest protobuf payload a frame may carry.
	MaxFramePayload = 1 << 20
	// ProtocolVersion is the only version this client speaks.
	ProtocolVersion = 1
	// EventQueueCapacity matches the launcher's bound on attempt events.
	EventQueueCapacity = 32
)

// FrameItem is one decoded payload or a resynchronization.
type FrameItem struct {
	Payload []byte
	Bad     bool
}

// Decoder accumulates stream bytes and emits frames.
type Decoder struct {
	buf           []byte
	announcedSkip bool
}

// Push appends bytes and returns the frames that are now complete.
func (d *Decoder) Push(data []byte) []FrameItem {
	d.buf = append(d.buf, data...)
	var out []FrameItem
	for {
		at := findMagic(d.buf)
		if at < 0 {
			if len(d.buf) > 3 {
				d.announceSkip(&out)
				d.buf = append([]byte(nil), d.buf[len(d.buf)-3:]...)
			}
			break
		}
		if at > 0 {
			d.announceSkip(&out)
			d.buf = d.buf[at:]
		}
		if len(d.buf) < 8 {
			break
		}
		n := int(binary.BigEndian.Uint32(d.buf[4:8]))
		if n > MaxFramePayload {
			d.announceSkip(&out)
			d.buf = d.buf[4:]
			continue
		}
		if len(d.buf) < 8+n {
			break
		}
		payload := append([]byte(nil), d.buf[8:8+n]...)
		d.buf = d.buf[8+n:]
		d.announcedSkip = false
		out = append(out, FrameItem{Payload: payload})
	}
	return out
}

func (d *Decoder) announceSkip(out *[]FrameItem) {
	if !d.announcedSkip {
		*out = append(*out, FrameItem{Bad: true})
		d.announcedSkip = true
	}
}

func findMagic(buf []byte) int {
	magic := []byte(Magic)
	for i := 0; i+len(magic) <= len(buf); i++ {
		if string(buf[i:i+len(magic)]) == Magic {
			return i
		}
	}
	return -1
}

// Encode prefixes a protobuf message with the ADR-0010 frame header.
func Encode(msg proto.Message) ([]byte, error) {
	payload, err := proto.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if len(payload) > MaxFramePayload {
		return nil, fmt.Errorf("frame payload is %d bytes", len(payload))
	}
	out := make([]byte, 8+len(payload))
	copy(out, Magic)
	binary.BigEndian.PutUint32(out[4:8], uint32(len(payload)))
	copy(out[8:], payload)
	return out, nil
}
