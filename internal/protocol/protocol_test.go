package protocol

import (
	"bytes"
	"image"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	in := Frame{Seq: 70000, Rect: image.Rect(10, 1400, 1072, 1448), Mode: Fast, PNG: []byte("png")}
	out, err := DecodeFrame(EncodeFrame(in))
	if err != nil {
		t.Fatal(err)
	}
	if out.Seq != in.Seq || out.Rect != in.Rect || out.Mode != in.Mode || !bytes.Equal(out.PNG, in.PNG) {
		t.Fatalf("got %+v, want %+v", out, in)
	}
}

func TestDecodeFrameRejects(t *testing.T) {
	good := EncodeFrame(Frame{Rect: image.Rect(0, 0, 1, 1)})
	bad := map[string][]byte{
		"short":   good[:5],
		"version": append([]byte{9}, good[1:]...),
		"mode":    append([]byte{good[0], 7}, good[2:]...),
	}
	for name, b := range bad {
		if _, err := DecodeFrame(b); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
