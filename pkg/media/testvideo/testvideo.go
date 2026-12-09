// Package testvideo has H264 test streams, recorded once: flat pictures
// whose brightness says which frame they are. For tests of anything that
// decodes or passes on video; no encoder is needed to run them.
package testvideo

import (
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
)

//go:embed testdata/*.au
var streams embed.FS

// Level is the brightness (luma) of frame i of a Levels stream.
func Level(i int) int { return 16 + (8*i)%208 }

// AccessUnit is one encoded frame, Annex B.
type AccessUnit struct {
	Data     []byte
	Keyframe bool
}

// Levels is the first n frames of a stream of w×h, frame i of brightness
// Level(i), with a keyframe every gop frames. Only the streams in testdata
// are there (levels-WxH-gopG.au: per access unit, its length as 4 bytes
// big endian, 1 for a keyframe or 0, and its bytes).
func Levels(w, h, n, gop int) ([]AccessUnit, error) {
	b, err := streams.ReadFile(fmt.Sprintf("testdata/levels-%dx%d-gop%d.au", w, h, gop))
	if err != nil {
		return nil, fmt.Errorf("no %dx%d test stream with a keyframe every %d frames: %w", w, h, gop, err)
	}
	var out []AccessUnit
	for len(out) < n {
		if len(b) < 5 {
			return nil, fmt.Errorf("the %dx%d test stream has %d frames, not %d", w, h, len(out), n)
		}
		l := int(binary.BigEndian.Uint32(b))
		if len(b) < 5+l {
			return nil, errors.New("a test stream cut short")
		}
		out = append(out, AccessUnit{Data: b[5 : 5+l : 5+l], Keyframe: b[4] == 1})
		b = b[5+l:]
	}
	return out, nil
}
