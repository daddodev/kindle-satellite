// Package render runs the page in Chromium and streams it to the Kindle:
// it watches the page for changes, sends the changed part as a frame once
// the page is quiet, and replays the Kindle's touches into the page.
package render

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"iter"
	"log/slog"
	"math"
	"net/url"
	"sync"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"kindle-satellite/internal/protocol"
)

//go:embed kindle.js
var kindleJS string

// Command is a request from the page or from Home Assistant.
type Command struct {
	// Type is "light", "sleep", "wake" or "refresh". The page cannot send
	// "refresh": Refresh comes only from Home Assistant.
	Type    string        `json:"type"`
	Light   int           `json:"light"`
	Refresh time.Duration `json:"-"`
}

// PageState is what window.kindle.state holds.
type PageState struct {
	// Connected says the Kindle holds a connection to the renderer.
	Connected bool `json:"connected"`
	// Asleep says the Kindle sleeps, or is about to.
	Asleep bool `json:"asleep"`
	// Battery is nil while unknown.
	Battery  *int `json:"battery"`
	Charging bool `json:"charging"`
	Light    *int `json:"light"`
	Width    int  `json:"width"`
	Height   int  `json:"height"`
}

// Browser is one Chromium tab showing the page.
type Browser struct {
	ctx    context.Context
	cancel context.CancelFunc
	log    *slog.Logger
	// scale is CSS pixels to screen pixels.
	scale float64

	changes chan struct{}
	// states wakes sendStates after the state changed or a page loaded.
	states chan struct{}

	mu    sync.Mutex
	url   string
	size  image.Point
	last  []byte
	state []byte
}

type BrowserOptions struct {
	// Path is the Chromium binary; empty searches PATH.
	Path string
	// NoSandbox turns off Chromium's sandbox, which needs user namespaces
	// that containers often lack.
	NoSandbox bool
	// HostResolverRules is passed to Chromium as --host-resolver-rules.
	HostResolverRules string
	URL               string
	// Size is the screen in its own pixels; Scale is CSS pixels to those.
	Size  image.Point
	Scale float64
	// Storage is set in localStorage for URL's origin before each of its
	// documents runs.
	Storage map[string]string
	// Commands gets what the page asks through window.kindle.
	Commands chan<- Command
	Log      *slog.Logger
}

// StartBrowser starts Chromium and loads the page.
func StartBrowser(ctx context.Context, o BrowserOptions) (*Browser, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.WindowSize(o.Size.X, o.Size.Y),
		chromedp.Flag("hide-scrollbars", true),
		chromedp.Flag("force-color-profile", "srgb"),
		chromedp.Flag("mute-audio", true),
	)
	if o.Path != "" {
		opts = append(opts, chromedp.ExecPath(o.Path))
	}
	if o.NoSandbox {
		opts = append(opts, chromedp.NoSandbox)
	}
	if o.HostResolverRules != "" {
		opts = append(opts, chromedp.Flag("host-resolver-rules", o.HostResolverRules))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	tabCtx, cancelTab := chromedp.NewContext(allocCtx)
	b := &Browser{
		ctx: tabCtx,
		cancel: func() {
			cancelTab()
			cancelAlloc()
		},
		log:     o.Log,
		scale:   max(1, o.Scale),
		url:     o.URL,
		changes: make(chan struct{}, 1),
		states:  make(chan struct{}, 1),
		size:    o.Size,
	}

	command := func(ctx context.Context, c Command) (bool, error) {
		switch c.Type {
		case "light", "sleep", "wake":
		default:
			return false, fmt.Errorf("unknown command %q", c.Type)
		}
		select {
		case o.Commands <- c:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	// Start Chromium before anything else. If a later call found no
	// browser, chromedp would start a second one on the same context, and
	// that panics when either exits.
	if err := chromedp.Do(tabCtx); err != nil {
		b.cancel()
		return nil, fmt.Errorf("start chromium: %w", err)
	}
	scripts := []string{kindleJS}
	if len(o.Storage) > 0 {
		s, err := storageScript(o.URL, o.Storage)
		if err != nil {
			b.cancel()
			return nil, err
		}
		scripts = append(scripts, s)
	}
	frames := chromedp.Events(tabCtx, page.ScreencastFrame)
	loads := chromedp.Events(tabCtx, page.LoadEventFired)
	err := chromedp.Do(tabCtx,
		chromedp.ExposeFunc("__kindleCommand", command),
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			for _, s := range scripts {
				if _, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: s}); err != nil {
					return err
				}
			}
			return nil
		}),
		b.emulate(o.Size),
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}},
			})
			return err
		}),
	)
	if err != nil {
		b.cancel()
		return nil, fmt.Errorf("start chromium: %w", err)
	}
	go b.watchFrames(frames)
	go b.watchLoads(loads)
	go b.sendStates()
	if err := b.screencast(o.Size); err != nil {
		b.cancel()
		return nil, err
	}
	if err := chromedp.Do(tabCtx, chromedp.Navigate(o.URL)); err != nil {
		o.Log.Warn("page did not load", "url", o.URL, "err", err)
		go b.retry(o.URL)
	}
	return b, nil
}

