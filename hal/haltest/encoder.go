package haltest

import (
	"fmt"
	"image"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/pkg/media/annexb"
)

// RequireEncodersEnv lists, comma separated, the encoder backends whose
// conformance tests must run here rather than skip: CI and a developer's
// machine with the hardware set it, so that the tests cannot pass by
// skipping.
const RequireEncodersEnv = "HYDRIS_REQUIRE_ENCODERS"

// NeedVideoEncoder skips t when backend cannot encode codec here, or fails
// it when RequireEncodersEnv names it.
func NeedVideoEncoder(t testing.TB, backend, codec string) {
	t.Helper()
	e, err := hal.OpenVideoEncoderFrom(backend, codec, hal.VideoEncoderOptions{Width: 320, Height: 240, FPS: 30})
	if err == nil {
		e.Close()
		return
	}
	if slices.Contains(strings.Split(os.Getenv(RequireEncodersEnv), ","), backend) {
		t.Fatalf("%v (%s names %s)", err, RequireEncodersEnv, backend)
	}
	t.Skip(err)
}

// TestPicture is picture i of a moving test pattern of w×h, BT.601 full
// range: a gradient that scrolls, a black and a white bar (the extremes
// of full range), and coloured blocks.
func TestPicture(w, h, i int) *image.YCbCr {
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for y := range h {
		for x := range w {
			v := byte((x + y + 4*i) % 256)
			switch {
			case y < h/8:
				v = 0
			case y < h/4:
				v = 255
			}
			img.Y[y*img.YStride+x] = v
		}
	}
	for y := range h / 2 {
		for x := range w / 2 {
			cb, cr := byte(128), byte(128)
			if y >= h/4 {
				cb = byte(64 + ((x+2*i)/16)%4*32)
				cr = byte(64 + (y/16)%4*32)
			}
			img.Cb[y*img.CStride+x] = cb
			img.Cr[y*img.CStride+x] = cr
		}
	}
	return img
}

// VideoEncoderConformance checks what every hal.VideoEncoder promises,
// for backend: one access unit per picture, in order, timed as its
// picture; a keyframe first and when asked, with its parameter sets; an
// SPS that says full range; pictures that decode (with the node's
// decoder) to what was encoded; and, where it can be set, a bitrate that
// is followed.
func VideoEncoderConformance(t *testing.T, backend string) {
	NeedVideoEncoder(t, backend, "h264")
	NeedVideoDecoder(t, "h264", "to check what is encoded")
	for _, size := range [][2]int{{640, 360}, {1280, 720}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			conformance(t, backend, size[0], size[1])
		})
	}
}

