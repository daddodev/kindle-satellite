package input

import (
	"slices"
	"testing"
	"time"

	"kindle-satellite/internal/protocol"
)

var t0 = time.Unix(1000, 0)

func feed(tr *Tracker, evs []Event) [][]protocol.Point {
	var out [][]protocol.Point
	for _, ev := range evs {
		if pts, ok := tr.Feed(ev); ok {
			out = append(out, pts)
		}
	}
	return out
}

func identity() Transform {
	return Transform{MinX: 0, MaxX: 1071, MinY: 0, MaxY: 1447, Width: 1072, Height: 1448}
}

func TestTrackerTwoFingers(t *testing.T) {
	tr := NewTracker(identity())
	got := feed(tr, []Event{
		{t0, evAbs, absMTTrackingID, 7},
		{t0, evAbs, absMTPositionX, 100},
		{t0, evAbs, absMTPositionY, 200},
		{t0, evKey, btnTouch, 1},
		{t0, evSyn, synReport, 0},
		{t0, evAbs, absMTSlot, 1},
		{t0, evAbs, absMTTrackingID, 8},
		{t0, evAbs, absMTPositionX, 300},
		{t0, evAbs, absMTPositionY, 400},
		{t0, evSyn, synReport, 0},
		// The first finger moves; the kernel addresses it by slot.
		{t0, evAbs, absMTSlot, 0},
		{t0, evAbs, absMTPositionX, 110},
		{t0, evSyn, synReport, 0},
		// A report without changes says nothing.
		{t0, evSyn, synReport, 0},
		{t0, evAbs, absMTTrackingID, -1},
		{t0, evSyn, synReport, 0},
		{t0, evAbs, absMTSlot, 1},
		{t0, evAbs, absMTTrackingID, -1},
		{t0, evKey, btnTouch, 0},
		{t0, evSyn, synReport, 0},
	})
	want := [][]protocol.Point{
		{{ID: 0, X: 100, Y: 200}},
		{{ID: 0, X: 100, Y: 200}, {ID: 1, X: 300, Y: 400}},
		{{ID: 0, X: 110, Y: 200}, {ID: 1, X: 300, Y: 400}},
		{{ID: 1, X: 300, Y: 400}},
		nil,
	}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTrackerSingleTouch(t *testing.T) {
	tr := NewTracker(identity())
	got := feed(tr, []Event{
		{t0, evAbs, absX, 50},
		{t0, evAbs, absY, 60},
		{t0, evKey, btnTouch, 1},
		{t0, evSyn, synReport, 0},
		{t0, evKey, btnTouch, 0},
		{t0, evSyn, synReport, 0},
	})
	want := [][]protocol.Point{{{X: 50, Y: 60}}, nil}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTransformSwapInvert(t *testing.T) {
	tr := Transform{MinX: 0, MaxX: 999, MinY: 0, MaxY: 1999, Width: 2000, Height: 1000, SwapXY: true, InvertY: true}
	if p := tr.Apply(0, 0); p.X != 0 || p.Y != 999 {
		t.Fatalf("got %v", p)
	}
}

func TestEscape(t *testing.T) {
	e := Escape{Corner: 100, Hold: 3 * time.Second, Width: 1072}
	corner := []protocol.Point{{X: 1050, Y: 20}}
	if d := e.Touch(corner, t0); !d.Equal(t0.Add(3 * time.Second)) {
		t.Fatalf("deadline %v", d)
	}
	// Small movement keeps the deadline.
	if d := e.Touch([]protocol.Point{{X: 1055, Y: 25}}, t0.Add(time.Second)); !d.Equal(t0.Add(3 * time.Second)) {
		t.Fatalf("deadline after jitter %v", d)
	}
	// A second finger or leaving the corner cancels.
	if d := e.Touch(append(corner, protocol.Point{ID: 1, X: 500, Y: 500}), t0); !d.IsZero() {
		t.Fatalf("two fingers armed %v", d)
	}
	if d := e.Touch([]protocol.Point{{X: 500, Y: 20}}, t0); !d.IsZero() {
		t.Fatalf("outside corner armed %v", d)
	}
	if d := e.Touch(nil, t0); !d.IsZero() {
		t.Fatalf("lift armed %v", d)
	}
}
