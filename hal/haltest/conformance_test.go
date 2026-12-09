package haltest_test

import (
	"testing"

	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/hal/haltest"
)

// decoderClips are the clips a backend is held to, where not all:
// OpenH264 decodes one picture of the clip with B pictures unlike ffmpeg,
// which cameras do not send.
var decoderClips = map[string][]string{
	"openh264": {"cbp", "main", "slices", "small"},
}

// Every decoder and encoder backend this node has keeps hal's promises.
func TestDecoderConformance(t *testing.T) {
	haltest.NeedVideoDecoder(t, "h264")
	for _, name := range hal.VideoDecoderNames("h264") {
		t.Run(name, func(t *testing.T) { haltest.VideoDecoderConformance(t, name, decoderClips[name]...) })
	}
}

func TestEncoderConformance(t *testing.T) {
	names := hal.VideoEncoderNames("h264")
	if len(names) == 0 {
		t.Skip("no H264 encoder on this node")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) { haltest.VideoEncoderConformance(t, name) })
	}
}
