// Package display puts frames from the renderer on a screen.
package display

import (
	"bytes"
	"image"
	"image/draw"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"

	"kindle-satellite/internal/protocol"
)

type Display interface {
	Size() image.Point
	// Draw shows an encoded PNG with its top left corner at r.Min.
	Draw(r image.Rectangle, png []byte, mode protocol.Mode) error
	// Notice prints one line of text at the bottom of the panel, over the
	// frame. The next full frame from the renderer covers it.
	Notice(text string) error
	Close() error
}

// PNG writes each frame to a file for development off the device.
type PNG struct {
	Path string
	Log  *slog.Logger
	img  *image.Gray
}

func NewPNG(path string, w, h int, log *slog.Logger) *PNG {
	return &PNG{Path: path, Log: log, img: image.NewGray(image.Rect(0, 0, w, h))}
}

func (p *PNG) Size() image.Point { return p.img.Bounds().Size() }

func (p *PNG) Draw(r image.Rectangle, b []byte, mode protocol.Mode) error {
	src, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return err
	}
	dst := image.Rectangle{Min: r.Min, Max: r.Min.Add(src.Bounds().Size())}
	draw.Draw(p.img, dst, src, src.Bounds().Min, draw.Src)
	p.Log.Debug("refresh", "rect", dst, "mode", mode)
	return p.write()
}

func (p *PNG) Notice(text string) error {
	p.Log.Info("notice", "text", text)
	return nil
}

func (p *PNG) write() error {
	tmp, err := os.CreateTemp(filepath.Dir(p.Path), ".frame-*.png")
	if err != nil {
		return err
	}
	if err := png.Encode(tmp, p.img); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), p.Path)
}

func (p *PNG) Close() error { return nil }
