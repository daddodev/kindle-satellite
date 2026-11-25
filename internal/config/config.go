// Package config reads the configuration of the Kindle program and of the
// renderer.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Kindle configures the program on the Kindle.
type Kindle struct {
	Renderer Endpoint `yaml:"renderer"`
	Display  Display  `yaml:"display"`
	Touch    Touch    `yaml:"touch"`
	Power    Power    `yaml:"power"`
}

// Endpoint is the renderer's WebSocket URL and the Kindle's token.
type Endpoint struct {
	// URL is e.g. wss://kindle.example.org/v1/kindle.
	URL string `yaml:"url"`
	// TokenFile holds the token the renderer expects. The SATELLITE_TOKEN
	// environment variable overrides it.
	TokenFile string `yaml:"token_file"`
}

func (e Endpoint) Token() (string, error) {
	return secret("SATELLITE_TOKEN", e.TokenFile, "renderer.token_file")
}

type Display struct {
	// FBInk is the path of the fbink binary. Empty means search the usual
	// Kindle locations.
	FBInk string `yaml:"fbink"`
	// Width and Height size the PNG backend used off the Kindle. On the
	// Kindle FBInk reports the real size.
	Width  int `yaml:"width"`
	Height int `yaml:"height"`
}

type Touch struct {
	// Device is an evdev path such as /dev/input/event1. Empty means the
	// first device that reports multi-touch positions.
	Device  string `yaml:"device"`
	SwapXY  bool   `yaml:"swap_xy"`
	InvertX bool   `yaml:"invert_x"`
	InvertY bool   `yaml:"invert_y"`
}

type Power struct {
	// IdleSleep puts the Kindle to sleep after this long without a touch
	// while it runs on battery. Zero keeps it awake.
	IdleSleep time.Duration `yaml:"idle_sleep"`
	// WakeEvery wakes a sleeping Kindle this often to update the panel and
	// report its battery. Zero sleeps until the power button.
	WakeEvery time.Duration `yaml:"wake_every"`
}

func LoadKindle(path string) (*Kindle, error) {
	c := &Kindle{
		Display: Display{Width: 1072, Height: 1448},
		Power:   Power{IdleSleep: 3 * time.Minute, WakeEvery: 15 * time.Minute},
	}
	if err := load(path, c); err != nil {
		return nil, err
	}
	var errs []error
	if c.Renderer.URL == "" {
		errs = append(errs, errors.New("set renderer.url"))
	}
	if c.Power.WakeEvery != 0 && c.Power.WakeEvery < time.Minute {
		errs = append(errs, errors.New("power.wake_every must be zero or at least 1m"))
	}
	return c, errors.Join(errs...)
}

// Renderer configures the service that renders the page for the Kindle.
type Renderer struct {
	// Listen is the address for the Kindle's WebSocket and /healthz.
	Listen string `yaml:"listen"`
	// TokenFile holds the token the Kindle sends. The RENDERER_KINDLE_TOKEN
	// environment variable overrides it.
	TokenFile string  `yaml:"token_file"`
	Page      Page    `yaml:"page"`
	Browser   Browser `yaml:"browser"`
	Frames    Frames  `yaml:"frames"`
	MQTT      MQTT    `yaml:"mqtt"`
}

func (r Renderer) Token() (string, error) {
	return secret("RENDERER_KINDLE_TOKEN", r.TokenFile, "token_file")
}

type Page struct {
	URL string `yaml:"url"`
	// Width and Height size the page until the Kindle reports its screen.
	Width  int `yaml:"width"`
	Height int `yaml:"height"`
}

type Browser struct {
	// Path is the Chromium binary. Empty means search PATH.
	Path string `yaml:"path"`
	// NoSandbox turns off Chromium's sandbox, which needs user namespaces
	// that containers often do not get.
	NoSandbox bool `yaml:"no_sandbox"`
}

type Frames struct {
	// Quiet is how long the page must stop changing before a frame goes
	// out, and MaxWait the longest a change waits while it keeps changing.
	Quiet   time.Duration `yaml:"quiet"`
	MaxWait time.Duration `yaml:"max_wait"`
	// FullRefreshEvery flashes the whole panel after this many partial
	// refreshes to clear ghosting.
	FullRefreshEvery int `yaml:"full_refresh_every"`
}

// MQTT publishes the Kindle to Home Assistant through MQTT discovery.
// Without a URL the renderer runs without it.
type MQTT struct {
	// URL is e.g. tcp://mqtt.home:1883.
	URL      string `yaml:"url"`
	Username string `yaml:"username"`
	// PasswordFile holds the password. RENDERER_MQTT_PASSWORD overrides it.
	PasswordFile    string `yaml:"password_file"`
	DiscoveryPrefix string `yaml:"discovery_prefix"`
	// DeviceID names the topics and Home Assistant's unique IDs.
	DeviceID   string `yaml:"device_id"`
	DeviceName string `yaml:"device_name"`
}

func (m MQTT) Password() (string, error) {
	if os.Getenv("RENDERER_MQTT_PASSWORD") == "" && m.PasswordFile == "" {
		return "", nil
	}
	return secret("RENDERER_MQTT_PASSWORD", m.PasswordFile, "mqtt.password_file")
}

func LoadRenderer(path string) (*Renderer, error) {
	c := &Renderer{
		Listen: ":8080",
		Page:   Page{Width: 1072, Height: 1448},
		Frames: Frames{Quiet: 200 * time.Millisecond, MaxWait: time.Second, FullRefreshEvery: 30},
		MQTT:   MQTT{DiscoveryPrefix: "homeassistant", DeviceID: "kindle_satellite", DeviceName: "Kindle"},
	}
	if err := load(path, c); err != nil {
		return nil, err
	}
	var errs []error
	if c.Page.URL == "" {
		errs = append(errs, errors.New("set page.url"))
	}
	if c.Page.Width < 1 || c.Page.Height < 1 {
		errs = append(errs, errors.New("page.width and page.height must be positive"))
	}
	if c.Frames.Quiet <= 0 || c.Frames.MaxWait < c.Frames.Quiet {
		errs = append(errs, errors.New("frames.quiet must be positive and at most frames.max_wait"))
	}
	if c.Frames.FullRefreshEvery < 1 {
		c.Frames.FullRefreshEvery = 1
	}
	return c, errors.Join(errs...)
}

func load(path string, into any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(into); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func secret(env, file, key string) (string, error) {
	if t := os.Getenv(env); t != "" {
		return t, nil
	}
	if file == "" {
		return "", fmt.Errorf("set %s or %s", key, env)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return t, nil
}
