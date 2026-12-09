package jpegdec

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"testing"
)

func testImage(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), uint8((x + y) % 256), 255}) //nolint:gosec // test pattern
		}
	}
	return img
}

func encode(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// psnr of two pictures' planes: luma (c false) or Cb.
func psnr(a, b *image.YCbCr, c bool) float64 {
	var se float64
	w, h := a.Rect.Dx(), a.Rect.Dy()
	if c {
		w, h = (w+1)/2, (h+1)/2
	}
	for y := range h {
		for x := range w {
			var d float64
			if c {
				d = float64(a.Cb[a.COffset(a.Rect.Min.X+2*x, a.Rect.Min.Y+2*y)]) - float64(b.Cb[b.COffset(b.Rect.Min.X+2*x, b.Rect.Min.Y+2*y)])
			} else {
				d = float64(a.Y[a.YOffset(a.Rect.Min.X+x, a.Rect.Min.Y+y)]) - float64(b.Y[b.YOffset(b.Rect.Min.X+x, b.Rect.Min.Y+y)])
			}
			se += d * d
		}
	}
	if se == 0 {
		return 99
	}
	return 10 * math.Log10(255*255*float64(w*h)/se)
}

// The node's decoder and Go decode the same picture.
func TestMatchesGo(t *testing.T) {
	for _, img := range []image.Image{testImage(641, 359), image.NewGray(image.Rect(0, 0, 64, 48))} {
		b := encode(t, img)
		got, err := Decode420(b)
		if err != nil {
			t.Fatal(err)
		}
		g, _ := jpeg.Decode(bytes.NewReader(b))
		m, err := AsYCbCr(g)
		if err != nil {
			t.Fatal(err)
		}
		want := To420(m)
		if got.Rect != want.Rect || got.SubsampleRatio != image.YCbCrSubsampleRatio420 {
			t.Fatalf("%v %v, want %v 4:2:0", got.Rect, got.SubsampleRatio, want.Rect)
		}
		if p := psnr(got, want, false); p < 40 {
			t.Errorf("%T: luma PSNR %.1f dB against Go's", img, p)
		}
		if p := psnr(got, want, true); p < 40 {
			t.Errorf("%T: Cb PSNR %.1f dB against Go's", img, p)
		}
	}
	if _, err := Decode420([]byte("not a jpeg")); err == nil {
		t.Error("garbage decoded")
	}
	b := encode(t, testImage(64, 48))
	if _, err := Decode420(b[:len(b)/2]); err == nil {
		t.Error("an image cut short decoded")
	}
}

// 4:2:2 becomes 4:2:0 by averaging pairs of rows.
func TestTo420From422(t *testing.T) {
	m := image.NewYCbCr(image.Rect(0, 0, 4, 3), image.YCbCrSubsampleRatio422)
	for i := range m.Cb {
		m.Cb[i] = byte(10 * (i / m.CStride)) //nolint:gosec // test
		m.Cr[i] = 200
	}
	out := To420(m)
	if out.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		t.Fatal(out.SubsampleRatio)
	}
	// rows 0,1 → 5; row 2 (alone) → 20
	if out.Cb[0] != 5 || out.Cb[out.CStride] != 20 || out.Cr[0] != 200 {
		t.Fatalf("Cb %v, Cr %v", out.Cb, out.Cr)
	}
}

func BenchmarkDecode720p(b *testing.B) {
	data := encode(b, testImage(1280, 720))
	b.Run("go", func(b *testing.B) {
		for b.Loop() {
			img, _ := jpeg.Decode(bytes.NewReader(data))
			m, _ := AsYCbCr(img)
			To420(m)
		}
	})
	b.Run("node", func(b *testing.B) {
		for b.Loop() {
			if _, err := Decode420(data); err != nil {
				b.Fatal(err)
			}
		}
	})
}
