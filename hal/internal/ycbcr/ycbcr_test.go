package ycbcr

import (
	"image"
	"image/color"
	"math"
	"testing"
)

// limited is r, g, b (0-255) in limited-range Y'CbCr of the matrix kr, kb.
func limited(r, g, b, kr, kb float64) (y, cb, cr uint8) {
	r, g, b = r/255, g/255, b/255
	l := kr*r + (1-kr-kb)*g + kb*b
	u := (b - l) / (2 * (1 - kb))
	v := (r - l) / (2 * (1 - kr))
	q := func(x float64) uint8 { return uint8(math.Round(x)) }
	return q(16 + 219*l), q(128 + 224*u), q(128 + 224*v)
}

func flat(w, h int, y, cb, cr uint8) *image.YCbCr {
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for i := range img.Y {
		img.Y[i] = y
	}
	for i := range img.Cb {
		img.Cb[i], img.Cr[i] = cb, cr
	}
	return img
}

func near(a, b uint8, tol int) bool { d := int(a) - int(b); return d >= -tol && d <= tol }

// colour bars, 100%, and primaries
var bars = [][3]float64{
	{255, 255, 255}, {255, 255, 0}, {0, 255, 255}, {0, 255, 0},
	{255, 0, 255}, {255, 0, 0}, {0, 0, 255}, {0, 0, 0},
	{191, 191, 191}, {191, 191, 0}, {0, 191, 191}, {191, 0, 0}, {128, 64, 32},
}

func TestBars(t *testing.T) {
	for _, m := range []struct {
		name   string
		kr, kb float64
		matrix Matrix
	}{
		{"bt709", 0.2126, 0.0722, MatrixBT709},
		{"bt601", 0.299, 0.114, MatrixSMPTE170M},
	} {
		for _, rgb := range bars {
			y, cb, cr := limited(rgb[0], rgb[1], rgb[2], m.kr, m.kb)
			img := flat(4, 4, y, cb, cr) // odd sizes too: see TestOddSize
			ToJFIF(img, Colour{Matrix: m.matrix})
			wy, wcb, wcr := color.RGBToYCbCr(uint8(rgb[0]), uint8(rgb[1]), uint8(rgb[2]))
			for i := range img.Y {
				if !near(img.Y[i], wy, 2) {
					t.Fatalf("%s %v: Y %d, want %d", m.name, rgb, img.Y[i], wy)
				}
			}
			for i := range img.Cb {
				if !near(img.Cb[i], wcb, 2) || !near(img.Cr[i], wcr, 2) {
					t.Fatalf("%s %v: CbCr %d %d, want %d %d", m.name, rgb, img.Cb[i], img.Cr[i], wcb, wcr)
				}
			}
		}
	}
}

func TestRangeEnds(t *testing.T) {
	for _, c := range []struct{ in, y, c uint8 }{
		{16, 0, 0}, {235, 255, 0}, {0, 0, 0}, {255, 255, 0}, {128, 130, 128}, {240, 255, 255},
	} {
		if lutY[c.in] != c.y {
			t.Errorf("Y %d -> %d, want %d", c.in, lutY[c.in], c.y)
		}
	}
	for _, c := range []struct{ in, out uint8 }{{16, 0}, {128, 128}, {240, 255}, {0, 0}, {255, 255}} {
		if lutC[c.in] != c.out {
			t.Errorf("C %d -> %d, want %d", c.in, lutC[c.in], c.out)
		}
	}
	// every value, exactly
	for i := range 256 {
		wy := int(math.Round(float64(i-16) * 255 / 219))
		wc := int(math.Round(float64(i-128)*255/224)) + 128
		if int(lutY[i]) != min(255, max(0, wy)) || int(lutC[i]) != min(255, max(0, wc)) {
			t.Fatalf("%d: Y %d C %d", i, lutY[i], lutC[i])
		}
	}
	black, white := flat(4, 2, 16, 128, 128), flat(4, 2, 235, 128, 128)
	ToJFIF(black, Colour{Matrix: MatrixBT709})
	ToJFIF(white, Colour{Matrix: MatrixBT709})
	if black.Y[0] != 0 || white.Y[0] != 255 || black.Cb[0] != 128 || white.Cr[0] != 128 {
		t.Fatalf("black %d %d, white %d %d", black.Y[0], black.Cb[0], white.Y[0], white.Cr[0])
	}
}

func TestJFIFUntouched(t *testing.T) {
	img := flat(4, 4, 16, 90, 200)
	ToJFIF(img, JFIF)
	ToJFIF(img, Colour{FullRange: true, Matrix: MatrixBT470BG})
	ToJFIF(img, Colour{FullRange: true, Matrix: 9}) // BT.2020: left as is
	if img.Y[0] != 16 || img.Cb[0] != 90 || img.Cr[0] != 200 {
		t.Fatalf("changed: %d %d %d", img.Y[0], img.Cb[0], img.Cr[0])
	}
	// BT.2020 limited: range only
	ToJFIF(img, Colour{Matrix: 9})
	if img.Y[0] != 0 || img.Cb[0] != lutC[90] || img.Cr[0] != lutC[200] {
		t.Fatalf("bt2020: %d %d %d", img.Y[0], img.Cb[0], img.Cr[0])
	}
}

