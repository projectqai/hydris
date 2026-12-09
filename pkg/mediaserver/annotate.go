package mediaserver

import (
	"fmt"
	"image"
	"image/draw"
	"math"
	"strings"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/inconsolata"
	"golang.org/x/image/math/fixed"

	"go.opentelemetry.io/otel/attribute"
)

// A synced subscription shows each frame with its detections drawn into
// the picture (burned in): the frame is decoded, its detections' boxes,
// labels and masks are drawn, and it is encoded again (picEncoder). A box
// can then never be shown on another frame than its own, by any player.

// annotateMaxWidth caps the width of annotated video: a picture is halved
// until it fits. Encoding is the cost of annotating, and grows with the
// picture.
const annotateMaxWidth = 1280

// Colors of what is drawn, in YCbCr: BT.601 full range (JFIF), what
// hal.OpenVideoDecoder hands out, converted from whatever the stream coded,
// and what our encoders take and say their stream is.
var (
	boxColor   = [3]byte{150, 44, 21}   // green
	labelColor = [3]byte{255, 128, 128} // white
	// tracks, by affiliation: the map's colors (AFFILIATION_COLORS_RGB)
	affiliationColors = map[string][3]byte{
		"blue":         ycbcr(59, 130, 246),
		"red":          ycbcr(205, 24, 24),
		"neutral":      ycbcr(61, 141, 122),
		"unknown":      ycbcr(247, 239, 129),
		"unclassified": ycbcr(156, 163, 175),
	}
)

// ycbcr is an sRGB color in BT.601 full-range YCbCr.
func ycbcr(r, g, b float64) [3]byte {
	clamp := func(v float64) byte { return byte(math.Round(min(255, max(0, v)))) }
	return [3]byte{
		clamp(0.299*r + 0.587*g + 0.114*b),
		clamp(128 - 0.168736*r - 0.331264*g + 0.5*b),
		clamp(128 + 0.5*r - 0.418688*g - 0.081312*b),
	}
}

// styleOf is how a box is drawn: a track in its affiliation's color, a
// little bolder, its label with its number; a detection in green.
func styleOf(bx boxMsg, thick int) (color [3]byte, width int, label string) {
	color, width, label = boxColor, thick, bx.Label
	if bx.Affiliation != "" {
		if c, ok := affiliationColors[bx.Affiliation]; ok {
			color = c
		}
		width = thick + max(1, thick/2)
		if bx.Track != "" {
			label = strings.TrimSpace(label + " #" + bx.Track)
		}
	}
	if bx.Confidence > 0 {
		label = strings.TrimSpace(fmt.Sprintf("%s %d%%", label, int(math.Round(float64(bx.Confidence)*100))))
	}
	return color, width, label
}

const (
	maskAlpha  = 0.35 // how much a mask tints its pixels
	labelShade = 0.6  // how much a label's background darkens the picture
)

// burner annotates and encodes the pictures of one subscription. A change
// of picture size starts a new encoder, which starts with a keyframe.
type burner struct {
	picEncoder
	canvas canvas
}

// canvas is a picture to draw on: 4:2:0 planes without row padding.
type canvas struct {
	W, H      int
	Y, Cb, Cr []byte
	buf       []byte
}

// copyOf makes c a copy of m's w×h top left.
func (c *canvas) copyOf(m *image.YCbCr, w, h int) {
	ys, cs := w*h, (w/2)*(h/2)
	if cap(c.buf) < ys+2*cs {
		c.buf = make([]byte, ys+2*cs)
	}
	c.buf = c.buf[:ys+2*cs]
	c.W, c.H, c.Y, c.Cb, c.Cr = w, h, c.buf[:ys], c.buf[ys:ys+cs], c.buf[ys+cs:]
	x0, y0 := m.Rect.Min.X, m.Rect.Min.Y
	for r := range h {
		copy(c.Y[r*w:(r+1)*w], m.Y[m.YOffset(x0, y0+r):])
	}
	for r := range h / 2 {
		off := m.COffset(x0, y0+2*r)
		copy(c.Cb[r*(w/2):(r+1)*(w/2)], m.Cb[off:])
		copy(c.Cr[r*(w/2):(r+1)*(w/2)], m.Cr[off:])
	}
}

