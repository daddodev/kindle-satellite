package render

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"image"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"kindle-satellite/internal/protocol"
)

// Page is the browser tab, replaced in tests.
type Page interface {
	Changes() <-chan struct{}
	Size() image.Point
	Capture() (*image.Gray, error)
	Resize(image.Point) error
	Touch(pts []protocol.Point, prev int) error
	SetState(PageState)
}

// Status is what Home Assistant learns about the Kindle.
type Status struct {
	// State is "awake", "asleep" or "offline".
	State  string
	Device protocol.Device
	// Known says Device came from the Kindle.
	Known bool
	// Refresh is how often a sleeping Kindle wakes to update the panel;
	// zero keeps it awake.
	Refresh time.Duration
}

type Options struct {
	Token string
	Page  Page
	Log   *slog.Logger
	// Commands gets requests from the page and from Home Assistant.
	Commands <-chan Command
	// Publish reports the Kindle's status, for Home Assistant.
	Publish func(Status)

	Quiet, MaxWait   time.Duration
	FullRefreshEvery int
	// Refresh is the refresh interval until a "refresh" command changes it.
	Refresh time.Duration
}

const (
	// sleepGrace is how long the page gets to draw its sleep state. The
	// Kindle waits a little longer before it sleeps on its own.
	sleepGrace = 4 * time.Second
	// sleepSettle is the least time the page gets: the state reaches it
	// asynchronously, and its first frame can take longer than the quiet
	// period.
	sleepSettle = time.Second
	// timerWakeGrace bounds a scheduled wake, so a page that keeps
	// changing cannot keep a sleeping Kindle up.
	timerWakeGrace = 20 * time.Second
	// cleanupAfter is the pause after the last finger lifts before the
	// two-level frames drawn during the touch get a 16-level refresh.
	cleanupAfter = 400 * time.Millisecond
	// minRefresh is the shortest refresh interval besides zero; powerd
	// needs about a minute to suspend.
	minRefresh = time.Minute
)

// Renderer serves the Kindle's WebSocket and streams the page to it.
type Renderer struct {
	o       Options
	arrive  chan *kindle
	inbound chan inbound
}

func New(o Options) *Renderer {
	if o.Publish == nil {
		o.Publish = func(Status) {}
	}
	return &Renderer{o: o, arrive: make(chan *kindle), inbound: make(chan inbound, 64)}
}

// kindle is one connection from the Kindle.
type kindle struct {
	conn  *websocket.Conn
	hello protocol.Message
	out   chan outbound
	done  chan struct{}
}

type outbound struct {
	binary bool
	data   []byte
}

type inbound struct {
	k    *kindle
	msg  protocol.Message
	gone bool
}

// ServeHTTP accepts the Kindle at protocol.Path.
func (r *Renderer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	auth := req.Header.Get("Authorization")
	if subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+r.o.Token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := req.Context()
	helloCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, b, err := conn.Read(helloCtx)
	cancel()
	if err != nil {
		return
	}
	var hello protocol.Message
	if err := json.Unmarshal(b, &hello); err != nil || hello.Type != protocol.TypeHello || hello.Width < 1 || hello.Height < 1 {
		conn.Close(websocket.StatusPolicyViolation, "expected hello")
		return
	}
	k := &kindle{conn: conn, hello: hello, out: make(chan outbound, 16), done: make(chan struct{})}
	select {
	case r.arrive <- k:
	case <-ctx.Done():
		return
	}
	go k.write(ctx)
	defer close(k.done)
	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			r.inbound <- inbound{k: k, gone: true}
			return
		}
		var m protocol.Message
		if err := json.Unmarshal(b, &m); err != nil {
			r.o.Log.Warn("bad message from kindle", "err", err)
			continue
		}
		r.inbound <- inbound{k: k, msg: m}
	}
}

