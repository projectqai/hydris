package mediaserver

import (
	"time"

	"github.com/projectqai/hydris/pkg/media/jpegdec"
)

// jpegEncoder turns JPEG images into H264 access units, one per image.
type jpegEncoder struct {
	picEncoder
}

// encode decodes one image and encodes it. A broken image gives no frame
// and no error.
func (e *jpegEncoder) encode(img []byte, fresh time.Time) (nalus [][]byte, keyframe bool, err error) {
	m, err := jpegdec.Decode420(img)
	if err != nil {
		return nil, false, nil
	}
	return e.picEncoder.encode(m, fresh)
}
