package mediaserver

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal/haltest"
)

func testJPEG(t *testing.T, w, h int, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	img.Set(1, 1, color.White)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// every image becomes one H264 frame; the first, and the first after a
// change of size, is a keyframe; a broken image is skipped
func TestJPEGEncoderFramePerImage(t *testing.T) {
	haltest.NeedAnyVideoEncoder(t, "h264")
	var enc jpegEncoder
	defer enc.close()
	sizes := [][2]int{{64, 48}, {64, 48}, {65, 49}, {32, 32}} // 65x49 crops to 64x48
	wantKey := []bool{true, false, false, true}
	for i, s := range sizes {
		nalus, key, err := enc.encode(testJPEG(t, s[0], s[1], uint8(i*40)), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if len(nalus) == 0 {
			t.Fatalf("image %d gave no frame", i)
		}
		if key != wantKey[i] {
			t.Errorf("image %d keyframe = %v, want %v", i, key, wantKey[i])
		}
	}
	if nalus, _, err := enc.encode([]byte("not a jpeg"), time.Time{}); err != nil || nalus != nil {
		t.Errorf("a broken image gave %d NAL units, %v", len(nalus), err)
	}
}
