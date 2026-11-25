// Command satellite shows a page rendered elsewhere on a Kindle and sends
// back its touches. See the README for the renderer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"kindle-satellite/internal/battery"
	"kindle-satellite/internal/config"
	"kindle-satellite/internal/display"
	"kindle-satellite/internal/frontlight"
	"kindle-satellite/internal/input"
	"kindle-satellite/internal/power"
	"kindle-satellite/internal/protocol"
	"kindle-satellite/internal/satellite"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "satellite:", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "config.yaml", "configuration file")
	pngPath := flag.String("png", "", "write frames to this PNG file instead of the Kindle screen")
	verbose := flag.Bool("v", false, "log every refresh")
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := config.LoadKindle(*cfgPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	token, err := cfg.Renderer.Token()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var disp display.Display
	if *pngPath != "" {
		disp = display.NewPNG(*pngPath, cfg.Display.Width, cfg.Display.Height, log)
	} else {
		fb, err := display.NewFBInk(cfg.Display.FBInk, log)
		if err != nil {
			return err
		}
		log.Info("display", "device", fb.Device, "size", fb.Size())
		disp = fb
	}
	defer disp.Close()

	touches := make(chan []protocol.Point, 32)
	presses := make(chan struct{}, 4)
	events := make(chan power.Event, 8)
	if *pngPath == "" {
		// Without touch there is no way to quit. Return so the launcher can
		// restore the Kindle UI.
		dev, err := input.Open(cfg.Touch, disp.Size())
		if err != nil {
			return fmt.Errorf("touch: %w", err)
		}
		log.Info("touch", "device", dev.Path, "name", dev.Name, "transform", dev.Transform())
		go func() {
			if err := dev.Run(ctx, touches); err != nil {
				log.Error("touch stopped", "err", err)
				stop()
			}
		}()
		go func() {
			if err := input.WatchPowerKey(ctx, presses); err != nil && ctx.Err() == nil {
				log.Warn("power button unavailable", "err", err)
			}
		}()
		go power.Watch(ctx, events, log)
	}

	c := &satellite.Client{
		URL:         cfg.Renderer.URL,
		Token:       token,
		Display:     disp,
		Device:      &kindle{},
		Power:       powerd{},
		Log:         log,
		Touches:     touches,
		Presses:     presses,
		PowerEvents: events,
		IdleSleep:   cfg.Power.IdleSleep,
		WakeEvery:   cfg.Power.WakeEvery,
	}
	log.Info("starting", "renderer", cfg.Renderer.URL, "idle_sleep", cfg.Power.IdleSleep, "wake_every", cfg.Power.WakeEvery)
	err = c.Run(ctx)
	if errors.Is(err, satellite.ErrExit) || ctx.Err() != nil {
		return nil
	}
	return err
}

type kindle struct{ light frontlight.Light }

func (k *kindle) Battery(ctx context.Context) (int, bool) { return battery.Read(ctx) }
func (k *kindle) Light(ctx context.Context) int           { return k.light.Read(ctx) }
func (k *kindle) SetLight(ctx context.Context, percent int) (int, error) {
	return k.light.Set(ctx, percent)
}

type powerd struct{}

func (powerd) Sleep(ctx context.Context) error                { return power.Sleep(ctx) }
func (powerd) Wake(ctx context.Context) error                 { return power.Wake(ctx) }
func (powerd) Enforce(ctx context.Context, asleep bool) error { return power.Enforce(ctx, asleep) }
func (powerd) WaitForWiFi(ctx context.Context) error          { return power.WaitForWiFi(ctx) }
func (powerd) SetAlarm(ctx context.Context, d time.Duration) error {
	return power.SetAlarm(ctx, d)
}
func (powerd) DeferSuspend(ctx context.Context, d time.Duration) error {
	return power.DeferSuspend(ctx, d)
}