// image is the canvas as an image.YCbCr, sharing its planes.
func (c *canvas) image() *image.YCbCr {
	return &image.YCbCr{
		Y: c.Y, Cb: c.Cb, Cr: c.Cr, YStride: c.W, CStride: c.W / 2,
		SubsampleRatio: image.YCbCrSubsampleRatio420, Rect: image.Rect(0, 0, c.W, c.H),
	}
}

// burn draws boxes into a copy of a picture and encodes it: one access
// unit. A JPEG that does not decode gives no frame and no error.
func (b *burner) burn(p *Picture, boxes []boxMsg) (nalus [][]byte, keyframe bool, err error) {
	pic, err := p.YCbCr420()
	if err != nil {
		return nil, false, nil
	}
	for pic.Rect.Dx() > annotateMaxWidth {
		pic = halve(pic)
	}
	w, h := pic.Rect.Dx()&^1, pic.Rect.Dy()&^1 // 4:2:0 needs even dimensions
	if w == 0 || h == 0 {
		return nil, false, nil
	}
	start := time.Now()
	b.canvas.copyOf(pic, w, h)
	drawDetections(&b.canvas, boxes)
	stageSpan(p.Ref, "media.draw", start, attribute.Int("hydris.media.boxes", len(boxes)), attribute.Int("hydris.frame.width", w), attribute.Int("hydris.frame.height", h))
	var fresh time.Time
	if f := p.Ref.GetFrom(); f != nil {
		fresh = f.AsTime()
	}
	start = time.Now()
	nalus, keyframe, err = b.encode(b.canvas.image(), fresh)
	stageSpan(p.Ref, "media.encode", start, attribute.String("hydris.media.encoder", b.backend), attribute.Bool("hydris.frame.keyframe", keyframe),
		attribute.Int("hydris.media.nalus", len(nalus)))
	return nalus, keyframe, err
}

// drawDetections draws boxes, given in pixels of the frame the detector
// saw, onto f: each one's mask tinted, its outline, and its label with its
// confidence above it (inside, at the top of the picture).
func drawDetections(f *canvas, boxes []boxMsg) {
	thick := max(2, f.W/400)
	scale := max(1, f.H/480) // of the 8×16 font
	for _, bx := range boxes {
		if bx.FrameWidth == 0 || bx.FrameHeight == 0 {
			continue
		}
		sx := float64(f.W) / float64(bx.FrameWidth)
		sy := float64(f.H) / float64(bx.FrameHeight)
		color, width, label := styleOf(bx, thick)
		if m := bx.Mask; m != nil {
			tintMask(f, m, sx, sy, color)
		}
		x0, y0 := int(float64(bx.X)*sx), int(float64(bx.Y)*sy)
		x1, y1 := int(math.Ceil(float64(bx.X+bx.Width)*sx)), int(math.Ceil(float64(bx.Y+bx.Height)*sy))
		fillRect(f, x0, y0, x1, y0+width, color, 1)
		fillRect(f, x0, y1-width, x1, y1, color, 1)
		fillRect(f, x0, y0, x0+width, y1, color, 1)
		fillRect(f, x1-width, y0, x1, y1, color, 1)

		if label == "" {
			continue
		}
		pad := scale
		tw, th := len([]rune(label))*glyphW*scale+2*pad, glyphH*scale+2*pad
		ty := y0 - th
		if ty < 0 {
			ty = y0 + width
		}
		shadeRect(f, x0, ty, x0+tw, ty+th, labelShade)
		drawText(f, x0+pad, ty+pad, scale, label, labelColor)
	}
}

// fillRect blends c over the pixels of [x0,x1)×[y0,y1), clipped to the
// picture: alpha 1 paints them.
func fillRect(f *canvas, x0, y0, x1, y1 int, c [3]byte, alpha float64) {
	x0, y0 = max(x0, 0), max(y0, 0)
	x1, y1 = min(x1, f.W), min(y1, f.H)
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			blend(&f.Y[y*f.W+x], c[0], alpha)
		}
	}
	cw := f.W / 2
	for y := y0 / 2; y < (y1+1)/2 && y < f.H/2; y++ {
		for x := x0 / 2; x < (x1+1)/2 && x < cw; x++ {
			blend(&f.Cb[y*cw+x], c[1], alpha)
			blend(&f.Cr[y*cw+x], c[2], alpha)
		}
	}
}

