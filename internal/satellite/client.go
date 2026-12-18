// Package satellite is the Kindle side: it shows the renderer's frames,
// sends touches and the device's state, and sleeps and wakes the Kindle.
package satellite

import (
	"context"
	"errors"
	"image"
	"log/slog"
	"sync"
	"time"

	"kindle-satellite/internal/display"
	"kindle-satellite/internal/input"
	"kindle-satellite/internal/power"
	"kindle-satellite/internal/protocol"
)

// ErrExit means the escape gesture asked to return to the Kindle UI.
var ErrExit = errors.New("exit requested")

// Power is powerd, replaced in tests.
type Power interface {
	Sleep(ctx context.Context) error
	Wake(ctx context.Context) error
	Enforce(ctx context.Context, asleep bool) error
	SetAlarm(ctx context.Context, d time.Duration) error
	DeferSuspend(ctx context.Context, d time.Duration) error
	WaitForWiFi(ctx context.Context) error
}

// Device reads and changes the hardware, replaced in tests.
type Device interface {
	Battery(ctx context.Context) (level int, charging bool)
	Light(ctx context.Context) int
	SetLight(ctx context.Context, percent int) (int, error)
}

type Client struct {
	URL, Token string
	Display    display.Display
	Device     Device
	Power      Power
	Log        *slog.Logger

	Touches <-chan []protocol.Point
	// AllowZoom forwards multi-touch and double-tap gestures as-is.
	AllowZoom   bool
	Presses     <-chan struct{}
	PowerEvents <-chan power.Event

	// IdleSleep follows config.Power. It applies only while the
	// renderer's refresh interval is not zero.
	IdleSleep time.Duration

	// clock is the wall clock, replaced in tests.
	clock func() time.Time
}

type phase int

const (
	awake phase = iota
	// goingToSleep waits for the renderer to draw the page's sleep state.
	goingToSleep
	asleep
	// timerWake is a scheduled wake: powerd stays in the screen saver
	// while the renderer updates the panel.
	timerWake
)

func (p phase) String() string {
	return [...]string{"awake", "going to sleep", "asleep", "timer wake"}[p]
}

const (
	// sleepWait bounds how long the page gets to draw its sleep state.
	sleepWait = 6 * time.Second
	// timerWakeLimit bounds a scheduled wake that hears nothing back.
	timerWakeLimit = 90 * time.Second
	// echo ignores powerd's and the PMIC's reports of a change we just made.
	echo = 3 * time.Second
	// offlineAfter waits this long before saying the renderer is gone.
	offlineAfter = 15 * time.Second
	// alarmEarly is how much sooner than the wake alarm a resume still
	// counts as the alarm's.
	alarmEarly = time.Minute
	// minAlarm is the shortest alarm set again for the time left.
	minAlarm = 10 * time.Second
)

// alarm is a timer whose channel is nil while it is stopped, so it can sit
// in a select.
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

type run struct {
	*Client
	ctx  context.Context
	link *link

	phase     phase
	connected bool
	gen       int
	// pending is the wake of a connection asked for and not yet made.
	pending protocol.Wake
	dev     protocol.Device
	changed time.Time
	pressed time.Time
	escape  input.Escape
	touch   input.SingleTouch
	size    image.Point
	// refresh is the renderer's refresh interval: zero stays awake, more
	// sleeps when idle and sets the wake alarm. Zero until the renderer
	// says otherwise.
	refresh time.Duration
	// alarmAt is when the wake alarm set before the suspend goes off, on
	// the wall clock; zero when none is set.
	alarmAt time.Time

	idle, escapeAt, sleepBy, timerBy, offline, enforce1, enforce2 alarm
}

