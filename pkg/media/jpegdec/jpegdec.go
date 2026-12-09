// Package jpegdec decodes JPEG images to planar YCbCr 4:2:0, BT.601 full
// range (JFIF): what video decoders hand out and video encoders take. It
// decodes with the node's codec library (libjpeg-turbo or hardware where
// the node has them, else Go).
package jpegdec

import (
	"fmt"
	"image"

	"github.com/projectqai/hydris/pkg/media/codecs"
)

// Decode420 decodes a JPEG image to 4:2:0. A grey image gets neutral
// chroma.
func Decode420(b []byte) (*image.YCbCr, error) {
	f, err := codecs.Lib().DecodeJPEG(b)
	if err != nil {
		return nil, err
	}
	defer f.Release()
	return codecs.ToYCbCr(f), nil
}

// AsYCbCr is a decoded JPEG image as YCbCr: colour ones are, grey ones get
// neutral chroma.
func AsYCbCr(img image.Image) (*image.YCbCr, error) {
	switch m := img.(type) {
	case *image.YCbCr:
		return m, nil
	case *image.Gray:
		w, h := m.Rect.Dx(), m.Rect.Dy()
		out := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
		for y := range h {
			copy(out.Y[y*out.YStride:y*out.YStride+w], m.Pix[y*m.Stride:y*m.Stride+w])
		}
		for i := range out.Cb {
			out.Cb[i], out.Cr[i] = 128, 128
		}
		return out, nil
	}
	return nil, fmt.Errorf("cannot convert a %T image", img)
}

// To420 is a picture with its chroma subsampled 4:2:0, averaging the
// chroma samples each 2×2 pixels have; one that is 4:2:0 already is
// returned as it is. 4:2:2, what webcams send, averages pairs of rows.
func To420(m *image.YCbCr) *image.YCbCr {
	if m.SubsampleRatio == image.YCbCrSubsampleRatio420 {
		return m
	}
	w, h := m.Rect.Dx(), m.Rect.Dy()
	x0, y0 := m.Rect.Min.X, m.Rect.Min.Y
	out := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for y := range h {
		i := m.YOffset(x0, y0+y)
		copy(out.Y[y*out.YStride:y*out.YStride+w], m.Y[i:i+w])
	}
	cw, ch := (w+1)/2, (h+1)/2
	if m.SubsampleRatio == image.YCbCrSubsampleRatio422 && x0%2 == 0 {
		for cy := range ch {
			a := m.COffset(x0, y0+2*cy)
			b := m.COffset(x0, y0+min(2*cy+1, h-1))
			o := cy * out.CStride
			pairs(out.Cb[o:o+cw], m.Cb[a:a+cw], m.Cb[b:b+cw])
			pairs(out.Cr[o:o+cw], m.Cr[a:a+cw], m.Cr[b:b+cw])
		}
		return out
	}
	for cy := range ch {
		for cx := range cw {
			var cb, cr int
			for d := range 4 {
				i := m.COffset(x0+min(2*cx+d%2, w-1), y0+min(2*cy+d/2, h-1))
				cb += int(m.Cb[i])
				cr += int(m.Cr[i])
			}
			out.Cb[cy*out.CStride+cx] = byte((cb + 2) / 4) //nolint:gosec // an average of bytes
			out.Cr[cy*out.CStride+cx] = byte((cr + 2) / 4) //nolint:gosec // an average of bytes
		}
	}
	return out
}

// pairs sets dst to the rounded averages of a and b.
func pairs(dst, a, b []byte) {
	_ = a[len(dst)-1]
	_ = b[len(dst)-1]
	for i := range dst {
		dst[i] = byte((uint(a[i]) + uint(b[i]) + 1) >> 1) //nolint:gosec // an average of bytes
	}
}
