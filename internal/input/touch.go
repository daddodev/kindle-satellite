// Package input reads the Kindle's touch screen and power button from
// evdev. Touches go to the renderer as raw finger positions, so gestures
// are the web page's business.
package input

import (
	"image"
	"slices"
	"time"

	"kindle-satellite/internal/protocol"
)

// Event is one evdev input_event.
type Event struct {
	Time  time.Time
	Type  uint16
	Code  uint16
	Value int32
}

const (
	evSyn = 0x00
	evKey = 0x01
	evAbs = 0x03

	synReport = 0x00
	btnTouch  = 0x14a

	absX            = 0x00
	absY            = 0x01
	absMTSlot       = 0x2f
	absMTPositionX  = 0x35
	absMTPositionY  = 0x36
	absMTTrackingID = 0x39
)

// Transform maps raw touch coordinates to screen pixels.
type Transform struct {
	MinX, MaxX, MinY, MaxY int32
	Width, Height          int
	SwapXY                 bool
	InvertX, InvertY       bool
}

func (t Transform) Apply(x, y int32) image.Point {
	minX, maxX, minY, maxY := t.MinX, t.MaxX, t.MinY, t.MaxY
	if t.SwapXY {
		x, y = y, x
		minX, maxX, minY, maxY = minY, maxY, minX, maxX
	}
	sx := scale(x, minX, maxX, t.Width)
	sy := scale(y, minY, maxY, t.Height)
	if t.InvertX {
		sx = t.Width - 1 - sx
	}
	if t.InvertY {
		sy = t.Height - 1 - sy
	}
	return image.Pt(sx, sy)
}

func scale(v, lo, hi int32, size int) int {
	if hi <= lo {
		return int(v)
	}
	v = min(max(v, lo), hi)
	return int(int64(v-lo) * int64(size-1) / int64(hi-lo))
}

// maxSlots bounds the multi-touch slots tracked. Kindle panels report two.
const maxSlots = 10

type slot struct {
	down bool
	x, y int32
}

// Tracker follows every finger through the multi-touch slot protocol and
// reports the fingers that are down after each change. Devices without
// slots fall back to BTN_TOUCH with ABS_X and ABS_Y as one finger.
type Tracker struct {
	T Transform

	cur      int32
	slots    [maxSlots]slot
	single   slot
	multi    bool
	last     []protocol.Point
	reported bool
}

func NewTracker(t Transform) *Tracker { return &Tracker{T: t} }

// Feed consumes one event. At the end of each report that changed the
// fingers it returns them; an empty list means every finger lifted.
func (t *Tracker) Feed(ev Event) ([]protocol.Point, bool) {
	switch ev.Type {
	case evAbs:
		s := t.slot()
		switch ev.Code {
		case absMTSlot:
			t.cur = ev.Value
		case absMTTrackingID:
			t.multi = true
			if s != nil {
				s.down = ev.Value >= 0
			}
		case absMTPositionX:
			t.multi = true
			if s != nil {
				s.x = ev.Value
			}
		case absMTPositionY:
			t.multi = true
			if s != nil {
				s.y = ev.Value
			}
		case absX:
			t.single.x = ev.Value
		case absY:
			t.single.y = ev.Value
		}
	case evKey:
		if ev.Code == btnTouch {
			t.single.down = ev.Value != 0
		}
	case evSyn:
		if ev.Code == synReport {
			return t.sync()
		}
	}
	return nil, false
}

func (t *Tracker) slot() *slot {
	if t.cur < 0 || t.cur >= maxSlots {
		return nil
	}
	return &t.slots[t.cur]
}

func (t *Tracker) sync() ([]protocol.Point, bool) {
	var pts []protocol.Point
	if t.multi {
		for i, s := range t.slots {
			if s.down {
				p := t.T.Apply(s.x, s.y)
				pts = append(pts, protocol.Point{ID: i, X: p.X, Y: p.Y})
			}
		}
	} else if t.single.down {
		p := t.T.Apply(t.single.x, t.single.y)
		pts = append(pts, protocol.Point{X: p.X, Y: p.Y})
	}
	if t.reported && slices.Equal(pts, t.last) {
		return nil, false
	}
	t.last, t.reported = pts, true
	return pts, true
}

// Escape spots the gesture that leaves the dashboard: one finger held
// still in the top right corner. It works whether or not the renderer is
// reachable, so a broken page cannot trap the Kindle.
type Escape struct {
	Corner int
	Hold   time.Duration
	Width  int

	start image.Point
	since time.Time
}

// Touch takes the fingers after a change and returns when the gesture
// completes if they stay as they are, or the zero time.
func (e *Escape) Touch(pts []protocol.Point, now time.Time) time.Time {
	if len(pts) != 1 || pts[0].X < e.Width-e.Corner || pts[0].Y >= e.Corner {
		e.since = time.Time{}
		return time.Time{}
	}
	p := image.Pt(pts[0].X, pts[0].Y)
	slop := e.Corner / 4
	if d := p.Sub(e.start); e.since.IsZero() || abs(d.X) > slop || abs(d.Y) > slop {
		e.start, e.since = p, now
	}
	return e.since.Add(e.Hold)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