func (c *Client) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan linkEvent, 16)
	disp := &lockedDisplay{d: c.Display}
	r := &run{Client: c, ctx: ctx, size: c.Display.Size()}
	r.escape = input.Escape{Corner: r.size.X / 10, Hold: 3 * time.Second, Width: r.size.X}
	r.link = newLink(c.URL, c.Token, disp, events, c.Log)
	r.readDevice()
	r.link.SetHello(r.hello(protocol.WakeStart))
	go r.link.Run(ctx)
	r.resetIdle()
	if err := disp.Notice("Connessione al renderer..."); err != nil {
		c.Log.Warn("notice", "err", err)
	}

	poll := time.NewTicker(time.Minute)
	defer poll.Stop()
	wifi := make(chan struct{}, 1)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case pts := <-c.Touches:
			if r.phase != awake {
				continue
			}
			r.resetIdle()
			now := time.Now()
			if r.AllowZoom {
				r.link.Send(protocol.Message{Type: protocol.TypeTouch, Points: pts})
			} else if points, ok := r.touch.Filter(pts, now); ok {
				r.link.Send(protocol.Message{Type: protocol.TypeTouch, Points: points})
			}
			if at := r.escape.Touch(pts, now); at.IsZero() {
				r.escapeAt.stop()
			} else {
				r.escapeAt.set(time.Until(at))
			}
		case <-r.escapeAt.C:
			return ErrExit

		case <-c.Presses:
			if time.Since(r.pressed) < 2*time.Second {
				continue
			}
			c.Log.Info("power button", "phase", r.phase)
			r.pressed = time.Now()
			switch r.phase {
			case awake:
				r.startSleep()
			case asleep, timerWake:
				r.wake(true)
			}

		case ev := <-c.PowerEvents:
			r.powerEvent(ev, wifi)

		case <-wifi:
			if r.phase == timerWake && !r.connected {
				r.reconnect(protocol.WakeTimer)
			}

		case ev := <-events:
			if err := r.linkEvent(ev); err != nil {
				return err
			}

		case <-r.idle.C:
			c.Log.Info("idle, going to sleep")
			r.startSleep()
		case <-r.sleepBy.C:
			if r.phase == goingToSleep {
				c.Log.Warn("renderer did not confirm sleep")
				r.suspend()
			}
		case <-r.timerBy.C:
			if r.phase == timerWake {
				c.Log.Warn("timer wake heard nothing back; sleeping again")
				r.phase = asleep
			}
		case <-r.offline.C:
			if !r.connected && r.phase == awake {
				r.notice("Renderer non raggiungibile")
			}
		case <-r.enforce1.C:
			r.enforce()
		case <-r.enforce2.C:
			r.enforce()

		case <-poll.C:
			if r.phase != awake {
				continue
			}
			before := r.dev
			r.readDevice()
			if r.dev != before {
				r.sendState()
				if r.dev.Charging != before.Charging {
					r.resetIdle()
				}
			}
		}
	}
}