// write sends queued frames and messages and pings, so a Kindle that
// suspended without closing the connection shows up as gone.
func (k *kindle) write(ctx context.Context) {
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-k.done:
			return
		case o := <-k.out:
			wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			kind := websocket.MessageText
			if o.binary {
				kind = websocket.MessageBinary
			}
			err = k.conn.Write(wctx, kind, o.data)
			cancel()
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = k.conn.Ping(pctx)
			cancel()
		}
		if err != nil {
			k.conn.CloseNow()
			return
		}
	}
}

func (k *kindle) send(o outbound) {
	select {
	case k.out <- o:
	case <-k.done:
	}
}

type alarm struct {
	t *time.Timer
	C <-chan time.Time
}

func (a *alarm) set(d time.Duration) {
	a.stop()
	a.t = time.NewTimer(d)
	a.C = a.t.C
}

func (a *alarm) stop() {
	if a.t != nil {
		a.t.Stop()
	}
	a.C = nil
}

func (a *alarm) running() bool { return a.C != nil }

// loop is the renderer's state; one goroutine owns it.
type loop struct {
	*Renderer
	k *kindle

	shown    *image.Gray
	seq      uint32
	inflight uint32
	dirty    bool
	whole    bool
	full     bool
	partials int

	touching bool
	fingers  int
	fast     image.Rectangle

	dev   protocol.Device
	known bool
	// asleep says the Kindle sleeps or is going to; it stays true while
	// a suspended Kindle has no connection.
	asleep       bool
	sleeping     bool
	timerWake    bool
	pendingWake  bool
	pendingLight *int
	refresh      time.Duration

	quiet, maxWait, cleanup, sleepBy, sleepMin, timerBy alarm
}

// Run streams the page until ctx ends.
func (r *Renderer) Run(ctx context.Context) error {
	l := &loop{Renderer: r, refresh: r.o.Refresh}
	l.publish()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case k := <-r.arrive:
			l.connect(k)
		case in := <-r.inbound:
			l.handle(in)
		case <-r.o.Page.Changes():
			l.changed()
		case c := <-r.o.Commands:
			l.command(c)
		case <-l.quiet.C:
			l.quiet.stop()
			l.maxWait.stop()
			l.flush()
			l.finish()
		case <-l.maxWait.C:
			l.maxWait.stop()
			l.flush()
		case <-l.cleanup.C:
			l.cleanup.stop()
			if !l.fast.Empty() {
				l.dirty = true
				l.flush()
			}
		case <-l.sleepMin.C:
			l.sleepMin.stop()
			l.finish()
		case <-l.sleepBy.C:
			l.sleepBy.stop()
			if l.sleeping {
				r.o.Log.Info("page still drawing; sleeping anyway")
				l.sendSleep()
			}
		case <-l.timerBy.C:
			l.timerBy.stop()
			if l.timerWake {
				l.endTimerWake()
			}
		}
	}
}

func (l *loop) connect(k *kindle) {
	if old := l.k; old != nil {
		// Close waits for the peer, and an old connection is usually
		// dead after a suspend.
		go old.conn.Close(websocket.StatusGoingAway, "replaced")
	}
	h := k.hello
	l.o.Log.Info("kindle connected", "wake", h.Wake, "size", image.Pt(h.Width, h.Height))
	l.k = k
	if h.Device != nil {
		l.dev, l.known = *h.Device, true
	}
	if size := image.Pt(h.Width, h.Height); size != l.o.Page.Size() {
		if err := l.o.Page.Resize(size); err != nil {
			l.o.Log.Warn("resize page", "err", err)
		}
	}
	l.shown, l.inflight, l.partials = nil, 0, 0
	l.whole, l.full = true, h.Wake == protocol.WakeStart
	l.touching, l.fingers, l.fast = false, 0, image.Rectangle{}
	l.sleeping = false
	l.sleepBy.stop()
	l.sleepMin.stop()
	if h.Wake == protocol.WakeTimer {
		// The Kindle is asleep whatever the renderer knew: it may have
		// restarted, or the Kindle may have slept while unreachable.
		l.timerWake, l.asleep = true, true
		l.timerBy.set(timerWakeGrace)
	} else {
		l.timerWake, l.asleep, l.pendingWake = false, false, false
		l.timerBy.stop()
	}
	if l.pendingLight != nil {
		l.sendMsg(protocol.Message{Type: protocol.TypeSetLight, Light: l.pendingLight})
		l.pendingLight = nil
	}
	l.sendRefresh()
	l.publish()
	// Give the page a quiet period to react to the new state first.
	l.changed()
}