// Full range BT.709: the matrix alone.
func TestFullRangeBT709(t *testing.T) {
	// pure red in full-range BT.709
	r, g, b := 1.0, 0.0, 0.0
	l := 0.2126*r + 0.7152*g + 0.0722*b
	u, v := (b-l)/1.8556*255+128, (r-l)/1.5748*255+128
	q := func(x float64) uint8 { return uint8(min(255, math.Round(x))) }
	img := flat(2, 2, q(l*255), q(u), q(v))
	ToJFIF(img, Colour{FullRange: true, Matrix: MatrixBT709})
	wy, wcb, wcr := color.RGBToYCbCr(255, 0, 0)
	if !near(img.Y[0], wy, 1) || !near(img.Cb[0], wcb, 1) || !near(img.Cr[0], wcr, 1) {
		t.Fatalf("got %d %d %d, want %d %d %d", img.Y[0], img.Cb[0], img.Cr[0], wy, wcb, wcr)
	}
}

// Each luma sample is corrected by its own chroma sample, odd edges too.
func TestOddSize(t *testing.T) {
	img := image.NewYCbCr(image.Rect(0, 0, 5, 3), image.YCbCrSubsampleRatio420)
	cols := [][3]float64{{255, 0, 0}, {0, 0, 255}, {0, 255, 0}, {255, 255, 255}, {0, 0, 0}, {128, 64, 32}}
	for cy := range 2 {
		for cx := range 3 {
			rgb := cols[cy*3+cx]
			y, cb, cr := limited(rgb[0], rgb[1], rgb[2], 0.2126, 0.0722)
			img.Cb[cy*img.CStride+cx], img.Cr[cy*img.CStride+cx] = cb, cr
			for yy := 2 * cy; yy < min(2*cy+2, 3); yy++ {
				for xx := 2 * cx; xx < min(2*cx+2, 5); xx++ {
					img.Y[yy*img.YStride+xx] = y
				}
			}
		}
	}
	ToJFIF(img, Colour{Matrix: MatrixBT709})
	for yy := range 3 {
		for xx := range 5 {
			rgb := cols[(yy/2)*3+xx/2]
			wy, wcb, wcr := color.RGBToYCbCr(uint8(rgb[0]), uint8(rgb[1]), uint8(rgb[2]))
			c := img.YCbCrAt(xx, yy)
			if !near(c.Y, wy, 2) || !near(c.Cb, wcb, 2) || !near(c.Cr, wcr, 2) {
				t.Fatalf("(%d,%d): %v, want %d %d %d", xx, yy, c, wy, wcb, wcr)
			}
		}
	}
}

func TestDefaults(t *testing.T) {
	for _, c := range []struct {
		w, h int
		want Colour
	}{
		{640, 480, Colour{Matrix: MatrixSMPTE170M}},
		{720, 576, Colour{Matrix: MatrixSMPTE170M}},
		{1280, 720, Colour{Matrix: MatrixBT709}},
		{1920, 1080, Colour{Matrix: MatrixBT709}},
		{1280, 544, Colour{Matrix: MatrixBT709}},
	} {
		if got := Default(c.w, c.h); got != c.want {
			t.Errorf("%dx%d: %+v, want %+v", c.w, c.h, got, c.want)
		}
	}
	if got := FromVUI(true, true, false, 0, 1920, 1080); got != (Colour{true, MatrixBT709}) {
		t.Errorf("full, no description: %+v", got)
	}
	if got := FromVUI(true, false, true, 6, 1920, 1080); got != (Colour{false, MatrixSMPTE170M}) {
		t.Errorf("limited 601 HD: %+v", got)
	}
	if got := FromVUI(true, true, true, 2, 640, 480); got != (Colour{true, MatrixSMPTE170M}) {
		t.Errorf("full, unspecified matrix: %+v", got)
	}
	if got := FromVUI(false, true, true, 1, 640, 480); got != (Colour{false, MatrixSMPTE170M}) {
		t.Errorf("no signal type: %+v", got)
	}
}

func benchmark(b *testing.B, c Colour) {
	img := flat(1920, 1080, 100, 110, 150)
	b.SetBytes(int64(len(img.Y) + 2*len(img.Cb)))
	b.ResetTimer()
	for range b.N {
		ToJFIF(img, c)
	}
}

func BenchmarkRange1080p(b *testing.B)       { benchmark(b, Colour{Matrix: MatrixSMPTE170M}) }
func BenchmarkRangeMatrix1080p(b *testing.B) { benchmark(b, Colour{Matrix: MatrixBT709}) }
func BenchmarkMatrix1080p(b *testing.B)      { benchmark(b, Colour{FullRange: true, Matrix: MatrixBT709}) }
func BenchmarkJFIF1080p(b *testing.B)        { benchmark(b, JFIF) }
