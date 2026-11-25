package render

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestGrayLevels(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 1))
	src.Set(0, 0, color.NRGBA{255, 255, 255, 255})
	src.Set(1, 0, color.NRGBA{0, 0, 0, 255})
	src.Set(2, 0, color.NRGBA{130, 130, 130, 255})
	g := Gray(src)
	if got := g.Pix[:3]; got[0] != 0xff || got[1] != 0 || got[2] != 0x88 {
		t.Fatalf("levels %x", got)
	}
	for v := 0; v < 256; v++ {
		if l := level(uint8(v)); l%17 != 0 || int(l)-v > 8 || v-int(l) > 8 {
			t.Fatalf("level(%d) = %d", v, l)
		}
	}
}

func TestChanged(t *testing.T) {
	a := image.NewGray(image.Rect(0, 0, 100, 50))
	b := image.NewGray(a.Bounds())
	if r := Changed(a, b); !r.Empty() {
		t.Fatalf("equal frames changed %v", r)
	}
	b.SetGray(10, 5, color.Gray{0xff})
	b.SetGray(40, 20, color.Gray{0xff})
	if r := Changed(a, b); r != image.Rect(10, 5, 41, 21) {
		t.Fatalf("changed %v", r)
	}
}

func TestEncodeCrops(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 20, 20))
	b, err := Encode(img, image.Rect(5, 5, 15, 10))
	if err != nil {
		t.Fatal(err)
	}
	got, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if got.Bounds().Dx() != 10 || got.Bounds().Dy() != 5 {
		t.Fatalf("bounds %v", got.Bounds())
	}
}
