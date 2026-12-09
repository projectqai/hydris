//go:build linux && !android && (amd64 || arm64)

package platform

// The live tests run against the host's cameras: HW_CAMERA=1 go test ./hal/native/ -run HWCamera

import (
	"bytes"
	"image/jpeg"
	"os"
	"testing"
	"time"

	"github.com/aep/gaal"
	"github.com/aep/gaal/camera"

	"github.com/projectqai/hydris/hal"
)

func testFrame(w, h int, format gaal.PixelFormat) *gaal.VideoFrame {
	f := gaal.NewVideoFrame(w, h, format)
	for i := range f.Y {
		f.Y[i] = byte(i)
	}
	for i := range f.U {
		f.U[i] = byte(100 + i)
	}
	for i := range f.V {
		f.V[i] = byte(200 + i)
	}
	return f
}

func TestFrameImageI420(t *testing.T) {
	f := testFrame(5, 3, gaal.I420) // odd sizes: chroma 3x2
	img, err := frameImage(f)
	if err != nil {
		t.Fatal(err)
	}
	for y := range 3 {
		for x := range 5 {
			if got, want := img.Y[img.YOffset(x, y)], f.Y[y*f.YStride+x]; got != want {
				t.Fatalf("Y(%d,%d) = %d, want %d", x, y, got, want)
			}
			ci := img.COffset(x, y)
			if got, want := img.Cb[ci], f.U[(y/2)*f.UVStride+x/2]; got != want {
				t.Fatalf("Cb(%d,%d) = %d, want %d", x, y, got, want)
			}
			if got, want := img.Cr[ci], f.V[(y/2)*f.UVStride+x/2]; got != want {
				t.Fatalf("Cr(%d,%d) = %d, want %d", x, y, got, want)
			}
		}
	}
}

func TestFrameImageNV12(t *testing.T) {
	f := testFrame(4, 4, gaal.NV12)
	img, err := frameImage(f)
	if err != nil {
		t.Fatal(err)
	}
	for y := range 2 {
		for x := range 2 {
			ci := img.COffset(2*x, 2*y)
			if got, want := img.Cb[ci], f.U[y*f.UVStride+2*x]; got != want {
				t.Fatalf("Cb(%d,%d) = %d, want %d", x, y, got, want)
			}
			if got, want := img.Cr[ci], f.U[y*f.UVStride+2*x+1]; got != want {
				t.Fatalf("Cr(%d,%d) = %d, want %d", x, y, got, want)
			}
		}
	}
}

func TestFrameImageShort(t *testing.T) {
	f := testFrame(4, 4, gaal.I420)
	f.V = f.V[:1]
	if _, err := frameImage(f); err == nil {
		t.Fatal("short frame accepted")
	}
}

func hwCameras(t *testing.T) []hal.CameraDevice {
	t.Helper()
	if os.Getenv("HW_CAMERA") == "" {
		t.Skip("needs HW_CAMERA=1 and a V4L2 camera")
	}
	devs := scanCameras()
	if len(devs) == 0 {
		t.Skip("no V4L2 camera")
	}
	for _, d := range devs {
		t.Logf("camera %+v", d)
	}
	return devs
}

// TestHWCameraRead reads frames through the HAL calls: JPEG from an MJPEG
// camera, a 4:2:0 image from a raw one.
func TestHWCameraRead(t *testing.T) {
	d := hwCameras(t)[0]
	h, err := v4l2Open(d.ID, hal.CameraOptions{Width: 640, Height: 480, FPS: 15})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v4l2Close(h) }()
	var last time.Time
	for i := range 10 {
		f, err := v4l2Read(h)
		if err != nil {
			t.Fatal(err)
		}
		if age := time.Since(f.Captured); age < 0 || age > time.Second {
			t.Fatalf("frame %d captured %v ago", i, age)
		}
		if !f.Captured.After(last) {
			t.Fatalf("frame %d not after the one before", i)
		}
		last = f.Captured
		switch {
		case f.JPEG != nil:
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(f.JPEG))
			if err != nil {
				t.Fatalf("frame %d: %v", i, err)
			}
			if cfg.Width != f.Width || cfg.Height != f.Height {
				t.Fatalf("frame %d: JPEG %dx%d, frame says %dx%d", i, cfg.Width, cfg.Height, f.Width, f.Height)
			}
			if _, err := jpeg.Decode(bytes.NewReader(f.JPEG)); err != nil {
				t.Fatalf("frame %d: %v", i, err)
			}
		case f.Image != nil:
			if b := f.Image.Bounds(); b.Dx() != f.Width || b.Dy() != f.Height {
				t.Fatalf("frame %d: image %v, frame says %dx%d", i, b, f.Width, f.Height)
			}
		default:
			t.Fatalf("frame %d: neither JPEG nor image", i)
		}
		if i == 0 {
			t.Logf("%dx%d jpeg=%d bytes image=%T", f.Width, f.Height, len(f.JPEG), f.Image)
		}
	}
}

// TestHWCameraI420 decodes through gaal, as a raw camera would be read, and
// converts the frames to images.
func TestHWCameraI420(t *testing.T) {
	d := hwCameras(t)[0]
	cam, err := camera.Open(camera.Config{Device: d.Path, Width: 640, Height: 480, FPS: 15, Library: cameraLib})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cam.Close() }()
	t.Log(cam.Name())
	for i := range 5 {
		f, err := cam.Next(readTimeout)
		if err != nil {
			t.Fatal(err)
		}
		img, err := frameImage(f)
		f.Release()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			t.Logf("%v %v", img.Bounds(), img.SubsampleRatio)
		}
	}
}

// TestHWCameraCloseWhileReading closes a camera from another goroutine while
// a Read waits.
func TestHWCameraCloseWhileReading(t *testing.T) {
	d := hwCameras(t)[0]
	h, err := v4l2Open(d.ID, hal.CameraOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v4l2Read(h); err != nil {
		t.Fatal(err)
	}
	camMu.Lock()
	c := camHandles[h]
	camMu.Unlock()
	done := make(chan error)
	go func() {
		for {
			if _, err := c.capt.Capture(readTimeout); err != nil {
				done <- err
				return
			}
		}
	}()
	time.Sleep(100 * time.Millisecond)
	if err := v4l2Close(h); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Logf("read ended: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("read did not end on close")
	}
	if _, err := v4l2Read(h); err == nil {
		t.Fatal("read after close succeeded")
	}
}