func (l *loop) handle(in inbound) {
	if in.k != l.k {
		return
	}
	if in.gone {
		l.o.Log.Info("kindle disconnected", "asleep", l.asleep)
		l.k = nil
		l.inflight = 0
		l.sleeping, l.timerWake = false, false
		l.sleepBy.stop()
		l.sleepMin.stop()
		l.timerBy.stop()
		l.publish()
		return
	}
	m := in.msg
	switch m.Type {
	case protocol.TypeTouch:
		if l.asleep {
			return
		}
		l.touching = len(m.Points) > 0
		if err := l.o.Page.Touch(m.Points, l.fingers); err != nil {
			l.o.Log.Warn("touch", "err", err)
		}
		l.fingers = len(m.Points)
		if l.touching {
			l.cleanup.stop()
		} else if !l.fast.Empty() {
			l.cleanup.set(cleanupAfter)
		}
	case protocol.TypeAck:
		if m.Seq != l.inflight {
			return
		}
		l.inflight = 0
		if l.dirty && !l.quiet.running() {
			l.flush()
		}
		l.finish()
	case protocol.TypeState:
		if m.Device != nil {
			l.dev, l.known = *m.Device, true
			l.publish()
		}
	case protocol.TypeSleepRequest:
		l.startSleep()
	default:
		l.o.Log.Warn("unknown message from kindle", "type", m.Type)
	}
}

func (l *loop) command(c Command) {
	l.o.Log.Info("command", "type", c.Type, "light", c.Light, "refresh", c.Refresh)
	switch c.Type {
	case "light":
		light := min(100, max(0, c.Light))
		if l.k == nil || l.asleep {
			// A suspended Kindle gets it when it next wakes.
			l.pendingLight = &light
		}
		if l.k != nil {
			l.sendMsg(protocol.Message{Type: protocol.TypeSetLight, Light: &light})
		}
	case "sleep":
		l.startSleep()
	case "wake":
		if l.asleep {
			// A suspended Kindle hears it at its next scheduled wake.
			l.pendingWake = true
		}
	case "refresh":
		l.refresh = max(0, c.Refresh)
		if l.refresh > 0 && l.refresh < minRefresh {
			l.refresh = minRefresh
		}
		l.o.Log.Info("refresh interval", "every", l.refresh)
		// A suspended Kindle gets it at its next scheduled wake. Zero asks
		// for a live panel, so it stays awake then.
		if l.asleep && l.refresh == 0 {
			l.pendingWake = true
		}
		l.sendRefresh()
		l.publish()
	}
}

func (l *loop) sendRefresh() {
	secs := int(l.refresh / time.Second)
	l.sendMsg(protocol.Message{Type: protocol.TypeSetRefresh, RefreshEvery: &secs})
}

// changed starts or extends the quiet period after the page drew.
func (l *loop) changed() {
	l.dirty = true
	quiet := l.o.Quiet
	if l.touching {
		quiet = max(l.o.Quiet/4, 30*time.Millisecond)
	}
	l.quiet.set(quiet)
	if !l.maxWait.running() {
		l.maxWait.set(l.o.MaxWait)
	}
}

