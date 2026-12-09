package hal

import (
	"fmt"
	"image"
	"time"

	"github.com/aep/gaal"

	"github.com/projectqai/hydris/pkg/media/codecs"
)

// VideoEncoder encodes the pictures of one camera, of one size, to one
// video stream. It is not safe for concurrent use.
//
// What every backend hands out: a stream a WebRTC receiver plays, without
// reordering (no B pictures: each unit is its picture's, in order). H264
// says full range in its SPS, as the pictures it takes are, and has its
// parameter sets before every keyframe; VP8 is BT.601 by definition.
type VideoEncoder interface {
	// Encode takes a picture of the size the encoder was opened for, in
	// BT.601 full range as image.YCbCr means (JFIF), captured at captured,
	// and returns the access units that are ready: usually that picture's
	// alone, but an encoder may hand one out with the next picture's.
	// keyframe asks for the picture to be a keyframe. The picture is the
	// caller's again when Encode returns. An error means the encoder is
	// unusable.
	Encode(img *image.YCbCr, captured time.Time, keyframe bool) ([]EncodedVideo, error)
	Close()
}

// EncodedVideo is one picture's unit: an access unit, Annex B, for H264,
// a frame for VP8 and VP9. A keyframe decodes on its own; an H264 one
// starts with its parameter sets (SPS and PPS).
type EncodedVideo struct {
	AU       []byte
	Keyframe bool
	// Captured is when the picture it encodes was captured.
	Captured time.Time
}

// VideoEncoderOptions says what to encode.
type VideoEncoderOptions struct {
	Width, Height int
	// FPS is the rate pictures come at, for the encoder's rate control.
	FPS float64
	// Bitrate in bits per second; 0: the backend's choice for the size.
	Bitrate int
	// KeyframeInterval is how often a keyframe comes unasked; 0: a
	// second.
	KeyframeInterval time.Duration
}

// DefaultVideoBitrate is the bitrate an encoder of w×h at fps is opened
// with when none is asked for: about 0.1 bit per pixel and picture
// (2.8 Mbit/s for 720p30), at most 20 Mbit/s.
func DefaultVideoBitrate(w, h int, fps float64) int {
	if fps <= 0 {
		fps = 30
	}
	return int(min(float64(w*h)*fps*0.1, 20e6))
}

// VideoBitrateSetter is a VideoEncoder whose bitrate can change while it
// runs: a receiver's estimate (REMB) is followed this way. Every encoder
// of OpenVideoEncoder is one; a backend that cannot change it keeps the
// bitrate it was opened with.
type VideoBitrateSetter interface {
	// SetBitrate sets the bitrate to stay under, bits/s; 0: the backend's
	// choice for the size.
	SetBitrate(bps int)
}

// encodeWait is how long Encode waits for its picture's unit, when the
// backend has none ready: hardware encoders hand units out after the call
// that sent the picture, and waiting a little saves a picture of delay.
const encodeWait = 10 * time.Millisecond

// encoderCodec is the gaal codec of what hal encodes.
func encoderCodec(codec string) (gaal.Codec, error) {
	switch codec {
	case "h264":
		return gaal.H264, nil
	case "vp8":
		return gaal.VP8, nil
	case "vp9":
		return gaal.VP9, nil
	}
	return 0, fmt.Errorf("no %s video encoder", codec)
}

// VideoEncoderAvailable says why this node cannot encode codec ("h264",
// "vp8", "vp9"), nil when it can.
func VideoEncoderAvailable(codec string) error {
	c, err := encoderCodec(codec)
	if err != nil {
		return err
	}
	if len(codecs.Lib().Backends(c, gaal.Encode)) > 0 {
		return nil
	}
	e, err := codecs.Lib().NewVideoEncoder(gaal.VideoConfig{Codec: c, Width: 320, Height: 240})
	if err != nil {
		return err
	}
	_ = e.Close()
	return nil
}

// OpenVideoEncoder opens an encoder of the node's best backend: hardware
// before software.
func OpenVideoEncoder(codec string, o VideoEncoderOptions) (VideoEncoder, error) {
	return openVideoEncoder(codecs.Lib(), codec, o)
}

// OpenVideoEncoderFrom opens an encoder of the backend named name only:
// for tests of a backend, and to compare them.
func OpenVideoEncoderFrom(name, codec string, o VideoEncoderOptions) (VideoEncoder, error) {
	return openVideoEncoder(codecs.From(name), codec, o)
}

