package hal

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"time"

	"github.com/aep/gaal"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"github.com/projectqai/hydris/hal/internal/ycbcr"
	"github.com/projectqai/hydris/pkg/media/annexb"
	"github.com/projectqai/hydris/pkg/media/codecs"
)

// VideoDecoder decodes one video stream, one access unit at a time.
// It is not safe for concurrent use.
type VideoDecoder interface {
	// Decode decodes one access unit, Annex B, and returns the picture it
	// completes, or nil when it completes none. The picture is the caller's
	// to keep. A decoder never returns a picture it had to guess: after an
	// error it returns none until the stream can be decoded again, at the
	// next keyframe. An error means the decoder is unusable.
	//
	// A decoder from OpenVideoDecoder hands out BT.601 full range, as
	// image.YCbCr means (JFIF), whatever the stream coded: it reads the
	// colour the stream's SPS says and converts.
	Decode(au []byte) (*image.YCbCr, error)
	Close()
}

// decodeWait is how long Decode waits for the picture of an access unit
// from a hardware decoder, which hands it out after the call that sent it.
// After decodeMisses access units in a row that gave none (a stream it
// does not decode), it waits no more, until a picture comes again.
const (
	decodeWait   = 200 * time.Millisecond
	decodeMisses = 3
)

// decoderCodec is the gaal codec of what hal decodes: H264 and H265,
// whose SPS says the colour to convert from.
// ptsStep is how far apart the PTS of successive units are: a backend
// keeps time in microseconds (MediaCodec) or less, so each unit's PTS
// stays its own.
const ptsStep = time.Millisecond

func decoderCodec(codec string) (gaal.Codec, error) {
	switch codec {
	case "h264":
		return gaal.H264, nil
	case "h265":
		return gaal.H265, nil
	}
	return 0, fmt.Errorf("no %s video decoder", codec)
}

// VideoDecoderAvailable says why codec ("h264", "h265") cannot be decoded
// here, nil when it can.
func VideoDecoderAvailable(codec string) error {
	c, err := decoderCodec(codec)
	if err != nil {
		return err
	}
	if len(codecs.Lib().Backends(c, gaal.Decode)) > 0 {
		return nil
	}
	d, err := codecs.Lib().NewVideoDecoder(gaal.VideoConfig{Codec: c})
	if err != nil {
		return err
	}
	_ = d.Close()
	return nil
}

// OpenVideoDecoder opens a decoder for codec ("h264", "h265"), the node's
// best: hardware before software.
func OpenVideoDecoder(codec string) (VideoDecoder, error) {
	return openVideoDecoder(codecs.Lib(), codec)
}

// OpenVideoDecoderFrom opens a decoder of the backend named name only:
// for tests of a backend, and to compare them.
func OpenVideoDecoderFrom(name, codec string) (VideoDecoder, error) {
	return openVideoDecoder(codecs.From(name), codec)
}

// VideoDecoderNames are the backends that decode codec here, the first
// tried first.
func VideoDecoderNames(codec string) []string {
	c, err := decoderCodec(codec)
	if err != nil {
		return nil
	}
	var out []string
	for _, b := range codecs.Lib().Backends(c, gaal.Decode) {
		out = append(out, b.Name)
	}
	return out
}

func openVideoDecoder(lib *gaal.Library, codec string) (VideoDecoder, error) {
	c, err := decoderCodec(codec)
	if err != nil {
		return nil, err
	}
	d, err := lib.NewVideoDecoder(gaal.VideoConfig{Codec: c, LowDelay: true})
	if err != nil {
		return nil, err
	}
	return &jfifDecoder{VideoDecoder: &gaalDecoder{d: d, codec: codec}, codec: codec}, nil
}

// gaalDecoder is a gaal decoder as a VideoDecoder: an access unit in, its
// own picture out. Each access unit is sent with a PTS of its own, by
// which its picture is told from one a backend still had.
type gaalDecoder struct {
	d      gaal.VideoDecoder
	codec  string
	pts    time.Duration
	misses int // access units in a row that gave no picture
}

func (g *gaalDecoder) Decode(au []byte) (*image.YCbCr, error) {
	if len(au) == 0 {
		return nil, nil
	}
	g.pts += ptsStep
	err := g.d.Send(gaal.Packet{Data: au, PTS: g.pts, Keyframe: keyframe(g.codec, au)})
	switch {
	case errors.Is(err, gaal.ErrCorrupt):
		// damaged, or after a loss before the next keyframe: no picture
		// until the stream can be decoded again
		g.drain()
		return nil, nil
	case err != nil:
		return nil, err
	}
	if !picture(g.codec, au) {
		g.drain()
		return nil, nil
	}
	wait := decodeWait
	if !g.d.Backend().Hardware || g.misses >= decodeMisses {
		wait = 0
	}
	for {
		f, err := g.d.Receive()
		if errors.Is(err, gaal.ErrAgain) && wait > 0 {
			f, err = gaal.ReceiveWait(g.d, wait)
		}
		switch {
		case errors.Is(err, gaal.ErrAgain), errors.Is(err, gaal.ErrTimeout), errors.Is(err, gaal.ErrCorrupt):
			g.misses++
			return nil, nil
		case err != nil:
			return nil, err
		}
		if f.PTS != g.pts {
			// of an access unit before, too late: the backend decodes,
			// and is waited for again
			f.Release()
			g.misses = 0
			wait = decodeWait
			continue
		}
		g.misses = 0
		img := codecs.ToYCbCr(f)
		f.Release()
		return img, nil
	}
}