// retry loads u every half minute until it loads or another page replaces
// it, for a page whose server was down when the renderer started.
func (b *Browser) retry(u string) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-t.C:
		}
		if b.URL() != u {
			return
		}
		if err := chromedp.Do(b.ctx, chromedp.Navigate(u)); err == nil {
			b.log.Info("page loaded", "url", u)
			return
		}
	}
}

// storageScript sets items in localStorage when the document is on the
// origin of pageURL. Sandboxed frames have an opaque origin and never match.
func storageScript(pageURL string, items map[string]string) (string, error) {
	u, err := url.Parse(pageURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("page url %q has no origin for local storage", pageURL)
	}
	origin, err := json.Marshal(u.Scheme + "://" + u.Host)
	if err != nil {
		return "", err
	}
	values, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return `if (location.origin === ` + string(origin) + `) {
	try {
		for (const [k, v] of Object.entries(` + string(values) + `)) localStorage.setItem(k, v)
	} catch {}
}`, nil
}

// css is the page's size in CSS pixels. It rounds up, and Capture crops
// what lies past the screen.
func (b *Browser) css(size image.Point) image.Point {
	return image.Pt(int(math.Ceil(float64(size.X)/b.scale)), int(math.Ceil(float64(size.Y)/b.scale)))
}

func (b *Browser) emulate(size image.Point) chromedp.Action[chromedp.Void] {
	css := b.css(size)
	return chromedp.EmulateViewport(int64(css.X), int64(css.Y), chromedp.EmulateScale(b.scale), chromedp.EmulatePortrait, chromedp.EmulateTouch,
		func(_ *emulation.SetDeviceMetricsOverrideParams, p *emulation.SetTouchEmulationEnabledParams) {
			p.MaxTouchPoints = 5
		})
}

func (b *Browser) screencast(size image.Point) error {
	_, err := chromedp.Call(b.ctx, page.StartScreencast, page.StartScreencastParams{
		Format:    page.StartScreencastFormatPng,
		MaxWidth:  int64(size.X),
		MaxHeight: int64(size.Y),
	})
	return err
}

// watchFrames keeps the newest screencast frame. Chromium sends one only
// when the page drew something, which makes it the change signal.
func (b *Browser) watchFrames(frames iter.Seq2[page.EventScreencastFrame, error]) {
	for ev, err := range frames {
		if err != nil {
			return
		}
		b.mu.Lock()
		b.last = ev.Data
		b.mu.Unlock()
		go func() {
			if _, err := chromedp.Call(b.ctx, page.ScreencastFrameAck, page.ScreencastFrameAckParams{SessionID: ev.SessionID}); err != nil && b.ctx.Err() == nil {
				b.log.Warn("screencast ack", "err", err)
			}
		}()
		b.signal()
	}
}

// watchLoads gives each new document the current state.
func (b *Browser) watchLoads(loads iter.Seq2[page.EventLoadEventFired, error]) {
	for _, err := range loads {
		if err != nil {
			return
		}
		b.wakeStates()
		b.signal()
	}
}

func (b *Browser) signal() {
	select {
	case b.changes <- struct{}{}:
	default:
	}
}

// Changes receives after the page drew something.
func (b *Browser) Changes() <-chan struct{} { return b.changes }

// Done closes when the tab or the browser goes away. When the Chromium
// process dies, chromedp ends the tab's context first, and the detach never
// comes, so the context counts too.
func (b *Browser) Done() <-chan struct{} {
	done := make(chan struct{})
	detached, err := chromedp.Detached(b.ctx)
	if err != nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		select {
		case <-detached:
		case <-b.ctx.Done():
		}
	}()
	return done
}

