// Package power sleeps and wakes the Kindle through powerd. With the Kindle
// UI paused, the dashboard reads the power button itself and drives powerd.
//
// powerd's cycle: powerButton moves it from active to the screen saver.
// About a minute later it announces readyToSuspend and suspends; that is
// the moment to set an RTC wake alarm. After the alarm it reports
// wakeupFromSuspend and stays in the screen saver, so it suspends again
// unless something wakes it. A press of the power button wakes it to
// active and reports outOfScreenSaver.
package power

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type Event int

const (
	ScreenSaver Event = iota
	Active
	Resumed
	ReadyToSuspend
)

func (e Event) String() string {
	return [...]string{"screen saver", "active", "resumed", "ready to suspend"}[e]
}

var events = map[string]Event{
	"goingToScreenSaver": ScreenSaver,
	"outOfScreenSaver":   Active,
	"wakeupFromSuspend":  Resumed,
	"readyToSuspend":     ReadyToSuspend,
}

// Watch sends powerd's events until ctx ends. It returns at once off the
// Kindle, where lipc is missing.
func Watch(ctx context.Context, out chan<- Event, log *slog.Logger) {
	for ctx.Err() == nil {
		err := watch(ctx, out)
		if errors.Is(err, exec.ErrNotFound) {
			return
		}
		if ctx.Err() == nil {
			log.Warn("powerd events stopped", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func watch(ctx context.Context, out chan<- Event) error {
	cmd := exec.CommandContext(ctx, "lipc-wait-event", "-m", "com.lab126.powerd", "goingToScreenSaver,outOfScreenSaver,wakeupFromSuspend,readyToSuspend")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		name, _, _ := strings.Cut(lines.Text(), " ")
		if ev, ok := events[name]; ok {
			select {
			case out <- ev:
			case <-ctx.Done():
			}
		}
	}
	return cmd.Wait()
}

// AllowSuspend tells powerd whether it may suspend. start.sh blocks the
// screen saver so that the dashboard stays on; that block has to be lifted
// for powerd to suspend after a power button press.
func AllowSuspend(ctx context.Context, allow bool) error {
	value := "1"
	if allow {
		value = "0"
	}
	return set(ctx, "powerd", "preventScreenSaver", value)
}

// Sleep moves powerd to the screen saver, as a press of the power button
// would. It first lifts the screen saver block, and presses only if
// powerd has not started going to sleep on its own.
func Sleep(ctx context.Context) error {
	if err := AllowSuspend(ctx, true); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(500 * time.Millisecond):
	}
	if State(ctx) != "active" {
		return nil
	}
	return set(ctx, "powerd", "powerButton", "1")
}

// Wake brings powerd back to active and blocks the screen saver again.
func Wake(ctx context.Context) error {
	if State(ctx) != "active" {
		if err := set(ctx, "powerd", "wakeUp", "1"); err != nil {
			return err
		}
	}
	return AllowSuspend(ctx, false)
}

// Enforce moves powerd to the screen saver or back to active if it is not
// there already. The PMIC reports each button press twice, and in the
// screen saver powerd reacts to both itself.
func Enforce(ctx context.Context, asleep bool) error {
	switch current := State(ctx); {
	case current == "":
		return nil
	case asleep && current == "active":
		return set(ctx, "powerd", "powerButton", "1")
	case !asleep && current != "active":
		return set(ctx, "powerd", "wakeUp", "1")
	}
	return nil
}

// SetAlarm wakes the Kindle after d. powerd accepts it between
// readyToSuspend and the suspend.
func SetAlarm(ctx context.Context, d time.Duration) error {
	return set(ctx, "powerd", "rtcWakeup", strconv.Itoa(int(d.Seconds())))
}

// DeferSuspend keeps powerd from suspending for d, so a timer wake has time
// to bring up Wi-Fi and update the panel.
func DeferSuspend(ctx context.Context, d time.Duration) error {
	return set(ctx, "powerd", "deferSuspend", strconv.Itoa(int(d.Seconds())))
}

// State is powerd's state, such as "active" or "screenSaver", or empty off
// the Kindle.
func State(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "lipc-get-prop", "com.lab126.powerd", "state").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// WaitForWiFi turns Wi-Fi on and waits until wifid reports a connection or
// ctx ends. Off the Kindle it returns at once.
func WaitForWiFi(ctx context.Context) error {
	if err := set(ctx, "wifid", "enable", "1"); errors.Is(err, exec.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	for {
		b, err := exec.CommandContext(ctx, "lipc-get-prop", "com.lab126.wifid", "cmState").Output()
		if err == nil && strings.TrimSpace(string(b)) == "CONNECTED" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func set(ctx context.Context, service, name, value string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "lipc-set-prop", "com.lab126."+service, name, value).Run()
}
