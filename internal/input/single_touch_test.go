package input

import (
	"slices"
	"testing"
	"time"

	"kindle-satellite/internal/protocol"
)

func TestSingleTouchFiltersOnlyZoomGestures(t *testing.T) {
	a := protocol.Point{ID: 1, X: 100, Y: 200}
	b := protocol.Point{ID: 2, X: 150, Y: 250}
	var filter SingleTouch
	start := time.Unix(100, 0)
	for _, step := range []struct {
		ms   int
		in   []protocol.Point
		want []protocol.Point
		ok   bool
	}{
		{0, []protocol.Point{a}, []protocol.Point{a}, true},
		{30, nil, nil, true},
		{160, []protocol.Point{a}, nil, false},
		{190, nil, nil, false},
		{230, []protocol.Point{b}, []protocol.Point{b}, true},
		{260, []protocol.Point{a, b}, nil, true},
		{290, []protocol.Point{b}, nil, false},
		{330, nil, nil, false},
		{390, []protocol.Point{a, b}, nil, false},
		{420, nil, nil, false},
		{500, []protocol.Point{a}, []protocol.Point{a}, true},
		{530, []protocol.Point{{ID: 1, X: 100, Y: 300}}, []protocol.Point{{ID: 1, X: 100, Y: 300}}, true},
		{560, nil, nil, true},
		{600, []protocol.Point{a}, []protocol.Point{a}, true},
	} {
		got, ok := filter.Filter(step.in, start.Add(time.Duration(step.ms)*time.Millisecond))
		if ok != step.ok || !slices.Equal(got, step.want) {
			t.Fatalf("at %dms got %v/%v, want %v/%v", step.ms, got, ok, step.want, step.ok)
		}
	}
}
