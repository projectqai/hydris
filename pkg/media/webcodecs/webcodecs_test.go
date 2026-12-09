package webcodecs

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/projectqai/hydris/pkg/media/testvideo"
)

func TestH264Codec(t *testing.T) {
	aus, err := testvideo.Levels(64, 48, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	c := Codec(ContentTypeH264, aus[0].Data)
	if !strings.HasPrefix(c, "avc1.") || len(c) != len("avc1.64001F") {
		t.Fatalf("codec of a keyframe: %q", c)
	}
	if ContentType(c) != ContentTypeH264 {
		t.Fatalf("%q: content type %q", c, ContentType(c))
	}
	if c := Codec(ContentTypeH264, nil); c != "avc1" {
		t.Fatalf("codec of no SPS: %q, want the bare avc1", c)
	}
}

// an SPS of x265, main profile level 3.1, with emulation prevention bytes
func TestH265Codec(t *testing.T) {
	sps, _ := hex.DecodeString(strings.ReplaceAll("42 01 01 01 60 00 00 03 00 90 00 00 03 00 00 03 00 5d a0 02 80 80 2d 16 36 b9 24 cb f0 08 00 00 03 00 08 00 00 03 01 e0 80", " ", ""))
	if c := H265Codec(sps); c != "hvc1.1.6.L93.90" {
		t.Fatalf("codec %q, want hvc1.1.6.L93.90", c)
	}
	for _, c := range []string{"hev1.1.6.L93.B0", "hvc1", "video/H265"} {
		if ContentType(c) != ContentTypeH265 {
			t.Errorf("%q: not H265", c)
		}
	}
	if ContentType("opus") != "" {
		t.Error("opus is video")
	}
}
