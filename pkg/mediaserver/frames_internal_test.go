package mediaserver

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// A frame comes at the size it was decoded at unless a width is asked for,
// in either format, and one size does not change another.
func TestGrabbedSizes(t *testing.T) {
	const maxWidth = 1280
	const w, h = 2*maxWidth + 1, 721 // odd: the chroma planes round up
	f := &grabbed{pic: &Picture{Image: image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)}, width: w, height: h}
	planes, rw, rh, err := f.ycbcr420(0)
	if err != nil || rw != w || rh != h || len(planes.GetY()) != w*h || len(planes.GetCb()) != (w+1)/2*((h+1)/2) {
		t.Fatalf("planes: %dx%d, %d luma bytes (%v)", rw, rh, len(planes.GetY()), err)
	}
	img, jw, jh, err := f.asJPEG(maxWidth)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(img))
	if err != nil || jw > maxWidth || jw != w/2 || cfg.Width != jw || cfg.Height != jh {
		t.Fatalf("jpeg: %dx%d (%v), says %dx%d", cfg.Width, cfg.Height, err, jw, jh)
	}
	// asked for after the JPEG: still the whole picture
	if _, rw, _, _ := f.ycbcr420(0); rw != w {
		t.Fatalf("planes after jpeg: width %d", rw)
	}
	// planes scaled as the JPEG is
	if small, sw, sh, _ := f.ycbcr420(maxWidth); sw != jw || sh != jh || len(small.GetY()) != sw*sh {
		t.Fatalf("scaled planes: %dx%d, %d luma bytes", sw, sh, len(small.GetY()))
	}
}

// A picture that is not 4:2:0 (a 4:4:4 or 4:2:2 JPEG) is handed out as
// 4:2:0 all the same.
func TestTo420(t *testing.T) {
	const w, h = 5, 3
	m := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio444)
	for i := range m.Y {
		m.Y[i], m.Cb[i], m.Cr[i] = byte(i), 100, 200
	}
	out, err := (&Picture{Image: m}).YCbCr420()
	if err != nil {
		t.Fatal(err)
	}
	if out.SubsampleRatio != image.YCbCrSubsampleRatio420 || out.Rect != m.Rect || len(out.Cb) != (w+1)/2*((h+1)/2) {
		t.Fatalf("got %v %v, %d chroma samples", out.SubsampleRatio, out.Rect, len(out.Cb))
	}
	for y := range h {
		for x := range w {
			if out.Y[out.YOffset(x, y)] != m.Y[m.YOffset(x, y)] {
				t.Fatalf("luma at %d,%d changed", x, y)
			}
		}
	}
	for i := range out.Cb {
		if out.Cb[i] != 100 || out.Cr[i] != 200 {
			t.Fatalf("chroma sample %d: %d %d", i, out.Cb[i], out.Cr[i])
		}
	}
}

// A JPEG image is decoded once, however many ask for its picture.
func TestPictureDecodedOnce(t *testing.T) {
	p := &Picture{JPEG: testJPEG(t, 64, 48, 100)}
	a, err := p.YCbCr420()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := p.YCbCr420()
	if a != b {
		t.Fatal("decoded twice")
	}
	if a.Rect.Dx() != 64 || a.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		t.Fatalf("%v %v", a.Rect, a.SubsampleRatio)
	}
	if _, err := (&Picture{JPEG: []byte("not a jpeg")}).YCbCr420(); err == nil {
		t.Fatal("garbage decoded")
	}
}

// Only components there are frames of can be grabbed.
func TestGrabFrameComponent(t *testing.T) {
	s := &FrameServer{grabbers: map[grabKey]*grabber{}}
	_, err := s.GrabFrame(context.Background(), connect.NewRequest(&pb.GrabFrameRequest{
		EntityId: "mic", Component: pb.EntityComponent_EntityComponentAudioFrame.Enum(), WaitMs: proto.Uint32(1),
	}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("grabbing audio_frame: %v", err)
	}
}

// A component is grabbed while a GrabFrame call for it runs, and for
// grabActive after the last one ended.
func TestGrabbing(t *testing.T) {
	s := NewFrameServer(nil)
	const cam = "cam"
	vf := pb.EntityComponent_EntityComponentVideoFrame
	if s.Grabbing(cam, vf) {
		t.Fatal("grabbed before any call")
	}
	end := s.called(grabKey{cam, vf})
	if !s.Grabbing(cam, vf) || s.Grabbing(cam, pb.EntityComponent_EntityComponentImage) {
		t.Fatal("a running call is not counted, or counted for another component")
	}
	end()
	if !s.Grabbing(cam, vf) {
		t.Fatal("not grabbed just after a call ended")
	}
	s.mu.Lock()
	s.callers[grabKey{cam, vf}].ended = time.Now().Add(-grabActive - time.Second)
	s.mu.Unlock()
	if s.Grabbing(cam, vf) {
		t.Fatal("still grabbed long after the last call")
	}
}

// refusingDecoder is a decoder that refuses the stream, as VideoToolbox
// does when it cannot create its session from the parameter sets.
type refusingDecoder struct{}

func (refusingDecoder) Decode([]byte) (*image.YCbCr, error) {
	return nil, errors.New("videotoolbox: create decoder: status -12911")
}
func (refusingDecoder) Close() {}

// A stream the decoder refuses cannot be decoded here
// (FailedPrecondition), as when there is no decoder at all: a synced view
// then plays it live instead of failing.
func TestDecodeRefusedIsFailedPrecondition(t *testing.T) {
	d := &frameDecoder{dec: refusingDecoder{}}
	au := []byte{
		0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f, 0xda, // SPS
		0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80, // PPS
		0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x33, // IDR
	}
	_, err := d.decode(&sample{contentType: contentTypeH264, body: au})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
}
