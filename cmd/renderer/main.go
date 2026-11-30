// Command renderer shows a web page in Chromium and streams it to the
// Kindle, which sends back its touches. See the README.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"kindle-satellite/internal/config"
	"kindle-satellite/internal/hadevice"
	"kindle-satellite/internal/mcpserver"
	"kindle-satellite/internal/protocol"
	"kindle-satellite/internal/render"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "renderer:", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "renderer.yaml", "configuration file")
	verbose := flag.Bool("v", false, "log every frame")
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := config.LoadRenderer(*cfgPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	token, err := cfg.Token()
	if err != nil {
		return err
	}
	mcpToken, err := cfg.MCP.Token()
	if err != nil {
		return err
	}
	storage, err := cfg.Page.Storage()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	commands := make(chan render.Command, 16)
	browser, err := render.StartBrowser(ctx, render.BrowserOptions{
		Path:              cfg.Browser.Path,
		NoSandbox:         cfg.Browser.NoSandbox,
		HostResolverRules: cfg.Browser.HostResolverRules,
		URL:               cfg.Page.URL,
		Size:              image.Pt(cfg.Page.Width, cfg.Page.Height),
		Scale:             cfg.Page.Scale,
		Storage:           storage,
		Commands:          commands,
		Log:               log,
	})
	if err != nil {
		return err
	}
	defer browser.Close()
	log.Info("page loaded", "url", cfg.Page.URL)

	var publishers []func(render.Status)
	// Without Home Assistant the tool sets the interval directly; with it,
	// through Home Assistant's retained topic, so both agree.
	setRefresh := func(d time.Duration) error {
		select {
		case commands <- render.Command{Type: "refresh", Refresh: d}:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("renderer busy")
		}
	}
	if cfg.MQTT.URL != "" {
		password, err := cfg.MQTT.Password()
		if err != nil {
			return err
		}
		dev, err := hadevice.Connect(hadevice.Options{
			URL:             cfg.MQTT.URL,
			Username:        cfg.MQTT.Username,
			Password:        password,
			DiscoveryPrefix: cfg.MQTT.DiscoveryPrefix,
			DeviceID:        cfg.MQTT.DeviceID,
			DeviceName:      cfg.MQTT.DeviceName,
			Commands:        commands,
			Log:             log,
		})
		if err != nil {
			return fmt.Errorf("mqtt: %w", err)
		}
		defer dev.Close()
		publishers = append(publishers, dev.Publish)
		setRefresh = dev.SetRefresh
	}
	var tools *mcpserver.Server
	if mcpToken != "" {
		tools = mcpserver.New(mcpserver.Options{
			Token:      mcpToken,
			Home:       cfg.Page.URL,
			Page:       browser,
			SetRefresh: setRefresh,
			Log:        log,
		})
		publishers = append(publishers, tools.Publish)
	}
	publish := func(s render.Status) {
		for _, p := range publishers {
			p(s)
		}
	}

	r := render.New(render.Options{
		Token:            token,
		Page:             browser,
		Log:              log,
		Commands:         commands,
		Publish:          publish,
		Quiet:            cfg.Frames.Quiet,
		MaxWait:          cfg.Frames.MaxWait,
		FullRefreshEvery: cfg.Frames.FullRefreshEvery,
		Refresh:          cfg.Kindle.RefreshEvery,
	})
	mux := http.NewServeMux()
	mux.Handle(protocol.Path, r)
	if tools != nil {
		mux.Handle("/mcp", tools)
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok\n"))
	})
	srv := &http.Server{Addr: cfg.Listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Info("listening", "addr", l.Addr())
	errs := make(chan error, 3)
	go func() { errs <- srv.Serve(l) }()
	go func() { errs <- r.Run(ctx) }()
	go func() {
		select {
		case <-browser.Done():
			errs <- errors.New("chromium exited")
		case <-ctx.Done():
		}
	}()
	select {
	case err = <-errs:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shutdown)
	if ctx.Err() != nil {
		return nil
	}
	return err
}
