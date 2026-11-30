// Package mcpserver gives an assistant tools for the Kindle over MCP
// (Streamable HTTP): its status, a screenshot of the page, which page to
// show and the refresh interval.
package mcpserver

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"kindle-satellite/internal/render"
)

// Page is the browser tab, replaced in tests.
type Page interface {
	URL() string
	Navigate(ctx context.Context, url string) error
	Size() image.Point
	Capture() (*image.Gray, error)
}

type Options struct {
	Token string
	// Home is the configured page, which open_url goes back to without a
	// URL. It may be a file:// URL; the tool itself opens only http(s).
	Home string
	Page Page
	// SetRefresh changes the refresh interval.
	SetRefresh func(time.Duration) error
	Log        *slog.Logger
}

// Server serves /mcp.
type Server struct {
	o       Options
	handler http.Handler

	mu     sync.Mutex
	status render.Status
}

const navigateTimeout = 30 * time.Second

func New(o Options) *Server {
	s := &Server{o: o, status: render.Status{State: "offline"}}
	srv := mcp.NewServer(&mcp.Implementation{Name: "kindle-satellite", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "status",
		Description: "The Kindle's e-ink screen: whether it is awake, asleep or offline, battery, " +
			"front light, refresh interval, its size in screen pixels, and the URL it shows.",
	}, s.statusTool)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "screenshot",
		Description: "A grayscale PNG of the page the Kindle shows, as the renderer draws it. " +
			"An asleep or offline Kindle may still show an older frame.",
	}, s.screenshot)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "open_url",
		Description: "Show an http(s) page on the Kindle. Leave url empty to go back to the " +
			"default page. Design for 16 grays and slow refresh: no animations.",
	}, s.openURL)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "set_refresh",
		Description: "How often, in minutes, a sleeping Kindle wakes to redraw. 0 keeps it awake " +
			"and redraws whenever the page changes; otherwise at least 1, at most 1440.",
	}, s.setRefresh)
	s.handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	return s
}

// Publish records the Kindle's status for the status tool.
func (s *Server) Publish(st render.Status) {
	s.mu.Lock()
	s.status = st
	s.mu.Unlock()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	if subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+s.o.Token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.handler.ServeHTTP(w, r)
}

type statusOut struct {
	// State is awake, asleep or offline.
	State          string `json:"state"`
	Battery        *int   `json:"battery,omitempty"`
	Charging       bool   `json:"charging"`
	Light          *int   `json:"light,omitempty"`
	RefreshMinutes int    `json:"refresh_minutes"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	URL            string `json:"url"`
	DefaultURL     string `json:"default_url"`
}

func (s *Server) statusTool(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, statusOut, error) {
	s.mu.Lock()
	st := s.status
	s.mu.Unlock()
	out := statusOut{
		State:          st.State,
		Charging:       st.Device.Charging,
		RefreshMinutes: int(st.Refresh / time.Minute),
		URL:            s.o.Page.URL(),
		DefaultURL:     s.o.Home,
	}
	if st.Known {
		light := st.Device.Light
		out.Light = &light
		if st.Device.Battery >= 0 {
			battery := st.Device.Battery
			out.Battery = &battery
		}
	}
	size := s.o.Page.Size()
	out.Width, out.Height = size.X, size.Y
	return nil, out, nil
}

func (s *Server) screenshot(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
	img, err := s.o.Page.Capture()
	if err != nil {
		return nil, nil, fmt.Errorf("capture: %w", err)
	}
	var b bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, img); err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: b.Bytes(), MIMEType: "image/png"}}}, nil, nil
}

type openIn struct {
	URL string `json:"url,omitempty" jsonschema:"an http or https URL; empty for the default page"`
}

type openOut struct {
	URL string `json:"url"`
}

func (s *Server) openURL(ctx context.Context, _ *mcp.CallToolRequest, in openIn) (*mcp.CallToolResult, openOut, error) {
	target := in.URL
	if target == "" {
		target = s.o.Home
	} else if u, err := url.Parse(target); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		// Not file:// and the like: the renderer's secrets are files.
		return nil, openOut{}, errors.New("url must be http or https")
	}
	ctx, cancel := context.WithTimeout(ctx, navigateTimeout)
	defer cancel()
	s.o.Log.Info("open url", "url", target)
	if err := s.o.Page.Navigate(ctx, target); err != nil {
		return nil, openOut{}, fmt.Errorf("load %s: %w", target, err)
	}
	return nil, openOut{URL: target}, nil
}

type refreshIn struct {
	Minutes int `json:"minutes" jsonschema:"0 to stay awake, or 1 to 1440"`
}

type refreshOut struct {
	RefreshMinutes int `json:"refresh_minutes"`
}

func (s *Server) setRefresh(_ context.Context, _ *mcp.CallToolRequest, in refreshIn) (*mcp.CallToolResult, refreshOut, error) {
	if in.Minutes < 0 || in.Minutes > 1440 {
		return nil, refreshOut{}, errors.New("minutes must be 0 to 1440")
	}
	if err := s.o.SetRefresh(time.Duration(in.Minutes) * time.Minute); err != nil {
		return nil, refreshOut{}, err
	}
	return nil, refreshOut{RefreshMinutes: in.Minutes}, nil
}
