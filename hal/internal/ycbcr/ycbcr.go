// Package ycbcr brings decoded pictures to what Go means by YCbCr: BT.601
// full range, as in a JPEG (JFIF). image.YCbCr, color.YCbCr, image/jpeg
// and everything drawn into or read out of a picture assume that; video is
// usually coded otherwise, limited range (16-235, 16-240) and, for HD,
// BT.709.
package ycbcr

import (
	"image"
	"math"
)

// Matrix is a video stream's matrix_coefficients (ITU-T H.273), as H.264
// and H.265 VUI carry it.
type Matrix uint8

const (
	MatrixBT709       Matrix = 1
	MatrixUnspecified Matrix = 2
	MatrixBT470BG     Matrix = 5 // BT.601 625 lines; the same matrix as 6
	MatrixSMPTE170M   Matrix = 6 // BT.601 525 lines
)

// Colour is what a picture's samples are: their range and matrix.
type Colour struct {
	FullRange bool
	Matrix    Matrix
}

// JFIF is the colour of image.YCbCr: BT.601 full range.
var JFIF = Colour{FullRange: true, Matrix: MatrixSMPTE170M}

// Default is the colour of a stream that does not say: limited range, as
// cameras code, and BT.709 for HD (720 lines or 1280 columns and up), else
// BT.601.
func Default(width, height int) Colour {
	return Colour{Matrix: DefaultMatrix(width, height)}
}

// DefaultMatrix is the matrix of an unsignalled stream of that size.
func DefaultMatrix(width, height int) Matrix {
	if height >= 720 || width >= 1280 {
		return MatrixBT709
	}
	return MatrixSMPTE170M
}

// FromVUI is the colour a VUI says. signal: video_signal_type_present_flag;
// described: colour_description_present_flag. What it leaves unsaid is
// Default for the picture's size.
func FromVUI(signal, fullRange, described bool, matrix uint8, width, height int) Colour {
	c := Default(width, height)
	if signal {
		c.FullRange = fullRange
		if described && matrix != uint8(MatrixUnspecified) && matrix != 3 { // 3: reserved
			c.Matrix = Matrix(matrix)
		}
	}
	return c
}

// NeedsWork says whether ToJFIF would change a picture of colour c.
func (c Colour) NeedsWork() bool {
	return !c.FullRange || c.Matrix == MatrixBT709
}

var (
	// limited to full range: Y (y-16)*255/219, C (c-128)*255/224+128,
	// rounded and clamped
	lutY, lutC [256]uint8
	// identity, for a full-range picture whose matrix is converted
	lutID [256]uint8
)

func init() {
	clamp := func(v float64) uint8 { return uint8(min(255, max(0, math.Round(v)))) }
	for i := range 256 {
		lutY[i] = clamp(float64(i-16) * 255 / 219)
		lutC[i] = clamp(math.Round(float64(i-128)*255/224) + 128) // symmetric about 128
		lutID[i] = uint8(i)
	}
}

// BT.709 to BT.601, Y'CbCr to Y'CbCr through the same R'G'B', in 2^14:
//
//	Y'  = Y + 0.101579*Cb + 0.196076*Cr
//	Cb' =     0.989854*Cb - 0.110653*Cr
//	Cr' =    -0.072453*Cb + 0.983398*Cr
//
// with Cb, Cr about 0. The primaries and the transfer are left as they are:
// only the matrix that makes Y'CbCr of R'G'B' changes.
const (
	mYCb, mYCr   = 1664, 3213
	mCbCb, mCbCr = 16218, -1813
	mCrCb, mCrCr = -1187, 16112
	half         = 1 << 13
)