// shadeRect darkens [x0,x1)×[y0,y1), clipped, keeping its colors.
func shadeRect(f *canvas, x0, y0, x1, y1 int, amount float64) {
	x0, y0 = max(x0, 0), max(y0, 0)
	x1, y1 = min(x1, f.W), min(y1, f.H)
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			blend(&f.Y[y*f.W+x], 0, amount)
		}
	}
	cw := f.W / 2
	for y := y0 / 2; y < (y1+1)/2 && y < f.H/2; y++ {
		for x := x0 / 2; x < (x1+1)/2 && x < cw; x++ {
			blend(&f.Cb[y*cw+x], 128, amount)
			blend(&f.Cr[y*cw+x], 128, amount)
		}
	}
}

func blend(p *byte, c byte, alpha float64) {
	*p = byte(float64(*p)*(1-alpha) + float64(c)*alpha + 0.5)
}

// tintMask tints the pixels a mask marks in color; the mask is in pixels of
// the frame the detector saw, scaled to the picture by sx, sy.
func tintMask(f *canvas, m *maskMsg, sx, sy float64, color [3]byte) {
	if m.Width == 0 || m.Height == 0 || len(m.Bits)*8 < int(m.Width*m.Height) {
		return
	}
	marked := func(px, py int) bool {
		mx := int(float64(px)/sx) - int(m.X)
		my := int(float64(py)/sy) - int(m.Y)
		if mx < 0 || my < 0 || mx >= int(m.Width) || my >= int(m.Height) {
			return false
		}
		i := my*int(m.Width) + mx
		return m.Bits[i/8]&(0x80>>(i%8)) != 0
	}
	x0, y0 := max(int(float64(m.X)*sx), 0), max(int(float64(m.Y)*sy), 0)
	x1 := min(int(math.Ceil(float64(m.X+m.Width)*sx)), f.W)
	y1 := min(int(math.Ceil(float64(m.Y+m.Height)*sy)), f.H)
	cw := f.W / 2
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if !marked(x, y) {
				continue
			}
			blend(&f.Y[y*f.W+x], color[0], maskAlpha)
			if x%2 == 0 && y%2 == 0 && y/2 < f.H/2 && x/2 < cw {
				blend(&f.Cb[(y/2)*cw+x/2], color[1], maskAlpha)
				blend(&f.Cr[(y/2)*cw+x/2], color[2], maskAlpha)
			}
		}
	}
}

// drawText draws text in the 8×16 font, scaled, with its top left at x, y.
// Only luma is drawn: the text is white or grey on the shaded label.
func drawText(f *canvas, x, y, scale int, text string, c [3]byte) {
	for _, r := range text {
		g := glyphs[r]
		if g == nil {
			g = glyphs['?']
		}
		for gy := range glyphH * scale {
			py := y + gy
			if py < 0 || py >= f.H {
				continue
			}
			for gx := range glyphW * scale {
				px := x + gx
				if px < 0 || px >= f.W {
					continue
				}
				if a := g[(gy/scale)*glyphW+gx/scale]; a != 0 {
					blend(&f.Y[py*f.W+px], c[0], float64(a)/255)
				}
			}
		}
		x += glyphW * scale
	}
}

const (
	glyphW = 8
	glyphH = 16
)

// glyphs are the printable ASCII characters of an 8×16 font, rasterised
// once as coverage masks.
var glyphs = func() map[rune]*[glyphW * glyphH]uint8 {
	face := inconsolata.Regular8x16
	out := make(map[rune]*[glyphW * glyphH]uint8)
	dst := image.NewAlpha(image.Rect(0, 0, glyphW, glyphH))
	for r := rune(32); r < 127; r++ {
		draw.Draw(dst, dst.Bounds(), image.Transparent, image.Point{}, draw.Src)
		d := &font.Drawer{Dst: dst, Src: image.Opaque, Face: face, Dot: fixed.P(0, face.Ascent)}
		d.DrawString(string(r))
		g := new([glyphW * glyphH]uint8)
		copy(g[:], dst.Pix)
		out[r] = g
	}
	return out
}()
