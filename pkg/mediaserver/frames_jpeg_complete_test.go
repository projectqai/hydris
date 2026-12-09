package mediaserver

import (
	"bytes"
	"image"
	"image/jpeg"
	"testing"
)

func TestJPEGComplete(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 64, 48)), nil); err != nil {
		t.Fatal(err)
	}
	whole := buf.Bytes()
	if !jpegComplete(whole) {
		t.Fatal("whole image: want complete")
	}
	if !jpegComplete(append(append([]byte(nil), whole...), 0, 0, 0)) {
		t.Fatal("zero padded: want complete")
	}
	cut := whole[:len(whole)-40]
	if _, _, err := image.DecodeConfig(bytes.NewReader(cut)); err != nil {
		t.Fatalf("cut image header: %v", err)
	}
	if jpegComplete(cut) {
		t.Fatal("cut image: want incomplete")
	}
	if jpegComplete(nil) {
		t.Fatal("empty: want incomplete")
	}
}
