package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"kindle-satellite/internal/protocol"
	"kindle-satellite/internal/render"
)

type fakePage struct {
	mu  sync.Mutex
	url string
}

func (p *fakePage) URL() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.url
}

func (p *fakePage) Navigate(_ context.Context, u string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.url = u
	return nil
}

func (p *fakePage) Size() image.Point { return image.Pt(4, 2) }

func (p *fakePage) Capture() (*image.Gray, error) {
	img := image.NewGray(image.Rect(0, 0, 4, 2))
	img.Pix[0] = 0x80
	return img, nil
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func start(t *testing.T) (*mcp.ClientSession, *Server, *fakePage, *[]time.Duration, string) {
	t.Helper()
	page := &fakePage{url: "https://home.example/"}
	var refreshes []time.Duration
	s := New(Options{
		Token: "secret",
		Home:  "https://home.example/",
		Page:  page,
		SetRefresh: func(d time.Duration) error {
			refreshes = append(refreshes, d)
			return nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   srv.URL,
		HTTPClient: &http.Client{Transport: bearer("secret")},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, s, page, &refreshes, srv.URL
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestUnauthorized(t *testing.T) {
	_, _, _, _, url := start(t)
	res, err := http.Post(url, "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", res.StatusCode)
	}
}

func TestTools(t *testing.T) {
	cs, s, page, refreshes, _ := start(t)

	s.Publish(render.Status{State: "awake", Known: true, Device: protocol.Device{Battery: 76, Light: 20}, Refresh: 15 * time.Minute})
	res := call(t, cs, "status", map[string]any{})
	var st statusOut
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &st); err != nil || res.IsError {
		t.Fatalf("status %s %v", b, err)
	}
	if st.State != "awake" || st.Battery == nil || *st.Battery != 76 || st.RefreshMinutes != 15 || st.Width != 4 || st.URL != "https://home.example/" {
		t.Fatalf("status %s", b)
	}

	res = call(t, cs, "screenshot", map[string]any{})
	img, ok := res.Content[0].(*mcp.ImageContent)
	if !ok || img.MIMEType != "image/png" {
		t.Fatalf("screenshot %#v", res.Content)
	}
	decoded, err := png.Decode(bytes.NewReader(img.Data))
	if err != nil || decoded.Bounds().Size() != image.Pt(4, 2) {
		t.Fatalf("screenshot png %v %v", decoded, err)
	}

	if res := call(t, cs, "open_url", map[string]any{"url": "https://other.example/a"}); res.IsError || page.URL() != "https://other.example/a" {
		t.Fatalf("open_url %v, page at %s", res.Content, page.URL())
	}
	// The renderer's secrets are files; the tool must not show them.
	for _, bad := range []string{"file:///etc/renderer/secrets/kindle-token", "javascript:alert(1)", "https://"} {
		if res := call(t, cs, "open_url", map[string]any{"url": bad}); !res.IsError {
			t.Fatalf("open_url %q accepted", bad)
		}
	}
	if page.URL() != "https://other.example/a" {
		t.Fatalf("page moved to %s", page.URL())
	}
	if res := call(t, cs, "open_url", map[string]any{}); res.IsError || page.URL() != "https://home.example/" {
		t.Fatalf("open_url without url went to %s", page.URL())
	}

	call(t, cs, "set_refresh", map[string]any{"minutes": 0})
	call(t, cs, "set_refresh", map[string]any{"minutes": 30})
	if res := call(t, cs, "set_refresh", map[string]any{"minutes": 2000}); !res.IsError {
		t.Fatal("set_refresh accepted 2000")
	}
	if len(*refreshes) != 2 || (*refreshes)[0] != 0 || (*refreshes)[1] != 30*time.Minute {
		t.Fatalf("refreshes %v", *refreshes)
	}
}
