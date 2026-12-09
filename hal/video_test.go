package hal

import (
	"image"
	"testing"

	"github.com/projectqai/hydris/hal/internal/ycbcr"
	"github.com/projectqai/hydris/pkg/media/annexb"
)

// bitWriter writes an RBSP for test SPSs.
type bitWriter struct {
	out []byte
	n   int
}

func (w *bitWriter) u(n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.out = append(w.out, 0)
		}
		w.out[len(w.out)-1] |= byte(v>>i&1) << (7 - w.n%8)
		w.n++
	}
}

func (w *bitWriter) ue(v uint32) {
	v++
	n := 0
	for x := v; x > 1; x >>= 1 {
		n++
	}
	w.u(n, 0)
	w.u(n+1, v)
}

// vui is what a test SPS says of colour; nil: no video_signal_type.
type vui struct {
	full   bool
	matrix uint8 // 0: no colour_description
}

// testSPS is an H264 SPS NAL unit, Baseline, of a w×h picture (multiples
// of 16 but for the height's crop).
func testSPS(w, h int, v *vui) []byte {
	b := &bitWriter{}
	b.u(8, 66)
	b.u(8, 0xc0)
	b.u(8, 40)
	b.ue(0) // seq_parameter_set_id
	b.ue(0) // log2_max_frame_num_minus4
	b.ue(2) // pic_order_cnt_type
	b.ue(1) // max_num_ref_frames
	b.u(1, 0)
	mbw, mbh := (w+15)/16, (h+15)/16
	b.ue(uint32(mbw - 1))
	b.ue(uint32(mbh - 1))
	b.u(1, 1) // frame_mbs_only_flag
	b.u(1, 1) // direct_8x8_inference_flag
	if crop := (mbh*16 - h) / 2; crop > 0 {
		b.u(1, 1)
		b.ue(0)
		b.ue(0)
		b.ue(0)
		b.ue(uint32(crop))
	} else {
		b.u(1, 0)
	}
	b.u(1, 1) // vui_parameters_present_flag
	b.u(1, 0) // aspect_ratio_info_present_flag
	b.u(1, 0) // overscan_info_present_flag
	if v == nil {
		b.u(1, 0)
	} else {
		b.u(1, 1)
		b.u(3, 5) // video_format: unspecified
		if v.full {
			b.u(1, 1)
		} else {
			b.u(1, 0)
		}
		if v.matrix == 0 {
			b.u(1, 0)
		} else {
			b.u(1, 1)
			b.u(8, 1) // colour_primaries
			b.u(8, 1) // transfer_characteristics
			b.u(8, uint32(v.matrix))
		}
	}
	b.u(5, 0) // chroma_loc, timing, nal hrd, vcl hrd, pic_struct
	b.u(1, 0) // bitstream_restriction_flag
	b.u(1, 1) // rbsp_stop_one_bit
	for b.n%8 != 0 {
		b.u(1, 0)
	}
	out := []byte{0x67}
	zeros := 0
	for _, c := range b.out {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// fakeDecoder hands out a flat picture for every access unit.
type fakeDecoder struct {
	w, h      int
	y, cb, cr uint8
}

func (f *fakeDecoder) Decode([]byte) (*image.YCbCr, error) {
	img := image.NewYCbCr(image.Rect(0, 0, f.w, f.h), image.YCbCrSubsampleRatio420)
	for i := range img.Y {
		img.Y[i] = f.y
	}
	for i := range img.Cb {
		img.Cb[i], img.Cr[i] = f.cb, f.cr
	}
	return img, nil
}

func (f *fakeDecoder) Close() {}

func TestSPSColour(t *testing.T) {
	for _, c := range []struct {
		name string
		w, h int
		v    *vui
		want ycbcr.Colour
	}{
		{"unsignalled SD", 640, 480, nil, ycbcr.Colour{Matrix: ycbcr.MatrixSMPTE170M}},
		{"unsignalled HD", 1920, 1080, nil, ycbcr.Colour{Matrix: ycbcr.MatrixBT709}},
		{"full, no matrix, HD", 1920, 1080, &vui{full: true}, ycbcr.Colour{FullRange: true, Matrix: ycbcr.MatrixBT709}},
		{"full 601", 1280, 720, &vui{full: true, matrix: 6}, ycbcr.JFIF},
		{"limited 709 SD", 640, 480, &vui{matrix: 1}, ycbcr.Colour{Matrix: ycbcr.MatrixBT709}},
		{"limited 2020", 3840, 2160, &vui{matrix: 9}, ycbcr.Colour{Matrix: 9}},
	} {
		sps := testSPS(c.w, c.h, c.v)
		if w, h := annexb.SPSSize(sps); w != c.w || h != c.h {
			t.Fatalf("%s: test SPS is %dx%d", c.name, w, h)
		}
		got, ok := spsColour("h264", sps)
		if !ok || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", c.name, got, ok, c.want)
		}
	}
}

// openFake opens a decoder of fake pictures, converted as
// OpenVideoDecoder's are.
func openFake(t *testing.T, f *fakeDecoder) VideoDecoder {
	t.Helper()
	return &jfifDecoder{VideoDecoder: f, codec: "h264"}
}

func au(nalus ...[]byte) []byte { return annexb.Join(nalus) }

var slice = []byte{0x65, 0x88, 0x80}

func TestDecoderConverts(t *testing.T) {
	f := &fakeDecoder{w: 64, h: 48, y: 16, cb: 128, cr: 128}
	d := openFake(t, f)

	// unsignalled: limited, black 16 is 0
	img, _ := d.Decode(au(testSPS(64, 48, nil), slice))
	if img.Y[0] != 0 || img.Cb[0] != 128 {
		t.Fatalf("unsignalled black: %d %d", img.Y[0], img.Cb[0])
	}
	f.y = 235
	if img, _ = d.Decode(au(slice)); img.Y[0] != 255 {
		t.Fatalf("unsignalled white: %d", img.Y[0])
	}

	// full range BT.601 signalled: untouched
	f.y, f.cb, f.cr = 16, 60, 200
	img, _ = d.Decode(au(testSPS(64, 48, &vui{full: true, matrix: 6}), slice))
	if img.Y[0] != 16 || img.Cb[0] != 60 || img.Cr[0] != 200 {
		t.Fatalf("full range changed: %d %d %d", img.Y[0], img.Cb[0], img.Cr[0])
	}
	if img, _ = d.Decode(au(slice)); img.Y[0] != 16 {
		t.Fatalf("full range, next picture changed: %d", img.Y[0])
	}

	// limited BT.709: red (63, 102, 240) is JFIF red (76, 85, 255)
	f.y, f.cb, f.cr = 63, 102, 240
	img, _ = d.Decode(au(testSPS(64, 48, &vui{matrix: 1}), slice))
	if c := img.YCbCrAt(0, 0); !within(c.Y, 76) || !within(c.Cb, 85) || !within(c.Cr, 255) {
		t.Fatalf("limited BT.709 red: %v", c)
	}
}

func within(a, b uint8) bool { d := int(a) - int(b); return d >= -2 && d <= 2 }

// Before any SPS: the defaults for the picture's size.
func TestDecoderNoSPS(t *testing.T) {
	f := &fakeDecoder{w: 64, h: 48, y: 235, cb: 128, cr: 128}
	d := openFake(t, f)
	if img, _ := d.Decode(au(slice)); img.Y[0] != 255 {
		t.Fatalf("no SPS: %d, want 255", img.Y[0])
	}
}
