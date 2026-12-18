package satellite

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kindle-satellite/internal/power"
	"kindle-satellite/internal/protocol"
	"kindle-satellite/internal/render"
)

var size = image.Pt(120, 160)

// page stands in for Chromium. It draws a black bar when the state says
// the Kindle is going to sleep, as a page's sleep screen would.
type page struct {
	// sleepDelay is how long the page takes to draw its sleep screen.
	sleepDelay time.Duration

	mu      sync.Mutex
	img     *image.Gray
	changes chan struct{}
	touches [][]protocol.Point
	states  []render.PageState
}

func newPage() *page {
	img := image.NewGray(image.Rectangle{Max: size})
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	return &page{img: img, changes: make(chan struct{}, 1)}
}

func (p *page) Changes() <-chan struct{} { return p.changes }
func (p *page) Size() image.Point        { return size }
func (p *page) Resize(image.Point) error { return nil }
func (p *page) Capture() (*image.Gray, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := image.NewGray(p.img.Bounds())
	copy(c.Pix, p.img.Pix)
	return c, nil
}

func (p *page) Touch(pts []protocol.Point, prev int) error {
	p.mu.Lock()
	p.touches = append(p.touches, pts)
	p.mu.Unlock()
	return nil
}

func (p *page) SetState(s render.PageState) {
	p.mu.Lock()
	prev := len(p.states) > 0 && p.states[len(p.states)-1].Asleep
	p.states = append(p.states, s)
	p.mu.Unlock()
	if s.Asleep && !prev {
		go func() {
			time.Sleep(p.sleepDelay)
			p.paint(image.Rect(0, 150, 120, 160), color.Gray{})
		}()
	}
}

func (p *page) paint(r image.Rectangle, c color.Gray) {
	p.mu.Lock()
	draw.Draw(p.img, r, image.NewUniform(c), image.Point{}, draw.Src)
	p.mu.Unlock()
	select {
	case p.changes <- struct{}{}:
	default:
	}
}

func (p *page) lastState() render.PageState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.states[len(p.states)-1]
}

type frame struct {
	rect image.Rectangle
	mode protocol.Mode
}

type panel struct {
	mu      sync.Mutex
	frames  []frame
	notices []string
}

func (d *panel) Size() image.Point { return size }
func (d *panel) Close() error      { return nil }
func (d *panel) Draw(r image.Rectangle, b []byte, mode protocol.Mode) error {
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.frames = append(d.frames, frame{image.Rectangle{Min: r.Min, Max: r.Min.Add(img.Bounds().Size())}, mode})
	d.mu.Unlock()
	return nil
}

func (d *panel) Notice(text string) error {
	d.mu.Lock()
	d.notices = append(d.notices, text)
	d.mu.Unlock()
	return nil
}

func (d *panel) last() (frame, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.frames) == 0 {
		return frame{}, 0
	}
	return d.frames[len(d.frames)-1], len(d.frames)
}

type powerd struct {
	mu    sync.Mutex
	calls []string
}

func (p *powerd) record(s string) error {
	p.mu.Lock()
	p.calls = append(p.calls, s)
	p.mu.Unlock()
	return nil
}

func (p *powerd) has(s string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.calls {
		if c == s {
			return true
		}
	}
	return false
}

func (p *powerd) Sleep(context.Context) error         { return p.record("sleep") }
func (p *powerd) Wake(context.Context) error          { return p.record("wake") }
func (p *powerd) Enforce(context.Context, bool) error { return nil }
func (p *powerd) WaitForWiFi(context.Context) error   { return nil }
func (p *powerd) SetAlarm(_ context.Context, d time.Duration) error {
	return p.record("alarm " + d.String())
}
func (p *powerd) DeferSuspend(_ context.Context, d time.Duration) error {
	return p.record("defer " + d.String())
}

type device struct {
	mu    sync.Mutex
	light int
}

