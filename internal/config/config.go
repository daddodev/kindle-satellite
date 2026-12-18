// Package config reads the configuration of the Kindle program and of the
// renderer.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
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
	// AllowZoom forwards all raw touch gestures instead of filtering zoom.
	AllowZoom bool `yaml:"allow_zoom"`
}

type Power struct {
	// IdleSleep puts the Kindle to sleep after this long without a touch
	// while it runs on battery and the renderer's refresh interval is not
	// zero. Zero keeps it awake.
	IdleSleep time.Duration `yaml:"idle_sleep"`
}

func LoadKindle(path string) (*Kindle, error) {
	c := &Kindle{
		Display: Display{Width: 1072, Height: 1448},
		Power:   Power{IdleSleep: 3 * time.Minute},
	}
	if err := load(path, c); err != nil {
		return nil, err
	}
	var errs []error
	if c.Renderer.URL == "" {
		errs = append(errs, errors.New("set renderer.url"))
	}
	return c, errors.Join(errs...)
}

// Renderer configures the service that renders the page for the Kindle.
type Renderer struct {
	// Listen is the address for the Kindle's WebSocket, /mcp and /healthz.
	Listen string `yaml:"listen"`
	// TokenFile holds the token the Kindle sends. The RENDERER_KINDLE_TOKEN
	// environment variable overrides it.
	TokenFile string  `yaml:"token_file"`
	Page      Page    `yaml:"page"`
	Browser   Browser `yaml:"browser"`
	Frames    Frames  `yaml:"frames"`
	Kindle    Refresh `yaml:"kindle"`
	MQTT      MQTT    `yaml:"mqtt"`
	MCP       MCP     `yaml:"mcp"`
}

type Refresh struct {
	// RefreshEvery is how often a sleeping Kindle wakes to update the
	// panel, until Home Assistant or the MCP tool sets another value. Zero
	// keeps the Kindle awake and updates the panel as the page changes.
	RefreshEvery time.Duration `yaml:"refresh_every"`
}

func (r Renderer) Token() (string, error) {
	return secret("RENDERER_KINDLE_TOKEN", r.TokenFile, "token_file")
}

type Page struct {
	URL string `yaml:"url"`
	// Width and Height size the page until the Kindle reports its screen.
	Width  int `yaml:"width"`
	Height int `yaml:"height"`
	// Scale is CSS pixels to screen pixels. At 2 a 1072x1448 screen is a
	// 536x724 page with text at a readable size.
	Scale float64 `yaml:"scale"`
	// LocalStorage maps localStorage keys to files holding their values.
	// They are set for the origin of URL before each of its documents
	// runs, such as a sign-in token. Other origins never get them.
	LocalStorage map[string]string `yaml:"local_storage"`
}

// Storage reads the values of LocalStorage.
func (p Page) Storage() (map[string]string, error) {
	items := map[string]string{}
	for key, file := range p.LocalStorage {
		v, err := secret("", file, "page.local_storage."+key)
		if err != nil {
			return nil, err
		}
		items[key] = v
	}
	return items, nil
}

type Browser struct {
	// Path is the Chromium binary. Empty means search PATH.
	Path string `yaml:"path"`
	// NoSandbox turns off Chromium's sandbox, which needs user namespaces
	// that containers often do not get.
	NoSandbox bool `yaml:"no_sandbox"`
	// HostResolverRules is Chromium's --host-resolver-rules, such as
	// "MAP *.example.org 192.168.1.10" for names the pod's DNS resolves
	// to an address it cannot reach.
	HostResolverRules string `yaml:"host_resolver_rules"`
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

// MCP serves tools at /mcp for an assistant: the Kindle's status, the page
// to show and the refresh interval. Without a token it is off.
type MCP struct {
	// TokenFile holds the bearer token clients send. RENDERER_MCP_TOKEN
	// overrides it.
	TokenFile string `yaml:"token_file"`
}

// Token returns "" when the MCP endpoint is off.
func (m MCP) Token() (string, error) {
	if os.Getenv("RENDERER_MCP_TOKEN") == "" && m.TokenFile == "" {
		return "", nil
	}
	return secret("RENDERER_MCP_TOKEN", m.TokenFile, "mcp.token_file")
}

func LoadRenderer(path string) (*Renderer, error) {
	c := &Renderer{
		Listen: ":8080",
		Page:   Page{Width: 1072, Height: 1448, Scale: 1},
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
	if c.Page.Scale < 1 || c.Page.Scale > 4 {
		errs = append(errs, errors.New("page.scale must be between 1 and 4"))
	}
	if len(c.Page.LocalStorage) > 0 {
		if u, err := url.Parse(c.Page.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			errs = append(errs, errors.New("page.local_storage needs an http(s) page.url"))
		}
	}
	if c.Frames.Quiet <= 0 || c.Frames.MaxWait < c.Frames.Quiet {
		errs = append(errs, errors.New("frames.quiet must be positive and at most frames.max_wait"))
	}
	if c.Kindle.RefreshEvery != 0 && c.Kindle.RefreshEvery < time.Minute {
		errs = append(errs, errors.New("kindle.refresh_every must be zero or at least 1m"))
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

// secret reads a token from the environment variable env, if set and
// not empty, or else from file.
func secret(env, file, key string) (string, error) {
	if env != "" {
		if t := os.Getenv(env); t != "" {
			return t, nil
		}
	}
	if file == "" {
		if env == "" {
			return "", fmt.Errorf("set %s", key)
		}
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
