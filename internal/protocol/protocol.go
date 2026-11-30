// Package protocol defines the WebSocket messages between the Kindle and
// the renderer. The Kindle dials the renderer at /v1/kindle with
// "Authorization: Bearer <token>". Control messages are JSON text
// messages; frames are binary messages (see EncodeFrame).
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
)

// Path is where the renderer accepts the Kindle's connection.
const Path = "/v1/kindle"

// Message types.
const (
	// Kindle to renderer.
	TypeHello        = "hello"         // first message: Width, Height, Device, Wake
	TypeState        = "state"         // Device changed
	TypeTouch        = "touch"         // Points are the fingers now down; none means all lifted
	TypeAck          = "ack"           // the panel shows frame Seq
	TypeSleepRequest = "sleep_request" // the power button or the idle timer wants to sleep

	// Renderer to Kindle.
	TypeSetLight = "set_light" // Light is the front light in percent
	TypeSleep    = "sleep"     // suspend now; the last frame is on the panel
	TypeStay     = "stay"      // after a timer wake: stay awake instead of suspending again
	// TypeSetRefresh carries RefreshEvery, sent after each hello: zero
	// keeps the Kindle awake, more sleeps it when idle and wakes it this
	// often.
	TypeSetRefresh = "set_refresh"
)

// Wake says why the Kindle connected.
type Wake string

const (
	// WakeStart is a fresh start of the Kindle program: the panel shows
	// anything, so the renderer sends a full frame.
	WakeStart Wake = "start"
	// WakeButton is a wake by the power button, or a reconnect while awake.
	WakeButton Wake = "button"
	// WakeTimer is a scheduled wake from suspend. The Kindle expects Sleep
	// or Stay once the panel is current.
	WakeTimer Wake = "timer"
)

type Message struct {
	Type   string  `json:"type"`
	Width  int     `json:"width,omitempty"`
	Height int     `json:"height,omitempty"`
	Wake   Wake    `json:"wake,omitempty"`
	Device *Device `json:"device,omitempty"`
	Points []Point `json:"points,omitempty"`
	Seq    uint32  `json:"seq,omitempty"`
	Light  *int    `json:"light,omitempty"`
	// RefreshEvery is in seconds.
	RefreshEvery *int `json:"refresh_every,omitempty"`
}

// Device is what the Kindle reports about itself.
type Device struct {
	// Battery is 0 to 100, or -1 when unknown.
	Battery  int  `json:"battery"`
	Charging bool `json:"charging"`
	// Light is the front light in percent.
	Light int `json:"light"`
}

// Point is one finger in screen pixels. ID stays the same while the
// finger is down.
type Point struct {
	ID int `json:"id"`
	X  int `json:"x"`
	Y  int `json:"y"`
}

// Mode picks the e-ink waveform for a frame.
type Mode uint8

const (
	// Fast is two-level DU, for feedback while a finger is down. A Content
	// frame of the same area follows once the page is quiet.
	Fast Mode = iota
	// Content is a 16-level partial refresh without a flash.
	Content
	// Full flashes the panel to clear ghosting.
	Full
)

func (m Mode) String() string {
	switch m {
	case Fast:
		return "fast"
	case Content:
		return "content"
	case Full:
		return "full"
	}
	return fmt.Sprintf("mode(%d)", m)
}

// Frame is a PNG of part of the screen and where it goes.
type Frame struct {
	Seq  uint32
	Rect image.Rectangle
	Mode Mode
	PNG  []byte
}

// frameHeader is version, mode, seq, x, y, width, height.
const frameHeader = 1 + 1 + 4 + 4*2

const frameVersion = 1

// EncodeFrame lays out a frame as a fixed big-endian header followed by
// the PNG, so the Kindle can hand the PNG to FBInk without decoding it.
func EncodeFrame(f Frame) []byte {
	b := make([]byte, frameHeader, frameHeader+len(f.PNG))
	b[0] = frameVersion
	b[1] = byte(f.Mode)
	binary.BigEndian.PutUint32(b[2:], f.Seq)
	binary.BigEndian.PutUint16(b[6:], uint16(f.Rect.Min.X))
	binary.BigEndian.PutUint16(b[8:], uint16(f.Rect.Min.Y))
	binary.BigEndian.PutUint16(b[10:], uint16(f.Rect.Dx()))
	binary.BigEndian.PutUint16(b[12:], uint16(f.Rect.Dy()))
	return append(b, f.PNG...)
}

func DecodeFrame(b []byte) (Frame, error) {
	if len(b) < frameHeader {
		return Frame{}, errors.New("frame too short")
	}
	if b[0] != frameVersion {
		return Frame{}, fmt.Errorf("frame version %d", b[0])
	}
	if Mode(b[1]) > Full {
		return Frame{}, fmt.Errorf("frame mode %d", b[1])
	}
	x := int(binary.BigEndian.Uint16(b[6:]))
	y := int(binary.BigEndian.Uint16(b[8:]))
	w := int(binary.BigEndian.Uint16(b[10:]))
	h := int(binary.BigEndian.Uint16(b[12:]))
	return Frame{
		Seq:  binary.BigEndian.Uint32(b[2:]),
		Mode: Mode(b[1]),
		Rect: image.Rect(x, y, x+w, y+h),
		PNG:  b[frameHeader:],
	}, nil
}

// Marshal encodes a control message.
func Marshal(m Message) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		// Message has no types json cannot encode.
		panic(err)
	}
	return b
}