// flush sends what changed since the last frame, unless the Kindle is
// still drawing that one; its ack calls flush again.
func (l *loop) flush() {
	if l.k == nil || l.inflight != 0 || !l.dirty {
		return
	}
	img, err := l.o.Page.Capture()
	if err != nil {
		l.o.Log.Warn("capture", "err", err)
		return
	}
	l.dirty = false
	bounds := img.Bounds()
	var r image.Rectangle
	mode := protocol.Content
	switch {
	case l.whole || l.shown == nil || l.shown.Bounds() != bounds:
		r = bounds
		if l.full {
			mode = protocol.Full
		}
		l.whole, l.full, l.partials, l.fast = false, false, 0, image.Rectangle{}
	case l.touching:
		r = Changed(l.shown, img)
		mode = protocol.Fast
		l.fast = l.fast.Union(r)
	default:
		r = Changed(l.shown, img).Union(l.fast)
		l.fast = image.Rectangle{}
		if !r.Empty() {
			l.partials++
		}
		if l.partials >= l.o.FullRefreshEvery {
			r, mode, l.partials = bounds, protocol.Full, 0
		}
	}
	l.shown = img
	if r.Empty() {
		return
	}
	b, err := Encode(img, r)
	if err != nil {
		l.o.Log.Warn("encode", "err", err)
		return
	}
	l.seq++
	l.inflight = l.seq
	l.o.Log.Debug("frame", "seq", l.seq, "rect", r, "mode", mode, "bytes", len(b))
	l.k.send(outbound{binary: true, data: protocol.EncodeFrame(protocol.Frame{Seq: l.seq, Rect: r, Mode: mode, PNG: b})})
}

// finish completes a sleep or a timer wake once the panel is current.
func (l *loop) finish() {
	if l.k == nil || l.inflight != 0 || l.dirty || l.quiet.running() {
		return
	}
	switch {
	case l.sleeping:
		if !l.sleepMin.running() {
			l.sendSleep()
		}
	case l.timerWake:
		l.endTimerWake()
	}
}

func (l *loop) startSleep() {
	if l.k == nil || l.asleep {
		return
	}
	l.o.Log.Info("going to sleep")
	l.sleeping, l.asleep = true, true
	if l.fingers > 0 {
		// The Kindle stops sending touches, so lift the fingers here; the
		// sleep screen then goes out with all 16 grays.
		if err := l.o.Page.Touch(nil, l.fingers); err != nil {
			l.o.Log.Warn("touch", "err", err)
		}
		l.touching, l.fingers = false, 0
	}
	l.publish()
	l.sleepBy.set(sleepGrace)
	l.sleepMin.set(sleepSettle)
	// The page redraws for its sleep state; finish sends sleep after.
	l.changed()
}

func (l *loop) sendSleep() {
	l.sleeping = false
	l.sleepBy.stop()
	l.sleepMin.stop()
	l.sendMsg(protocol.Message{Type: protocol.TypeSleep})
}

func (l *loop) endTimerWake() {
	l.timerWake = false
	l.timerBy.stop()
	if l.pendingWake {
		l.o.Log.Info("waking on request")
		l.pendingWake, l.asleep = false, false
		l.sendMsg(protocol.Message{Type: protocol.TypeStay})
		l.publish()
		return
	}
	l.sendMsg(protocol.Message{Type: protocol.TypeSleep})
}

func (l *loop) sendMsg(m protocol.Message) {
	if l.k != nil {
		l.k.send(outbound{data: protocol.Marshal(m)})
	}
}

func (l *loop) publish() {
	size := l.o.Page.Size()
	s := PageState{Connected: l.k != nil, Asleep: l.asleep, Charging: l.dev.Charging, Width: size.X, Height: size.Y}
	if l.known {
		light := l.dev.Light
		s.Light = &light
		if l.dev.Battery >= 0 {
			battery := l.dev.Battery
			s.Battery = &battery
		}
	}
	l.o.Page.SetState(s)
	st := Status{State: "offline", Device: l.dev, Known: l.known, Refresh: l.refresh}
	switch {
	case l.asleep:
		st.State = "asleep"
	case l.k != nil:
		st.State = "awake"
	}
	l.o.Publish(st)
}