func (b *Browser) Size() image.Point {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.size
}

// Capture returns the page as it looks now. It uses the newest screencast
// frame when that has the page's size, which saves a screenshot.
func (b *Browser) Capture() (*image.Gray, error) {
	b.mu.Lock()
	last, size := b.last, b.size
	b.mu.Unlock()
	if last != nil {
		if img, err := png.Decode(bytes.NewReader(last)); err == nil && img.Bounds().Size() == size {
			return Gray(img), nil
		}
	}
	// With a fractional scale the page can be a pixel larger than the
	// screen; the screencast would shrink that, so take a screenshot.
	res, err := chromedp.Call(b.ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{
		Format:      page.CaptureScreenshotFormatPng,
		FromSurface: new(true),
	})
	if err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(res.Data))
	if err != nil {
		return nil, err
	}
	g := Gray(img)
	if r := (image.Rectangle{Max: size}); g.Bounds() != r && r.In(g.Bounds()) {
		crop := image.NewGray(r)
		for y := range size.Y {
			copy(crop.Pix[y*crop.Stride:y*crop.Stride+size.X], g.Pix[y*g.Stride:])
		}
		g = crop
	}
	return g, nil
}

// Resize changes the page to the Kindle's screen size.
func (b *Browser) Resize(size image.Point) error {
	b.mu.Lock()
	b.size, b.last = size, nil
	b.mu.Unlock()
	if err := chromedp.Do(b.ctx, b.emulate(size)); err != nil {
		return err
	}
	if _, err := chromedp.Call(b.ctx, page.StopScreencast, struct{}{}); err != nil {
		return err
	}
	return b.screencast(size)
}

// Touch replays the fingers down on the Kindle, in screen pixels. prev is how many were
// down before; Chromium works out which fingers moved, pressed or lifted.
func (b *Browser) Touch(pts []protocol.Point, prev int) error {
	p := input.DispatchTouchEventParams{TouchPoints: []*input.TouchPoint{}}
	switch {
	case len(pts) == 0:
		p.Type = input.DispatchTouchEventTypeTouchEnd
	case len(pts) > prev:
		p.Type = input.DispatchTouchEventTypeTouchStart
	default:
		p.Type = input.DispatchTouchEventTypeTouchMove
	}
	for _, pt := range pts {
		p.TouchPoints = append(p.TouchPoints, &input.TouchPoint{X: float64(pt.X) / b.scale, Y: float64(pt.Y) / b.scale, ID: new(float64(pt.ID))})
	}
	_, err := chromedp.Call(b.ctx, input.DispatchTouchEvent, p)
	return err
}

// SetState hands the page a new window.kindle.state.
func (b *Browser) SetState(s PageState) {
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	b.mu.Lock()
	b.state = data
	b.mu.Unlock()
	b.wakeStates()
}

func (b *Browser) wakeStates() {
	select {
	case b.states <- struct{}{}:
	default:
	}
}

// sendStates hands the page the newest state, one at a time, so the page
// never ends on an older one. It runs apart from the renderer's loop so a
// busy page does not hold up the frames.
func (b *Browser) sendStates() {
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-b.states:
		}
		b.mu.Lock()
		data := b.state
		b.mu.Unlock()
		if data == nil {
			continue
		}
		_, err := chromedp.Call(b.ctx, runtime.Evaluate, runtime.EvaluateParams{
			Expression: "window.__kindleState && window.__kindleState(" + string(data) + ")",
		})
		if err != nil && b.ctx.Err() == nil {
			b.log.Warn("page state", "err", err)
		}
	}
}

// URL is the page the tab shows, or last tried to.
func (b *Browser) URL() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.url
}

// Navigate shows another page. It returns once the page loaded or failed
// to; the tab keeps the new URL either way.
func (b *Browser) Navigate(ctx context.Context, u string) error {
	b.mu.Lock()
	b.url = u
	b.mu.Unlock()
	// Run under the tab's context: cancelling one passed to chromedp
	// closes the tab. ctx only bounds the wait.
	done := make(chan error, 1)
	go func() { done <- chromedp.Do(b.ctx, chromedp.Navigate(u)) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Browser) Close() { b.cancel() }
