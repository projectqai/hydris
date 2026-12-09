package annexb_test

import (
	"testing"

	"github.com/projectqai/hydris/pkg/media/annexb"
	"github.com/projectqai/hydris/pkg/media/testvideo"
)

// keyframe encodes one keyframe of w×h and returns its NAL units.
func keyframe(t *testing.T, w, h int) [][]byte {
	t.Helper()
	aus, err := testvideo.Levels(w, h, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	return annexb.Split(aus[0].Data)
}

func spsOf(t *testing.T, nalus [][]byte) []byte {
	t.Helper()
	for _, n := range nalus {
		if n[0]&0x1f == 7 {
			return n
		}
	}
	t.Fatal("no SPS")
	return nil
}

// The size an SPS says is the displayed one: cropping applied, so a size
// that is not a whole number of macroblocks comes out as encoded.
func TestSPSSizeAppliesCropping(t *testing.T) {
	for _, c := range []struct{ w, h int }{{64, 48}, {100, 74}, {1280, 720}} {
		if w, h := annexb.SPSSize(spsOf(t, keyframe(t, c.w, c.h))); w != c.w || h != c.h {
			t.Errorf("%dx%d: got %dx%d", c.w, c.h, w, h)
		}
	}
	if w, h := annexb.SPSSize([]byte{0x67, 0x42, 0xc0, 0x1f, 0xda}); w != 0 || h != 0 {
		t.Errorf("a truncated SPS: got %dx%d, want unknown", w, h)
	}
	if w, h := annexb.SPSSize(nil); w != 0 || h != 0 {
		t.Errorf("no SPS: got %dx%d", w, h)
	}
}

// Params knows the size of the SPS in effect, from the first one on and
// again after it changes; an SPS repeated as it was is not parsed again.
func TestParamsTrackSize(t *testing.T) {
	var p annexb.Params
	if p.Width != 0 || p.Height != 0 {
		t.Fatal("a size before any SPS")
	}
	_, _, _ = p.Prepare(keyframe(t, 100, 74))
	if p.Width != 100 || p.Height != 74 {
		t.Fatalf("got %dx%d, want 100x74", p.Width, p.Height)
	}
	// the same SPS again: kept, not parsed (a size set by hand survives)
	p.Width = 1
	_, _, _ = p.Prepare(keyframe(t, 100, 74))
	if p.Width != 1 {
		t.Error("an unchanged SPS was parsed again")
	}
	_, _, _ = p.Prepare(keyframe(t, 64, 48))
	if p.Width != 64 || p.Height != 48 {
		t.Fatalf("after the change: got %dx%d, want 64x48", p.Width, p.Height)
	}
}
