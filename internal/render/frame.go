package render

import (
	"bytes"
	"image"
	"image/draw"
	"image/png"
)

// Gray converts a browser frame to the 16 gray levels the panel shows.
// Rounding to the nearest level, without dithering, keeps text and flat
// UI clean; photos band a little.
func Gray(src image.Image) *image.Gray {
	b := src.Bounds()
	dst := image.NewGray(image.Rect(0, 0, b.Dx(), b.Dy()))
	switch s := src.(type) {
	case *image.NRGBA:
		for y := 0; y < b.Dy(); y++ {
			row := s.Pix[y*s.Stride : y*s.Stride+4*b.Dx()]
			out := dst.Pix[y*dst.Stride:]
			for x := 0; x < b.Dx(); x++ {
				p := row[4*x : 4*x+4]
				// Browser screenshots are opaque, so alpha is ignored.
				out[x] = level(luma(uint32(p[0]), uint32(p[1]), uint32(p[2])))
			}
		}
	case *image.RGBA:
		for y := 0; y < b.Dy(); y++ {
			row := s.Pix[y*s.Stride : y*s.Stride+4*b.Dx()]
			out := dst.Pix[y*dst.Stride:]
			for x := 0; x < b.Dx(); x++ {
				p := row[4*x : 4*x+4]
				out[x] = level(luma(uint32(p[0]), uint32(p[1]), uint32(p[2])))
			}
		}
	default:
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
		for i, v := range dst.Pix {
			dst.Pix[i] = level(v)
		}
	}
	return dst
}

// luma is Rec. 601 luma of 8-bit sRGB values.
func luma(r, g, b uint32) uint8 {
	return uint8((299*r + 587*g + 114*b + 500) / 1000)
}

// level rounds to the nearest of 0x00, 0x11, ..., 0xff.
func level(v uint8) uint8 {
	return uint8((uint32(v)+8)/17) * 17
}

// Changed returns the smallest rectangle that holds every pixel that
// differs between a and b, which have the same bounds. It is empty when
// they are equal.
func Changed(a, b *image.Gray) image.Rectangle {
	r := a.Bounds()
	w := r.Dx()
	minX, minY, maxX, maxY := w, -1, -1, -1
	for y := 0; y < r.Dy(); y++ {
		ra := a.Pix[y*a.Stride : y*a.Stride+w]
		rb := b.Pix[y*b.Stride : y*b.Stride+w]
		if bytes.Equal(ra, rb) {
			continue
		}
		if minY < 0 {
			minY = y
		}
		maxY = y
		lo := 0
		for ra[lo] == rb[lo] {
			lo++
		}
		hi := w - 1
		for ra[hi] == rb[hi] {
			hi--
		}
		minX, maxX = min(minX, lo), max(maxX, hi)
	}
	if minY < 0 {
		return image.Rectangle{}
	}
	return image.Rect(minX, minY, maxX+1, maxY+1)
}

// Encode returns r of img as a PNG.
func Encode(img *image.Gray, r image.Rectangle) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img.SubImage(r)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
