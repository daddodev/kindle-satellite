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
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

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

// chromium returns the first browser on PATH that runs. Some systems have
// a chromium-browser that only says to install a snap.
func chromium(t *testing.T) string {
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if err := exec.Command(p, "--version").Run(); err == nil {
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
		// CI runners do not let Chromium create the user namespaces its
		// sandbox needs.
		Path: path, NoSandbox: os.Getenv("CI") != "", URL: srv.URL, Size: size, Commands: commands,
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

// A browser that exits at once must fail StartBrowser, not panic: a second
// start on the same chromedp context closed a closed channel.
func TestBrowserThatExits(t *testing.T) {
	exits, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true in PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := StartBrowser(ctx, BrowserOptions{
		Path: exits, URL: "about:blank", Size: image.Pt(10, 10),
		Commands: make(chan Command), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		b.Close()
		t.Fatal("started a browser that exits")
	}
	time.Sleep(200 * time.Millisecond)
}

// When the Chromium process dies, Done must close so that the renderer exits
// and gets restarted. chromedp ends the tab's context before the tab reports
// a detach, so watching the detach alone never fires.
func TestBrowserDoneWhenChromiumDies(t *testing.T) {
	path := chromium(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := StartBrowser(ctx, BrowserOptions{
		Path: path, NoSandbox: os.Getenv("CI") != "", URL: "about:blank", Size: image.Pt(100, 100),
		Commands: make(chan Command), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	done := b.Done()
	select {
	case <-done:
		t.Fatal("done before Chromium died")
	default:
	}
	proc := chromedp.FromContext(b.ctx).Browser.Process()
	if proc == nil {
		t.Fatal("no Chromium process")
	}
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Done did not close after Chromium died")
	}
}

// With a scale the page is smaller in CSS pixels, captures stay in screen
// pixels and touches land where the finger was. Storage reaches only the
// configured origin.
func TestBrowserScaleAndStorage(t *testing.T) {
	path := chromium(t)
	page := `<!doctype html><script>
window.touched = null
addEventListener("touchstart", (e) => { touched = [e.touches[0].clientX, e.touches[0].clientY] })
</script>`
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, page) }))
	defer home.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, page) }))
	defer other.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	size := image.Pt(300, 400)
	b, err := StartBrowser(ctx, BrowserOptions{
		Path: path, NoSandbox: os.Getenv("CI") != "", URL: home.URL, Size: size, Scale: 2,
		Storage: map[string]string{"login": `{"token":"t"}`}, Commands: make(chan Command, 4),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	eval := func(expr string) string {
		t.Helper()
		out, err := chromedp.Run(b.ctx, chromedp.Evaluate[string](expr))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := eval(`JSON.stringify([innerWidth, innerHeight, devicePixelRatio, localStorage.getItem("login")])`); got != `[150,200,2,"{\"token\":\"t\"}"]` {
		t.Fatalf("page sees %s", got)
	}
	img, err := b.Capture()
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Size() != size {
		t.Fatalf("capture %v, want %v", img.Bounds(), size)
	}
	if err := b.Touch([]protocol.Point{{X: 200, Y: 300}}, 0); err != nil {
		t.Fatal(err)
	}
	if got := eval(`JSON.stringify(touched)`); got != `[100,150]` {
		t.Fatalf("touch at %s, want [100,150]", got)
	}
	b.Touch(nil, 1)

	if err := b.Navigate(ctx, other.URL); err != nil {
		t.Fatal(err)
	}
	if b.URL() != other.URL {
		t.Fatalf("URL %q", b.URL())
	}
	if got := eval(`String(localStorage.getItem("login"))`); got != "null" {
		t.Fatalf("other origin got storage %s", got)
	}
}
