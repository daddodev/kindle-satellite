package satellite

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"kindle-satellite/internal/display"
	"kindle-satellite/internal/protocol"
)

// maxFrame bounds a frame message: a full PW5 screen as 8-bit gray PNG
// stays far below it.
const maxFrame = 8 << 20

// link keeps a WebSocket to the renderer, draws the frames it sends and
// passes its other messages to the client. Each connection has a
// generation, so the client can drop messages from one it already gave up.
type link struct {
	url, token string
	disp       display.Display
	log        *slog.Logger
	// events gets connected, disconnected and message events.
	events chan<- linkEvent

	mu     sync.Mutex
	hello  protocol.Message
	cancel context.CancelFunc
	kick   chan struct{}
	gen    int
	// live says a connection is up; queue holds what waits for its
	// writer, and ready wakes the writer.
	live  bool
	queue []protocol.Message
	ready chan struct{}
}

type linkEvent struct {
	gen       int
	connected bool
	wake      protocol.Wake
	down      bool
	msg       protocol.Message
}

func newLink(url, token string, disp display.Display, events chan<- linkEvent, log *slog.Logger) *link {
	return &link{
		url: url, token: token, disp: disp, log: log, events: events,
		kick:  make(chan struct{}, 1),
		ready: make(chan struct{}, 1),
	}
}

// Connect sets the hello for the next connection and replaces the current
// one, so a connection that went stale during a suspend is not trusted.
func (l *link) Connect(hello protocol.Message) {
	l.mu.Lock()
	l.hello = hello
	if l.cancel != nil {
		l.cancel()
	}
	l.mu.Unlock()
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// SetHello changes the hello for later reconnects without dropping the
// current connection.
func (l *link) SetHello(hello protocol.Message) {
	l.mu.Lock()
	l.hello = hello
	l.mu.Unlock()
}

// Send queues a message for the current connection, or drops it while
// there is none. Nothing is dropped while connected: a lost ack would stop
// the frames, and a lost lift would leave a finger down in the page. A
// touch that only moves the same fingers replaces the queued one, so a
// drag over a slow link cannot grow the queue.
func (l *link) Send(m protocol.Message) {
	l.mu.Lock()
	if !l.live {
		l.mu.Unlock()
		return
	}
	if n := len(l.queue); n > 0 && m.Type == protocol.TypeTouch && l.queue[n-1].Type == protocol.TypeTouch && sameFingers(l.queue[n-1].Points, m.Points) {
		l.queue[n-1] = m
	} else {
		l.queue = append(l.queue, m)
	}
	l.mu.Unlock()
	select {
	case l.ready <- struct{}{}:
	default:
	}
}

func sameFingers(a, b []protocol.Point) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}

func (l *link) setLive(live bool) {
	l.mu.Lock()
	l.live, l.queue = live, nil
	l.mu.Unlock()
}

func (l *link) Run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		l.mu.Lock()
		connCtx, cancel := context.WithCancel(ctx)
		l.cancel = cancel
		hello := l.hello
		l.gen++
		gen := l.gen
		l.mu.Unlock()

		start := time.Now()
		err := l.session(connCtx, gen, hello)
		cancel()
		if ctx.Err() != nil {
			return
		}
		l.emit(ctx, linkEvent{gen: gen, down: true})
		l.log.Info("renderer disconnected", "err", err)
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-l.kick:
			backoff = time.Second
		case <-time.After(backoff):
			backoff = min(2*backoff, 30*time.Second)
		}
	}
}

func (l *link) session(ctx context.Context, gen int, hello protocol.Message) error {
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, l.url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + l.token}},
	})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxFrame)
	if err := write(ctx, conn, hello); err != nil {
		return err
	}
	l.log.Info("renderer connected", "wake", hello.Wake)
	l.setLive(true)
	defer l.setLive(false)
	l.emit(ctx, linkEvent{gen: gen, connected: true, wake: hello.Wake})

	ctx, cancel = context.WithCancel(ctx)
	defer cancel()
	go l.writer(ctx, conn, cancel)
	for {
		kind, b, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		if kind == websocket.MessageBinary {
			f, err := protocol.DecodeFrame(b)
			if err != nil {
				return err
			}
			if err := l.disp.Draw(f.Rect, f.PNG, f.Mode); err != nil {
				l.log.Warn("draw", "err", err)
			}
			l.Send(protocol.Message{Type: protocol.TypeAck, Seq: f.Seq})
			continue
		}
		var m protocol.Message
		if err := json.Unmarshal(b, &m); err != nil {
			l.log.Warn("bad message from renderer", "err", err)
			continue
		}
		l.emit(ctx, linkEvent{gen: gen, msg: m})
	}
}

// writer sends queued messages and pings, so a dead Wi-Fi link shows up
// within a minute instead of when TCP gives up.
func (l *link) writer(ctx context.Context, conn *websocket.Conn, fail context.CancelFunc) {
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-l.ready:
			l.mu.Lock()
			queue := l.queue
			l.queue = nil
			l.mu.Unlock()
			for _, m := range queue {
				if err = write(ctx, conn, m); err != nil {
					break
				}
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err = conn.Ping(pctx)
			cancel()
		}
		if err != nil {
			fail()
			return
		}
	}
}

func write(ctx context.Context, conn *websocket.Conn, m protocol.Message) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, protocol.Marshal(m))
}

func (l *link) emit(ctx context.Context, ev linkEvent) {
	select {
	case l.events <- ev:
	case <-ctx.Done():
	}
}
