// Package codecs is the node's codec library (gaal): the platform's own
// codecs, hardware ones first, and the libraries installed here, loaded
// at runtime. It converts between gaal's frames and image.YCbCr.
package codecs

import (
	"fmt"
	"image"
	"sync"

	"github.com/aep/gaal"
)

// Lib is the library every codec of this process is opened with. It
// downloads nothing: a codec the node lacks stays missing.
var Lib = sync.OnceValue(func() *gaal.Library { return gaal.New(gaal.Options{}) })

// From is a library that opens codecs of the backend named name only: for
// tests of a backend, and to compare them.
func From(name string) *gaal.Library { return gaal.New(gaal.Options{Backend: name}) }

// ToYCbCr copies a frame into a new 4:2:0 picture.
func ToYCbCr(f *gaal.VideoFrame) *image.YCbCr {
	w, h := f.Width, f.Height
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	cw, ch := (w+1)/2, (h+1)/2
	for y := range h {
		copy(img.Y[y*img.YStride:y*img.YStride+w], f.Y[y*f.YStride:])
	}
	if f.Format == gaal.NV12 {
		for y := range ch {
			uv := f.U[y*f.UVStride : y*f.UVStride+2*cw]
			cb, cr := img.Cb[y*img.CStride:], img.Cr[y*img.CStride:]
			for x := range cw {
				cb[x], cr[x] = uv[2*x], uv[2*x+1]
			}
		}
		return img
	}
	for y := range ch {
		copy(img.Cb[y*img.CStride:y*img.CStride+cw], f.U[y*f.UVStride:])
		copy(img.Cr[y*img.CStride:y*img.CStride+cw], f.V[y*f.UVStride:])
	}
	return img
}

// FromYCbCr copies a 4:2:0 picture into dst, an I420 frame of its size.
func FromYCbCr(dst *gaal.VideoFrame, img *image.YCbCr) error {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if img.SubsampleRatio != image.YCbCrSubsampleRatio420 || dst.Format != gaal.I420 || dst.Width != w || dst.Height != h {
		return fmt.Errorf("codecs: a %dx%d %v picture into a %dx%d %v frame", w, h, img.SubsampleRatio, dst.Width, dst.Height, dst.Format)
	}
	x0, y0 := img.Rect.Min.X, img.Rect.Min.Y
	for y := range h {
		i := img.YOffset(x0, y0+y)
		copy(dst.Y[y*dst.YStride:y*dst.YStride+w], img.Y[i:i+w])
	}
	cw, ch := (w+1)/2, (h+1)/2
	for y := range ch {
		i := img.COffset(x0, y0+2*y)
		copy(dst.U[y*dst.UVStride:y*dst.UVStride+cw], img.Cb[i:i+cw])
		copy(dst.V[y*dst.UVStride:y*dst.UVStride+cw], img.Cr[i:i+cw])
	}
	return nil
}