func (r *run) powerEvent(ev power.Event, wifi chan<- struct{}) {
	r.Log.Info("powerd", "event", ev, "phase", r.phase)
	recent := time.Since(r.changed) < echo
	switch ev {
	case power.ScreenSaver:
		if r.phase == awake && !recent {
			// Something else put powerd to sleep. The renderer still
			// draws the page's sleep screen and gets the Kindle's state.
			r.idle.stop()
			r.escapeAt.stop()
			r.link.Send(protocol.Message{Type: protocol.TypeSleepRequest})
			r.link.SetHello(r.hello(protocol.WakeTimer))
			r.setPhase(asleep)
		}
	case power.Active:
		if r.phase != awake && r.phase != goingToSleep && !recent {
			r.wake(true)
		}
	case power.Resumed:
		if r.phase != asleep {
			return
		}
		if !r.alarmDue() {
			// powerd wakes itself about an hour into a suspend to move to
			// suspend-to-disk, and a press of the power button resumes too
			// (it reports Active right after, which wakes the Kindle). A
			// timer wake here would defer powerd's suspend and turn Wi-Fi
			// on for nothing.
			r.Log.Info("resumed without a wake alarm; staying asleep")
			return
		}
		r.alarmAt = time.Time{}
		r.phase = timerWake
		r.timerBy.set(timerWakeLimit)
		if err := r.Power.DeferSuspend(r.ctx, timerWakeLimit); err != nil {
			r.Log.Warn("defer suspend", "err", err)
		}
		r.readDevice()
		r.reconnect(protocol.WakeTimer)
		go func() {
			ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
			defer cancel()
			if err := r.Power.WaitForWiFi(ctx); err != nil {
				r.Log.Warn("wi-fi", "err", err)
				return
			}
			select {
			case wifi <- struct{}{}:
			default:
			}
		}()
	case power.ReadyToSuspend:
		if r.phase == awake || r.phase == goingToSleep {
			return
		}
		r.phase = asleep
		r.timerBy.stop()
		if r.refresh == 0 {
			r.alarmAt = time.Time{}
			return
		}
		// powerd announces each suspend again, also the one after its own
		// resume: the Kindle keeps waiting for the alarm it has.
		d := r.refresh
		if !r.alarmAt.IsZero() {
			d = max(r.alarmAt.Sub(r.now()), minAlarm)
		}
		if err := r.Power.SetAlarm(r.ctx, d); err != nil {
			r.Log.Warn("wake alarm", "err", err)
		} else if r.alarmAt.IsZero() {
			r.alarmAt = r.now().Add(d)
		}
	}
}

// alarmDue says whether the wake alarm set before the suspend has gone off.
func (r *run) alarmDue() bool {
	return !r.alarmAt.IsZero() && !r.now().Before(r.alarmAt.Add(-alarmEarly))
}

// now is the wall clock. Go's monotonic clock stops while the Kindle is
// suspended, so times compared across a suspend must not carry it.
func (r *run) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return time.Now().Round(0)
}

func (r *run) linkEvent(ev linkEvent) error {
	switch {
	case ev.connected:
		if r.pending != "" && ev.wake != r.pending {
			// A connection that began before the reconnect; the
			// replacement follows.
			return nil
		}
		r.connected, r.gen, r.pending = true, ev.gen, ""
		r.offline.stop()
		if r.phase == awake {
			r.link.SetHello(r.hello(protocol.WakeButton))
		}
		return nil
	case ev.down:
		if ev.gen != r.gen {
			return nil
		}
		r.connected = false
		switch r.phase {
		case awake:
			r.offline.set(offlineAfter)
		case goingToSleep:
			r.suspend()
		}
		return nil
	}
	if ev.gen != r.gen {
		return nil
	}
	m := ev.msg
	switch m.Type {
	case protocol.TypeSleep:
		switch r.phase {
		case awake, goingToSleep:
			r.suspend()
		case timerWake:
			// powerd is still in the screen saver and suspends again.
			r.phase = asleep
			r.timerBy.stop()
			if err := r.Power.DeferSuspend(r.ctx, 0); err != nil {
				r.Log.Warn("defer suspend", "err", err)
			}
		}
	case protocol.TypeStay:
		if r.phase == timerWake {
			r.wake(false)
		}
	case protocol.TypeSetRefresh:
		if m.RefreshEvery == nil {
			return nil
		}
		if d := time.Duration(*m.RefreshEvery) * time.Second; d != r.refresh {
			r.Log.Info("refresh interval", "every", d)
			r.refresh = d
			r.resetIdle()
		}
	case protocol.TypeSetLight:
		if m.Light == nil {
			return nil
		}
		level, err := r.Device.SetLight(r.ctx, *m.Light)
		if err != nil {
			r.Log.Warn("front light", "err", err)
		}
		r.dev.Light = level
		r.sendState()
	default:
		r.Log.Warn("unknown message from renderer", "type", m.Type)
	}
	return nil
}

