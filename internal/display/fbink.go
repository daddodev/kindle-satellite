package display

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"kindle-satellite/internal/protocol"
)

// FBInk drives the Kindle panel through NiLuJe's fbink CLI. FBInk knows the
// refresh ioctls, waveform tables and framebuffer quirks of every Kindle
// model, which is the hard part of e-ink output.
//
// Each update starts one fbink process. That costs tens of milliseconds,
// which is small next to an e-ink refresh. Linking libfbink is the upgrade
// path if it ever matters.
type FBInk struct {
	bin  string
	size image.Point
	log  *slog.Logger
	tmp  string
	// Device is FBInk's name for the model, e.g. "PaperWhite 3".
	Device string
}

var fbinkPaths = []string{
	"/mnt/us/satellite/bin/fbink",
	"/mnt/us/libkh/bin/fbink",
	"/mnt/us/koreader/fbink",
	"/usr/bin/fbink",
	"/usr/local/bin/fbink",
}

func NewFBInk(bin string, log *slog.Logger) (*FBInk, error) {
	if bin == "" {
		for _, p := range fbinkPaths {
			if _, err := os.Stat(p); err == nil {
				bin = p
				break
			}
		}
	}
	if bin == "" {
		return nil, errors.New("fbink not found; set display.fbink")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-e").Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("fbink -e: %w", err)
	}
	vars := parseEval(out)
	w, _ := strconv.Atoi(vars["viewWidth"])
	h, _ := strconv.Atoi(vars["viewHeight"])
	if w == 0 || h == 0 {
		return nil, fmt.Errorf("fbink -e reported no view size: %q", out)
	}
	return &FBInk{
		bin:    bin,
		size:   image.Pt(w, h),
		log:    log,
		tmp:    "/tmp/satellite-frame.png",
		Device: vars["deviceName"],
	}, nil
}

// parseEval reads fbink -e output: shell assignments separated by
// semicolons or newlines, values optionally single-quoted.
func parseEval(b []byte) map[string]string {
	vars := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		for _, part := range strings.Split(sc.Text(), ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			if ok {
				vars[k] = strings.Trim(v, "'\"")
			}
		}
	}
	return vars
}

func (f *FBInk) Size() image.Point { return f.size }

func (f *FBInk) Draw(r image.Rectangle, b []byte, mode protocol.Mode) error {
	if err := os.WriteFile(f.tmp, b, 0o600); err != nil {
		return err
	}
	args := []string{"-q", "-g", fmt.Sprintf("file=%s,x=%d,y=%d", f.tmp, r.Min.X, r.Min.Y)}
	switch mode {
	case protocol.Fast:
		args = append(args, "-W", "DU")
	case protocol.Content:
		args = append(args, "-W", "GC16")
	case protocol.Full:
		args = append(args, "-W", "GC16", "-f")
	}
	return f.run(args)
}

// Notice uses FBInk's built-in bitmap font, so the Kindle needs no fonts
// of its own.
func (f *FBInk) Notice(text string) error {
	return f.run([]string{"-q", "-m", "-y", "-2", "-S", "2", "--", text})
}

func (f *FBInk) run(args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, f.bin, args...).CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("fbink %v: %w: %s", args, err, out)
	}
	return nil
}

func (f *FBInk) Close() error {
	os.Remove(f.tmp)
	return nil
}