// drain drops what a backend hands out late.
func (g *gaalDecoder) drain() {
	for {
		f, err := g.d.Receive()
		if err != nil {
			return
		}
		f.Release()
	}
}

func (g *gaalDecoder) Close() { _ = g.d.Close() }

// picture says whether an access unit codes a picture: H264 and H265
// ones may hold parameter sets only.
func picture(codec string, au []byte) bool {
	switch codec {
	case "h264":
		for _, n := range annexb.Split(au) {
			if len(n) > 0 && n[0]&0x1f >= 1 && n[0]&0x1f <= 5 {
				return true
			}
		}
		return false
	case "h265":
		for _, n := range annexb.Split(au) {
			if len(n) > 1 && (n[0]>>1)&0x3f < 32 {
				return true
			}
		}
		return false
	}
	return true
}

// keyframe says whether an access unit decodes on its own.
func keyframe(codec string, au []byte) bool {
	switch codec {
	case "h264":
		for _, n := range annexb.Split(au) {
			if len(n) > 0 && h264.NALUType(n[0]&0x1f) == h264.NALUTypeIDR {
				return true
			}
		}
	case "h265":
		for _, n := range annexb.Split(au) {
			if len(n) > 1 && (n[0]>>1)&0x3f >= 16 && (n[0]>>1)&0x3f <= 21 {
				return true
			}
		}
	}
	return false
}

// jfifDecoder converts what a backend decodes to BT.601 full range (JFIF):
// it watches the access units for SPS and reads the colour their VUI
// says, matrix and range; gaal hands pictures out as the stream coded
// them.
type jfifDecoder struct {
	VideoDecoder
	codec string

	sps    []byte       // the last SPS seen, nil before one
	colour ycbcr.Colour // what sps says
	known  bool         // sps parsed; else the defaults by picture size
}

func (d *jfifDecoder) Decode(au []byte) (*image.YCbCr, error) {
	d.watch(au)
	img, err := d.VideoDecoder.Decode(au)
	if img == nil {
		return img, err
	}
	c := d.colour
	if !d.known {
		c = ycbcr.Default(img.Rect.Dx(), img.Rect.Dy())
	}
	ycbcr.ToJFIF(img, c)
	return img, err
}

// watch reads the colour of an SPS in au, when it is not the last one.
// A picture a backend holds back across a new SPS is converted as the new
// one says; streams do not change colour in the middle.
func (d *jfifDecoder) watch(au []byte) {
	for _, n := range annexb.Split(au) {
		if !isSPS(d.codec, n) {
			continue
		}
		if d.sps != nil && bytes.Equal(n, d.sps) {
			return
		}
		d.sps = append(d.sps[:0:0], n...)
		d.colour, d.known = spsColour(d.codec, n)
		return
	}
}

func isSPS(codec string, n []byte) bool {
	switch codec {
	case "h264":
		return len(n) > 0 && h264.NALUType(n[0]&0x1f) == h264.NALUTypeSPS
	case "h265":
		return len(n) > 1 && h265.NALUType((n[0]>>1)&0x3f) == h265.NALUType_SPS_NUT
	}
	return false
}

// spsColour is the colour an SPS says, the defaults for what it does not.
func spsColour(codec string, sps []byte) (ycbcr.Colour, bool) {
	switch codec {
	case "h264":
		var s h264.SPS
		if s.Unmarshal(sps) != nil {
			return ycbcr.Colour{}, false
		}
		w, h := s.Width(), s.Height()
		if v := s.VUI; v != nil {
			return ycbcr.FromVUI(v.VideoSignalTypePresentFlag, v.VideoFullRangeFlag,
				v.ColourDescriptionPresentFlag, v.MatrixCoefficients, w, h), true
		}
		return ycbcr.Default(w, h), true
	case "h265":
		var s h265.SPS
		if s.Unmarshal(sps) != nil {
			return ycbcr.Colour{}, false
		}
		w, h := s.Width(), s.Height()
		if v := s.VUI; v != nil {
			return ycbcr.FromVUI(v.VideoSignalTypePresentFlag, v.VideoFullRangeFlag,
				v.ColourDescriptionPresentFlag, v.MatrixCoefficients, w, h), true
		}
		return ycbcr.Default(w, h), true
	}
	return ycbcr.Colour{}, false
}