// startSleep gives the page a moment to draw its sleep state, or sleeps at
// once without a renderer.
func (r *run) startSleep() {
	if r.phase != awake {
		return
	}
	r.idle.stop()
	r.escapeAt.stop()
	if !r.connected {
		r.suspend()
		return
	}
	r.phase = goingToSleep
	r.link.Send(protocol.Message{Type: protocol.TypeSleepRequest})
	r.sleepBy.set(sleepWait)
}

func (r *run) suspend() {
	r.sleepBy.stop()
	r.idle.stop()
	if !r.connected {
		r.notice("In pausa dalle " + time.Now().Format("15:04"))
	}
	r.setPhase(asleep)
	// A reconnect before powerd suspends, or once the renderer is back
	// for a Kindle that slept offline, must not tell the renderer it is
	// awake: the renderer would draw the awake page on the sleeping panel.
	r.link.SetHello(r.hello(protocol.WakeTimer))
	if err := r.Power.Sleep(r.ctx); err != nil {
		r.Log.Warn("sleep", "err", err)
	}
}

// wake brings the Kindle back to active. reconnect replaces the
// connection, which may have died during the suspend.
func (r *run) wake(reconnect bool) {
	r.timerBy.stop()
	r.setPhase(awake)
	if err := r.Power.Wake(r.ctx); err != nil {
		r.Log.Warn("wake", "err", err)
	}
	r.readDevice()
	r.resetIdle()
	if reconnect {
		r.reconnect(protocol.WakeButton)
	} else {
		r.link.SetHello(r.hello(protocol.WakeButton))
		r.sendState()
	}
}

// reconnect replaces the connection and ignores messages until the new
// one is up.
func (r *run) reconnect(wake protocol.Wake) {
	r.connected, r.gen, r.pending = false, 0, wake
	r.link.Connect(r.hello(wake))
}

func (r *run) setPhase(p phase) {
	if p != awake {
		r.touch = input.SingleTouch{}
	}
	r.Log.Info("power", "phase", p)
	r.phase = p
	r.changed = time.Now()
	// A new sleep sets its own alarm; a wake ends the one pending.
	r.alarmAt = time.Time{}
	r.enforce1.set(time.Second)
	r.enforce2.set(2500 * time.Millisecond)
}

func (r *run) enforce() {
	if r.phase == timerWake {
		return
	}
	if err := r.Power.Enforce(r.ctx, r.phase == asleep); err != nil {
		r.Log.Warn("powerd state", "err", err)
	}
}

func (r *run) resetIdle() {
	if r.IdleSleep > 0 && r.refresh > 0 && !r.dev.Charging && r.phase == awake {
		r.idle.set(r.IdleSleep)
	} else {
		r.idle.stop()
	}
}

func (r *run) readDevice() {
	level, charging := r.Device.Battery(r.ctx)
	r.dev = protocol.Device{Battery: level, Charging: charging, Light: r.Device.Light(r.ctx)}
}

func (r *run) sendState() {
	dev := r.dev
	r.link.Send(protocol.Message{Type: protocol.TypeState, Device: &dev})
}

func (r *run) hello(wake protocol.Wake) protocol.Message {
	dev := r.dev
	return protocol.Message{Type: protocol.TypeHello, Width: r.size.X, Height: r.size.Y, Wake: wake, Device: &dev}
}

func (r *run) notice(text string) {
	if err := r.link.disp.Notice(text); err != nil {
		r.Log.Warn("notice", "err", err)
	}
}

// lockedDisplay keeps the link's frames and the client's notices from
// running FBInk at the same time.
type lockedDisplay struct {
	mu sync.Mutex
	d  display.Display
}

func (l *lockedDisplay) Size() image.Point { return l.d.Size() }

func (l *lockedDisplay) Draw(r image.Rectangle, png []byte, mode protocol.Mode) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.d.Draw(r, png, mode)
}

func (l *lockedDisplay) Notice(text string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.d.Notice(text)
}

func (l *lockedDisplay) Close() error { return l.d.Close() }