func (d *device) Battery(context.Context) (int, bool) { return 64, false }
func (d *device) Light(context.Context) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.light
}
func (d *device) SetLight(_ context.Context, p int) (int, error) {
	d.mu.Lock()
	d.light = p
	d.mu.Unlock()
	return p, nil
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// clock is a wall clock that moves only when a test says so, as across a
// suspend.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type rig struct {
	clock    *clock
	page     *page
	panel    *panel
	power    *powerd
	device   *device
	touches  chan []protocol.Point
	presses  chan struct{}
	events   chan power.Event
	commands chan render.Command
	// drop closes the Kindle's current connection from the server side.
	drop func()

	mu       sync.Mutex
	statuses []render.Status
}

func (r *rig) status() render.Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.statuses) == 0 {
		return render.Status{}
	}
	return r.statuses[len(r.statuses)-1]
}

// powerd sends ev and waits until the Kindle handled it: the loop takes the
// next event, a screen saver report it ignores while asleep, only after.
func (r *rig) powerd(ev power.Event) {
	r.events <- ev
	r.events <- power.ScreenSaver
}

func start(t *testing.T, idle, refresh time.Duration) *rig {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		log = slog.New(slog.NewTextHandler(&testWriter{t}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	r := &rig{
		clock: &clock{now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)},
		page:  newPage(), panel: &panel{}, power: &powerd{}, device: &device{light: 30},
		touches: make(chan []protocol.Point), presses: make(chan struct{}),
		events: make(chan power.Event), commands: make(chan render.Command),
	}
	rend := render.New(render.Options{
		Token: "secret", Page: r.page, Log: log, Commands: r.commands,
		Publish: func(s render.Status) {
			r.mu.Lock()
			r.statuses = append(r.statuses, s)
			r.mu.Unlock()
		},
		Quiet: 20 * time.Millisecond, MaxWait: 100 * time.Millisecond, FullRefreshEvery: 30,
		Refresh: refresh,
	})
	var mu sync.Mutex
	var cancelConn context.CancelFunc
	r.drop = func() {
		mu.Lock()
		defer mu.Unlock()
		if cancelConn != nil {
			cancelConn()
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithCancel(req.Context())
		mu.Lock()
		cancelConn = cancel
		mu.Unlock()
		rend.ServeHTTP(w, req.WithContext(ctx))
	}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		srv.CloseClientConnections()
		srv.Close()
	})
	go rend.Run(ctx)
	c := &Client{
		URL: "ws" + strings.TrimPrefix(srv.URL, "http") + protocol.Path, Token: "secret",
		Display: r.panel, Device: r.device, Power: r.power, Log: log,
		Touches: r.touches, Presses: r.presses, PowerEvents: r.events,
		IdleSleep: idle, clock: r.clock.Now,
	}
	go c.Run(ctx)
	return r
}

type testWriter struct{ t *testing.T }

func (w *testWriter) Write(b []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(b)))
	return len(b), nil
}

func TestStreamsChangesAndTouches(t *testing.T) {
	r := start(t, 0, 0)
	eventually(t, "first frame", func() bool {
		f, n := r.panel.last()
		return n == 1 && f.mode == protocol.Full && f.rect == image.Rectangle{Max: size}
	})
	if s := r.status(); s.State != "awake" || s.Device.Battery != 64 || s.Device.Light != 30 {
		t.Fatalf("status %+v", s)
	}

	r.page.paint(image.Rect(10, 10, 30, 20), color.Gray{})
	eventually(t, "partial frame", func() bool {
		f, n := r.panel.last()
		return n == 2 && f.mode == protocol.Content && f.rect == image.Rect(10, 10, 30, 20)
	})

	// While a finger is down the page's changes go out as two-level
	// frames, and lifting it gets the area a 16-level refresh.
	r.touches <- []protocol.Point{{X: 50, Y: 60}}
	eventually(t, "touch replay", func() bool {
		r.page.mu.Lock()
		defer r.page.mu.Unlock()
		return len(r.page.touches) == 1
	})
	r.page.paint(image.Rect(40, 50, 60, 70), color.Gray{0x88})
	eventually(t, "fast frame", func() bool {
		f, n := r.panel.last()
		return n == 3 && f.mode == protocol.Fast && f.rect == image.Rect(40, 50, 60, 70)
	})
	r.touches <- nil
	eventually(t, "cleanup frame", func() bool {
		f, n := r.panel.last()
		return n == 4 && f.mode == protocol.Content && f.rect == image.Rect(40, 50, 60, 70)
	})

	r.commands <- render.Command{Type: "light", Light: 70}
	eventually(t, "light status", func() bool { return r.status().Device.Light == 70 })
	if light := r.page.lastState().Light; light == nil || *light != 70 {
		t.Fatalf("page light %v", light)
	}
}