func conformance(t *testing.T, backend string, w, h int) {
	const n, fps, askKey = 60, 30, 31
	enc, err := hal.OpenVideoEncoderFrom(backend, "h264", hal.VideoEncoderOptions{Width: w, Height: h, FPS: fps, Bitrate: 4_000_000})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	dec, err := hal.OpenVideoDecoder("h264")
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	t0 := time.Unix(1_700_000_000, 0)
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * time.Second / fps) }
	index := map[time.Time]int{}
	var (
		units   []hal.EncodedVideo
		pics    []int // the picture each unit is, by its Captured
		lagMax  int
		elapsed time.Duration
	)
	for i := range n {
		index[at(i)] = i
		pic := TestPicture(w, h, i)
		start := time.Now()
		us, err := enc.Encode(pic, at(i), i == askKey)
		elapsed += time.Since(start)
		if err != nil {
			t.Fatalf("picture %d: %v", i, err)
		}
		for _, u := range us {
			p, ok := index[u.Captured]
			if !ok {
				t.Fatalf("picture %d: a unit captured at %v, which no picture was", i, u.Captured)
			}
			lagMax = max(lagMax, i-p)
			units = append(units, u)
			pics = append(pics, p)
		}
	}
	t.Logf("%s %dx%d: %.2f ms a picture, %d units", backend, w, h, float64(elapsed.Microseconds())/1000/n, len(units))
	if len(units) < n-2 {
		t.Fatalf("%d units for %d pictures", len(units), n)
	}
	if lagMax > 1 {
		t.Errorf("a unit came %d pictures after its own; at most 1", lagMax)
	}
	for k := 1; k < len(pics); k++ {
		if pics[k] <= pics[k-1] {
			t.Fatalf("unit %d is picture %d after picture %d: out of order", k, pics[k], pics[k-1])
		}
	}
	if !units[0].Keyframe {
		t.Fatal("the first unit is no keyframe")
	}

	var bytes int
	for k, u := range units {
		nalus := annexb.Split(u.AU)
		isKey, hasSPS, hasPPS := false, false, false
		for _, nalu := range nalus {
			if len(nalu) == 0 {
				continue
			}
			switch h264.NALUType(nalu[0] & 0x1f) {
			case h264.NALUTypeIDR:
				isKey = true
			case h264.NALUTypeSPS:
				hasSPS = true
				checkSPS(t, nalu, w, h)
			case h264.NALUTypePPS:
				hasPPS = true
			}
		}
		if isKey != u.Keyframe {
			t.Errorf("unit %d (picture %d): Keyframe %v, IDR slice %v", k, pics[k], u.Keyframe, isKey)
		}
		if u.Keyframe && (!hasSPS || !hasPPS) {
			t.Errorf("keyframe %d (picture %d) without its parameter sets (SPS %v, PPS %v)", k, pics[k], hasSPS, hasPPS)
		}
		if pics[k] > 0 {
			bytes += len(u.AU)
		}
	}
	keyAt := -1
	for k, p := range pics {
		if p >= askKey && units[k].Keyframe {
			keyAt = p
			break
		}
	}
	if keyAt < 0 || keyAt > askKey+1 {
		t.Errorf("keyframe asked for at picture %d came at %d", askKey, keyAt)
	}
	if rate := float64(bytes*8) * fps / float64(n-1); rate > 3*4_000_000 {
		t.Errorf("%.1f Mbit/s for a 4 Mbit/s target", rate/1e6)
	}

	// what decodes is what was encoded
	for k, u := range units {
		img, err := dec.Decode(u.AU)
		if err != nil {
			t.Fatal(err)
		}
		if img == nil {
			t.Fatalf("unit %d (picture %d) decodes to no picture", k, pics[k])
		}
		want := TestPicture(w, h, pics[k])
		if b := img.Bounds(); b.Dx() != w || b.Dy() != h {
			t.Fatalf("unit %d decodes to %v, want %dx%d", k, b, w, h)
		}
		// minPSNR: hardware rate control starves the pictures after a
		// keyframe asked for in the middle of a GOP (MediaCodec: 26 dB)
		if p := PSNR(img.Y, img.YStride, want.Y, want.YStride, w, h); p < minPSNR {
			t.Errorf("picture %d: luma PSNR %.1f dB", pics[k], p)
		}
		if p := PSNR(img.Cb, img.CStride, want.Cb, want.CStride, w/2, h/2); p < minPSNR {
			t.Errorf("picture %d: Cb PSNR %.1f dB", pics[k], p)
		}
		// full range kept: black stays black and white white
		black, white := img.Y[(h/16)*img.YStride+w/2], img.Y[(3*h/16)*img.YStride+w/2]
		if black > 8 || white < 247 {
			t.Errorf("picture %d: black %d, white %d: the range was not kept", pics[k], black, white)
		}
	}

	if s, ok := enc.(hal.VideoBitrateSetter); ok {
		const target = 1_000_000
		s.SetBitrate(target)
		bytes = 0
		const more = 60
		for i := n; i < n+more; i++ {
			index[at(i)] = i
			us, err := enc.Encode(TestPicture(w, h, i), at(i), false)
			if err != nil {
				t.Fatal(err)
			}
			if i >= n+fps/2 { // after it had time to follow
				for _, u := range us {
					bytes += len(u.AU)
				}
			}
		}
		if rate := float64(bytes*8) * fps / float64(more-fps/2); rate > 2*target {
			t.Errorf("%.2f Mbit/s after SetBitrate(%.1f Mbit/s)", rate/1e6, target/1e6)
		} else {
			t.Logf("%.2f Mbit/s after SetBitrate(%.1f Mbit/s)", rate/1e6, target/1e6)
		}
	}
}

// minPSNR is the least a picture decodes to, in dB, against what was
// encoded: well under it, an encoder is broken.
const minPSNR = 25

func checkSPS(t *testing.T, nalu []byte, w, h int) {
	t.Helper()
	var sps h264.SPS
	if err := sps.Unmarshal(nalu); err != nil {
		t.Fatalf("SPS: %v", err)
	}
	if sps.Width() != w || sps.Height() != h {
		t.Errorf("SPS says %dx%d, want %dx%d", sps.Width(), sps.Height(), w, h)
	}
	v := sps.VUI
	// the matrix is the backend's to say: players that take BT.709 for
	// BT.601 shift colours a little, nothing more
	if v == nil || !v.VideoSignalTypePresentFlag || !v.VideoFullRangeFlag {
		t.Errorf("SPS does not say full range: %+v", v)
	}
	if sps.ProfileIdc != 66 && sps.ProfileIdc != 77 && sps.ProfileIdc != 100 {
		t.Errorf("profile %d: want Baseline, Main or High", sps.ProfileIdc)
	}
	// a stream that does not say it never reorders lets a decoder assume
	// it reorders as much as its level allows: browsers then hold every
	// picture back a frame or more before showing it
	if v == nil || v.BitstreamRestriction == nil || v.BitstreamRestriction.MaxNumReorderFrames != 0 {
		var r any
		if v != nil {
			r = v.BitstreamRestriction
		}
		t.Errorf("SPS does not say that no picture is reordered (VUI bitstream_restriction %+v): decoders may hold pictures back", r)
	}
}

// PSNR of two planes of w×h, in dB.
func PSNR(a []byte, as int, b []byte, bs, w, h int) float64 {
	var se float64
	for y := range h {
		for x := range w {
			d := float64(a[y*as+x]) - float64(b[y*bs+x])
			se += d * d
		}
	}
	if se == 0 {
		return 99
	}
	return 10 * math.Log10(255*255*float64(w*h)/se)
}