// VideoEncoderNames are the backends that encode codec here, the first
// tried first.
func VideoEncoderNames(codec string) []string {
	c, err := encoderCodec(codec)
	if err != nil {
		return nil
	}
	var out []string
	for _, b := range codecs.Lib().Backends(c, gaal.Encode) {
		out = append(out, b.Name)
	}
	return out
}

// SoftwareVideoEncoderNames are the VideoEncoderNames that encode on the
// CPU: what they make of a picture does not depend on the node's hardware.
func SoftwareVideoEncoderNames(codec string) []string {
	c, err := encoderCodec(codec)
	if err != nil {
		return nil
	}
	var out []string
	for _, b := range codecs.Lib().Backends(c, gaal.Encode) {
		if !b.Hardware {
			out = append(out, b.Name)
		}
	}
	return out
}

func openVideoEncoder(lib *gaal.Library, codec string, o VideoEncoderOptions) (VideoEncoder, error) {
	c, err := encoderCodec(codec)
	if err != nil {
		return nil, err
	}
	if o.Width <= 0 || o.Height <= 0 || o.Width%2 != 0 || o.Height%2 != 0 {
		return nil, fmt.Errorf("video encoder: size %dx%d", o.Width, o.Height)
	}
	fps := o.FPS
	if fps <= 0 {
		fps = 30
	}
	every := o.KeyframeInterval
	if every <= 0 {
		every = time.Second
	}
	bitrate := o.Bitrate
	if bitrate <= 0 {
		bitrate = DefaultVideoBitrate(o.Width, o.Height, fps)
	}
	e, err := lib.NewVideoEncoder(gaal.VideoConfig{
		Codec:         c,
		Width:         o.Width,
		Height:        o.Height,
		FPS:           max(1, int(fps+0.5)),
		Bitrate:       bitrate,
		KeyframeEvery: max(1, int(every.Seconds()*fps+0.5)),
		Range:         gaal.RangeFull,
	})
	if err != nil {
		return nil, err
	}
	return &gaalEncoder{e: e, o: o, captured: map[time.Duration]time.Time{}}, nil
}

// gaalEncoder is a gaal encoder as a VideoEncoder. Each picture is sent
// with a PTS of its own, by which its unit's capture time is found.
type gaalEncoder struct {
	e        gaal.VideoEncoder
	o        VideoEncoderOptions
	frames   gaal.FramePool
	pts      time.Duration
	captured map[time.Duration]time.Time // of the pictures not handed out
}

// maxPending bounds the pictures an encoder holds: a backend that never
// hands one out does not grow captured.
const maxPending = 64

func (g *gaalEncoder) Encode(img *image.YCbCr, captured time.Time, keyframe bool) ([]EncodedVideo, error) {
	f := g.frames.Get(g.o.Width, g.o.Height, gaal.I420)
	defer f.Release()
	if err := codecs.FromYCbCr(f, img); err != nil {
		return nil, err
	}
	g.pts += ptsStep
	f.PTS, f.Range, f.ForceKeyframe = g.pts, gaal.RangeFull, keyframe
	g.captured[g.pts] = captured
	delete(g.captured, g.pts-maxPending*ptsStep)
	if err := g.e.Send(f); err != nil {
		return nil, err
	}
	var out []EncodedVideo
	for {
		p, err := g.e.Receive()
		if err == gaal.ErrAgain && len(out) == 0 {
			p, err = gaal.ReceiveWait(g.e, encodeWait)
			if err == gaal.ErrTimeout {
				return nil, nil
			}
		}
		if err == gaal.ErrAgain {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		u := EncodedVideo{AU: append([]byte(nil), p.Data...), Keyframe: p.Keyframe, Captured: g.captured[p.PTS]}
		delete(g.captured, p.PTS)
		p.Release()
		out = append(out, u)
		if u.Captured.Equal(captured) {
			return out, nil
		}
	}
}

// SetBitrate implements VideoBitrateSetter.
func (g *gaalEncoder) SetBitrate(bps int) {
	if bps <= 0 {
		bps = DefaultVideoBitrate(g.o.Width, g.o.Height, g.o.FPS)
	}
	if s, ok := g.e.(gaal.BitrateSetter); ok {
		_ = s.SetBitrate(bps)
	}
}

func (g *gaalEncoder) Close() { _ = g.e.Close() }
