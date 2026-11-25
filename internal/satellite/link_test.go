package satellite

import (
	"testing"

	"kindle-satellite/internal/protocol"
)

func TestSendQueue(t *testing.T) {
	l := newLink("", "", nil, nil, nil)
	l.Send(protocol.Message{Type: protocol.TypeState})
	if len(l.queue) != 0 {
		t.Fatal("queued while disconnected")
	}
	l.setLive(true)
	finger := func(x int) protocol.Message {
		return protocol.Message{Type: protocol.TypeTouch, Points: []protocol.Point{{ID: 0, X: x}}}
	}
	l.Send(finger(1))
	for x := 2; x < 500; x++ {
		l.Send(finger(x))
	}
	l.Send(protocol.Message{Type: protocol.TypeAck, Seq: 3})
	l.Send(finger(600))
	l.Send(protocol.Message{Type: protocol.TypeTouch})
	l.Send(protocol.Message{Type: protocol.TypeTouch})
	want := []string{"touch 499", "ack", "touch 600", "touch lift", "touch lift"}
	if len(l.queue) != len(want) {
		t.Fatalf("queue %+v", l.queue)
	}
	if l.queue[0].Points[0].X != 499 || l.queue[1].Seq != 3 || l.queue[2].Points[0].X != 600 || len(l.queue[3].Points) != 0 {
		t.Fatalf("queue %+v", l.queue)
	}
}