func TestPowerButtonSleepsAfterSleepScreen(t *testing.T) {
	r := start(t, 0, 0)
	// The page takes longer than the quiet period to draw its sleep
	// screen, and a finger is still down when the button is pressed.
	r.page.sleepDelay = 300 * time.Millisecond
	eventually(t, "first frame", func() bool { _, n := r.panel.last(); return n == 1 })
	r.touches <- []protocol.Point{{X: 5, Y: 5}}
	eventually(t, "touch replay", func() bool {
		r.page.mu.Lock()
		defer r.page.mu.Unlock()
		return len(r.page.touches) == 1
	})
	r.presses <- struct{}{}
	eventually(t, "sleep", func() bool { return r.power.has("sleep") })
	f, _ := r.panel.last()
	if f.rect != image.Rect(0, 150, 120, 160) || f.mode != protocol.Content {
		t.Fatalf("sleep screen frame %+v", f)
	}
	r.page.mu.Lock()
	lifted := r.page.touches[len(r.page.touches)-1] == nil
	r.page.mu.Unlock()
	if !lifted {
		t.Fatal("finger still down in the page")
	}
	if s := r.status(); s.State != "asleep" {
		t.Fatalf("status %q", s.State)
	}
	if !r.page.lastState().Asleep {
		t.Fatal("page state not asleep")
	}
}

func TestIdleSleepAndTimerWake(t *testing.T) {
	r := start(t, 150*time.Millisecond, 15*time.Minute)
	eventually(t, "idle sleep", func() bool { return r.power.has("sleep") })

	// powerd suspends with an alarm, and the alarm wakes the Kindle.
	r.powerd(power.ReadyToSuspend)
	eventually(t, "alarm", func() bool { return r.power.has("alarm 15m0s") })
	r.clock.Add(15 * time.Minute)
	r.events <- power.Resumed
	eventually(t, "timer wake frame", func() bool {
		f, n := r.panel.last()
		return n == 3 && f.rect == image.Rectangle{Max: size} && f.mode == protocol.Content
	})
	// Nothing asked to wake it, so the renderer sends it back to sleep.
	eventually(t, "back to sleep", func() bool { return r.power.has("defer 0s") })
	if r.power.has("wake") {
		t.Fatal("woke without a request")
	}

	// Wake asked while asleep happens at the next scheduled wake.
	r.commands <- render.Command{Type: "wake"}
	r.powerd(power.ReadyToSuspend)
	r.clock.Add(15 * time.Minute)
	r.events <- power.Resumed
	eventually(t, "stay", func() bool { return r.power.has("wake") })
	eventually(t, "awake status", func() bool { return r.status().State == "awake" })
}

func TestReconnectWhileAsleepStaysAsleep(t *testing.T) {
	r := start(t, 0, 0)
	eventually(t, "first frame", func() bool { _, n := r.panel.last(); return n == 1 })
	r.presses <- struct{}{}
	eventually(t, "sleep", func() bool { return r.power.has("sleep") })
	_, frames := r.panel.last()

	// The link drops before powerd suspends; the Kindle redials.
	r.drop()
	eventually(t, "redrawn after reconnect", func() bool { _, n := r.panel.last(); return n > frames })
	time.Sleep(100 * time.Millisecond)
	if s := r.status(); s.State != "asleep" {
		t.Fatalf("status %q after reconnect", s.State)
	}
	if !r.page.lastState().Asleep {
		t.Fatal("page woke on reconnect")
	}
	if r.power.has("wake") {
		t.Fatal("Kindle woke on reconnect")
	}
}

