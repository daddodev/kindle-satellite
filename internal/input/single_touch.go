package input

import (
	"time"

	"kindle-satellite/internal/protocol"
)

// SingleTouch keeps a Kindle dashboard usable with taps and drags, without
// sending the renderer a pinch gesture or a closely repeated tap to zoom.
// A multi-finger gesture stays suppressed until every finger lifts.
type SingleTouch struct {
	active, blocked, tap bool
	start, lastTap       protocol.Point
	started, tapped      time.Time
}

const (
	tapTime       = 250 * time.Millisecond
	doubleTapTime = 350 * time.Millisecond
	tapSlop       = 20 // screen pixels
)

// Filter returns the points to send, with ok false when there is no update.
func (s *SingleTouch) Filter(pts []protocol.Point, now time.Time) ([]protocol.Point, bool) {
	if len(pts) == 0 {
		if s.active && s.tap && now.Sub(s.started) <= tapTime {
			s.lastTap, s.tapped = s.start, now
		}
		active := s.active
		s.active, s.blocked = false, false
		return nil, active
	}
	if s.blocked {
		return nil, false
	}
	if len(pts) > 1 || (s.active && pts[0].ID != s.start.ID) {
		active := s.active
		s.active, s.blocked, s.tap = false, true, false
		return nil, active
	}
	p := pts[0]
	if !s.active {
		if !s.tapped.IsZero() && now.Sub(s.tapped) <= doubleTapTime && nearby(p, s.lastTap) {
			s.blocked = true
			return nil, false
		}
		s.active, s.tap, s.start, s.started = true, true, p, now
		s.tapped = time.Time{}
	} else if !nearby(p, s.start) {
		s.tap = false
	}
	return pts, true
}

func nearby(a, b protocol.Point) bool {
	x, y := a.X-b.X, a.Y-b.Y
	return x*x+y*y <= tapSlop*tapSlop
}