// ToJFIF converts img, in place, from colour c to JFIF (BT.601 full range).
// Limited range is expanded; BT.709 is converted to BT.601. Other matrices
// (BT.2020, SMPTE 240M, FCC, ...) are rare in what this decodes and are
// left as they are, only their range expanded. A picture that is JFIF
// already is not touched.
func ToJFIF(img *image.YCbCr, c Colour) {
	if img == nil || !c.NeedsWork() {
		return
	}
	ly, lc := &lutY, &lutC
	if c.FullRange {
		ly, lc = &lutID, &lutID
	}
	if c.Matrix == MatrixBT709 && img.SubsampleRatio == image.YCbCrSubsampleRatio420 {
		matrix420(img, ly, lc)
		return
	}
	expand(img, ly, lc)
}

// chroma is the rectangle of chroma samples of img, 4:2:0.
func chroma(img *image.YCbCr) (cx0, cy0, cx1, cy1 int) {
	r := img.Rect
	return r.Min.X / 2, r.Min.Y / 2, (r.Max.X + 1) / 2, (r.Max.Y + 1) / 2
}

// expand maps every sample through the tables: the range alone.
func expand(img *image.YCbCr, ly, lc *[256]uint8) {
	r := img.Rect
	w := r.Dx()
	for y := range r.Dy() {
		row := img.Y[y*img.YStride:][:w]
		for i, v := range row {
			row[i] = ly[v]
		}
	}
	var cw, ch int
	switch img.SubsampleRatio {
	case image.YCbCrSubsampleRatio420:
		cx0, cy0, cx1, cy1 := chroma(img)
		cw, ch = cx1-cx0, cy1-cy0
	default:
		b := img.COffset(r.Max.X-1, r.Max.Y-1) - img.COffset(r.Min.X, r.Min.Y)
		cw, ch = b%img.CStride+1, b/img.CStride+1
	}
	for y := range ch {
		cb := img.Cb[y*img.CStride:][:cw]
		cr := img.Cr[y*img.CStride:][:cw]
		for i, v := range cb {
			cb[i] = lc[v]
		}
		for i, v := range cr {
			cr[i] = lc[v]
		}
	}
}

// matrix420 expands the range through the tables and converts BT.709 to
// BT.601: chroma per chroma sample, and each luma sample corrected by the
// chroma sample it shares.
func matrix420(img *image.YCbCr, ly, lc *[256]uint8) {
	r := img.Rect
	cx0, cy0, cx1, cy1 := chroma(img)
	cw := cx1 - cx0
	dy := make([]int32, cw)
	w := r.Dx()
	for cy := cy0; cy < cy1; cy++ {
		off := (cy - cy0) * img.CStride
		cb := img.Cb[off:][:cw]
		cr := img.Cr[off:][:cw]
		for i := range cw {
			u, v := int32(lc[cb[i]])-128, int32(lc[cr[i]])-128
			cb[i] = clip((mCbCb*u+mCbCr*v+half)>>14 + 128)
			cr[i] = clip((mCrCb*u+mCrCr*v+half)>>14 + 128)
			dy[i] = (mYCb*u + mYCr*v + half) >> 14
		}
		for y := max(2*cy, r.Min.Y); y < min(2*cy+2, r.Max.Y); y++ {
			row := img.Y[(y-r.Min.Y)*img.YStride:][:w]
			if r.Min.X%2 == 0 {
				// luma in pairs, each pair one chroma sample
				d := dy[:(w+1)/2]
				i := 0
				for ; i+1 < len(row); i += 2 {
					c := d[i>>1]
					row[i] = clip(int32(ly[row[i]]) + c)
					row[i+1] = clip(int32(ly[row[i+1]]) + c)
				}
				if i < len(row) {
					row[i] = clip(int32(ly[row[i]]) + d[i>>1])
				}
				continue
			}
			x := r.Min.X
			for i, v := range row {
				row[i] = clip(int32(ly[v]) + dy[(x+i)>>1-cx0])
			}
		}
	}
}

// clip clamps v to 0-255 through clipT: v from the matrix is well within
// -384..639.
func clip(v int32) uint8 { return clipT[uint32(v+384)&1023] }

var clipT = func() (t [1024]uint8) {
	for i := range t {
		t[i] = uint8(min(max(i-384, 0), 255))
	}
	return t
}()
