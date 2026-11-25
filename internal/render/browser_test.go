package render

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"kindle-satellite/internal/protocol"
)

// testPage turns the top half black on a click, which a tap must cause,
// and asks for 40 % front light when the Kindle's state first arrives.
const testPage = `<!doctype html>
<style>html,body{margin:0;background:#fff}#b{width:100%;height:50vh}</style>
<div id="b"></div>
<script>
document.getElementById("b").addEventListener("click", (e) => {
  e.target.style.background = "#000"
})
let asked = false
kindle.addEventListener("state", () => {
  if (!asked) { asked = true; kindle.setLight(40) }
})
</script>`

func chromium(t *testing.T) string {
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	t.Skip("no Chromium in PATH")
	return ""
}

func TestBrowser(t *testing.T) {
	path := chromium(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, testPage)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	commands := make(chan Command, 4)
	size := image.Pt(300, 400)
	b, err := StartBrowser(ctx, BrowserOptions{
		Path: path, URL: srv.URL, Size: size, Commands: commands,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	waitChange := func(what string) {
		t.Helper()
		select {
		case <-b.Changes():
		case <-time.After(10 * time.Second):
			t.Fatalf("no change after %s", what)
		}
	}
	waitChange("load")
	img, err := b.Capture()
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Size() != size || img.GrayAt(10, 10).Y != 0xff {
		t.Fatalf("first capture %v, pixel %v", img.Bounds(), img.GrayAt(10, 10))
	}
	// Captures should come from the screencast, not a screenshot each.
	b.mu.Lock()
	last := b.last
	b.mu.Unlock()
	if cfg, err := png.DecodeConfig(bytes.NewReader(last)); err != nil || cfg.Width != size.X || cfg.Height != size.Y {
		t.Fatalf("screencast frame %+v, %v", cfg, err)
	}

	b.SetState(PageState{Connected: true, Width: size.X, Height: size.Y})
	select {
	case c := <-commands:
		if c.Type != "light" || c.Light != 40 {
			t.Fatalf("command %+v", c)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("page did not call kindle.setLight")
	}

	// Drain changes from before the tap.
	select {
	case <-b.Changes():
	default:
	}
	if err := b.Touch([]protocol.Point{{X: 100, Y: 100}}, 0); err != nil {
		t.Fatal(err)
	}
	if err := b.Touch(nil, 1); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		waitChange("tap")
		img, err = b.Capture()
		if err != nil {
			t.Fatal(err)
		}
		if img.GrayAt(10, 10).Y == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tap did not click")
		}
	}
	if img.GrayAt(10, 300).Y != 0xff {
		t.Fatalf("bottom half changed: %v", img.GrayAt(10, 300))
	}
}