func TestZeroRefreshStaysAwake(t *testing.T) {
	r := start(t, 100*time.Millisecond, 0)
	eventually(t, "first frame", func() bool { _, n := r.panel.last(); return n == 1 })
	time.Sleep(300 * time.Millisecond)
	if r.power.has("sleep") {
		t.Fatal("idle sleep with refresh 0")
	}

	// Home Assistant sets an interval: the Kindle sleeps when idle and
	// sets its alarm to the interval.
	r.commands <- render.Command{Type: "refresh", Refresh: 20 * time.Minute}
	eventually(t, "refresh status", func() bool { return r.status().Refresh == 20*time.Minute })
	eventually(t, "idle sleep", func() bool { return r.power.has("sleep") })
	r.powerd(power.ReadyToSuspend)
	eventually(t, "alarm", func() bool { return r.power.has("alarm 20m0s") })

	// Back to 0 while suspended: the next timer wake stays awake.
	r.commands <- render.Command{Type: "refresh"}
	r.clock.Add(20 * time.Minute)
	r.events <- power.Resumed
	eventually(t, "stay", func() bool { return r.power.has("wake") })
	eventually(t, "awake status", func() bool { return r.status().State == "awake" })
}

// powerd wakes the Kindle by itself about an hour into a suspend to move to
// suspend-to-disk. That is no timer wake: the Kindle stays asleep and does
// not hold powerd up. A press of the power button still wakes it.
func TestPowerdOwnWakeStaysAsleep(t *testing.T) {
	r := start(t, 0, 0)
	eventually(t, "first frame", func() bool { _, n := r.panel.last(); return n == 1 })
	r.presses <- struct{}{}
	eventually(t, "sleep", func() bool { return r.power.has("sleep") })
	r.powerd(power.ReadyToSuspend)
	r.clock.Add(time.Hour)
	r.powerd(power.Resumed)
	if r.power.has("defer 1m30s") {
		t.Fatal("deferred powerd's suspend without a wake alarm")
	}
	if r.power.has("wake") || r.status().State != "asleep" {
		t.Fatalf("woke on powerd's own resume, status %q", r.status().State)
	}

	// The button resumes too, then powerd reports Active. Reports within
	// echo of the sleep count as its echo, so wait that out.
	time.Sleep(echo)
	r.powerd(power.Resumed)
	r.events <- power.Active
	eventually(t, "button wake", func() bool { return r.power.has("wake") })
	eventually(t, "awake status", func() bool { return r.status().State == "awake" })
}

// With an interval, a resume well before the alarm is powerd's own; the
// alarm's resume is a timer wake.
func TestResumeBeforeAlarmIsNotTimerWake(t *testing.T) {
	r := start(t, 150*time.Millisecond, 2*time.Hour)
	eventually(t, "idle sleep", func() bool { return r.power.has("sleep") })
	r.powerd(power.ReadyToSuspend)
	eventually(t, "alarm", func() bool { return r.power.has("alarm 2h0m0s") })
	r.clock.Add(time.Hour)
	r.powerd(power.Resumed)
	if r.power.has("defer 1m30s") {
		t.Fatal("treated powerd's own resume as the alarm")
	}
	// powerd announces its next suspend too: the alarm keeps its time.
	r.powerd(power.ReadyToSuspend)
	eventually(t, "alarm for the time left", func() bool { return r.power.has("alarm 1h0m0s") })
	r.clock.Add(time.Hour)
	r.events <- power.Resumed
	eventually(t, "timer wake", func() bool { return r.power.has("defer 1m30s") })
	eventually(t, "back to sleep", func() bool { return r.power.has("defer 0s") })
}
