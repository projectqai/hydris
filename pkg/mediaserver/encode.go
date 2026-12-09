package mediaserver

import (
	"errors"
	"fmt"
	"image"
	"log/slog"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/pkg/media/annexb"
)

// What the media server encodes itself (pictures with detections drawn in,
// JPEG images as video) goes through a picEncoder: the node's best encoder
// of the subscription's codec (hal.OpenVideoEncoder: hardware first, a
// library after), H264, or VP8 where the node has no H264 encoder (see
// outputCodec). Pictures are BT.601 full range 4:2:0, what decoders hand
// out and every encoder takes.

// gop is the keyframe interval of what we encode: a subscription that
// misses a frame recovers at the next keyframe.
const gop = time.Second

// encodeFPS is the rate an encoder is opened for; the bitrate asked of it
// is corrected by the rate pictures really come at (picEncoder.rateFor).
const encodeFPS = 30

// untargetedBPP is the bitrate, in bits per pixel and picture, when no
// receiver says what it takes: about 5.5 Mbit/s for 720p30, which a
// receiver on this host or the LAN takes, and which keeps the boxes and
// labels drawn in sharp.
const untargetedBPP = 0.2

// picEncoder encodes pictures of one stream; a change of size opens a new
// encoder, which starts with a keyframe. A backend that fails is not
// opened again by it: the next picture opens the next one, so a stream
// outlives a hardware encoder that gives up.
type picEncoder struct {
	// codec is what it encodes: "h264" (the default) or "vp8"
	codec   string
	enc     hal.VideoEncoder
	backend string // enc's
	w, h    int
	wantKey bool
	failed  map[string]bool

	// target is the bitrate to stay under, bits/s; 0: none (untargetedBPP)
	target int64
	asked  int      // the bitrate last asked of enc
	fps    fpsMeter // of the pictures given, as they came
}

// forceKeyframe makes the next picture a keyframe (a receiver lost frames,
// or one joined).
func (e *picEncoder) forceKeyframe() { e.wantKey = true }

func (e *picEncoder) close() {
	if e.enc != nil {
		e.enc.Close()
		e.enc = nil
	}
}

// encode encodes a 4:2:0 picture of fresh (zero: it has none), cropped to
// even dimensions. It returns the units that are ready, usually the
// picture's own: H264 as NAL units, a VP8 frame as one.
func (e *picEncoder) encode(img *image.YCbCr, fresh time.Time) (nalus [][]byte, keyframe bool, err error) {
	w, h := img.Rect.Dx()&^1, img.Rect.Dy()&^1
	if w == 0 || h == 0 {
		return nil, false, nil
	}
	if img.Rect.Dx() != w || img.Rect.Dy() != h {
		img = img.SubImage(image.Rectangle{Min: img.Rect.Min, Max: img.Rect.Min.Add(image.Pt(w, h))}).(*image.YCbCr) //nolint:forcetypeassert // a YCbCr's SubImage is one
	}
	now := time.Now()
	captured := fresh
	if captured.IsZero() {
		captured = now
	}
	e.fps.add(now)
	if e.enc != nil && (e.w != w || e.h != h) {
		e.close()
	}
	if e.enc == nil {
		e.asked = e.rateFor(w, h)
		if e.enc, e.backend, err = openEncoder(e.codecName(), w, h, e.asked, e.failed); err != nil {
			return nil, false, err
		}
		e.w, e.h, e.wantKey = w, h, false
	} else if want := e.rateFor(w, h); changed(e.asked, want) {
		if s, ok := e.enc.(hal.VideoBitrateSetter); ok {
			s.SetBitrate(want)
			e.asked = want
		}
	}
	units, err := e.enc.Encode(img, captured, e.wantKey)
	if err != nil {
		slog.Warn("media: encoder failed, trying the next", "codec", e.codecName(), "backend", e.backend, "error", err)
		if e.failed == nil {
			e.failed = map[string]bool{}
		}
		e.failed[e.backend] = true
		e.close()
		return nil, false, nil // this picture is lost; the next opens another
	}
	e.wantKey = false
	for _, u := range units {
		if e.codecName() == "h264" {
			nalus = append(nalus, annexb.Split(u.AU)...)
		} else {
			nalus = append(nalus, u.AU)
		}
		keyframe = keyframe || u.Keyframe
	}
	return nalus, keyframe, nil
}

func (e *picEncoder) codecName() string {
	if e.codec == "" {
		return "h264"
	}
	return e.codec
}

// rateFor is the bitrate to ask of an encoder of w×h opened for encodeFPS:
// the target, or untargetedBPP, scaled for the rate pictures really come
// at, which the encoder's rate control does not see.
func (e *picEncoder) rateFor(w, h int) int {
	target := float64(e.target)
	if target <= 0 {
		target = float64(w*h) * encodeFPS * untargetedBPP
	}
	if fps := e.fps.rate(); fps > 0 {
		target *= encodeFPS / max(fps, 1)
	}
	return int(min(target, 50e6))
}

// changed says whether a bitrate moved enough to tell the encoder: by a
// tenth.
func changed(asked, want int) bool {
	return asked == 0 || want > asked*11/10 || want < asked*9/10
}

// fpsMeter measures the rate pictures come at, over the last ones.
type fpsMeter struct {
	times [16]time.Time
	n     int
}

func (m *fpsMeter) add(t time.Time) {
	m.times[m.n%len(m.times)] = t
	m.n++
}

// rate is pictures per second; 0 while too few came to say.
func (m *fpsMeter) rate() float64 {
	if m.n < 4 {
		return 0
	}
	k := min(m.n, len(m.times))
	newest := m.times[(m.n-1)%len(m.times)]
	oldest := m.times[(m.n-k)%len(m.times)]
	d := newest.Sub(oldest)
	if d <= 0 {
		return 0
	}
	return float64(k-1) / d.Seconds()
}

var encoderLogged sync.Map // by codec and backend: logged once

// encoderNames are the backends openEncoder tries, in turn
var encoderNames = hal.VideoEncoderNames

// openEncoder opens the node's best encoder of codec but those that failed
// before, and says which it is. Without one, the error says so with
// connect.CodeFailedPrecondition: what needs it plays without it.
func openEncoder(codec string, w, h, bitrate int, failed map[string]bool) (hal.VideoEncoder, string, error) {
	o := hal.VideoEncoderOptions{Width: w, Height: h, FPS: encodeFPS, Bitrate: bitrate, KeyframeInterval: gop}
	var why []error
	for _, name := range encoderNames(codec) {
		if failed[name] {
			continue
		}
		enc, err := hal.OpenVideoEncoderFrom(name, codec, o)
		if err != nil {
			why = append(why, err)
			continue
		}
		if _, logged := encoderLogged.LoadOrStore(codec+"/"+name, true); !logged {
			slog.Info("media: encoding " + codec + " with " + name)
		}
		return enc, name, nil
	}
	if len(why) == 0 {
		why = append(why, errors.New("no backend left"))
	}
	return nil, "", connect.NewError(connect.CodeFailedPrecondition,
		fmt.Errorf("no %s encoder on this node: %w", codec, errors.Join(why...)))
}
