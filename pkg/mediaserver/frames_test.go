package mediaserver_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/hal/haltest"
	"github.com/projectqai/hydris/pkg/media/testvideo"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// A JPEG image is handed out as it is, and an image of a format it cannot
// decode is refused.
func TestGrabFrameJPEGAndRefusal(t *testing.T) {
	eng, conn := testEngine(t)
	streams := pb.NewStreamServiceClient(conn)
	media := pb.NewMediaServiceClient(conn)

	const cam = "camera.grab.jpeg"
	const raw = "camera.grab.raw"
	if _, err := eng.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{
		{Id: cam, Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}}},
		{Id: raw, Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatRGB}}}},
	}})); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	img := grayJPEG(t)
	now := time.Now()
	w, err := streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{
		imageValue(cam, "image/jpeg", img, now),
		rawImage(raw, make([]byte, 3*4*4), now),
	}})
	if err != nil {
		t.Fatal(err)
	}
	image := pb.EntityComponent_EntityComponentImage
	// asked for as JPEG, a JPEG image that fits comes as it came
	r, err := media.GrabFrame(ctx, &pb.GrabFrameRequest{EntityId: cam, Component: &image})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.GetJpeg(), img) || !r.GetFrame().GetFrom().AsTime().Equal(w.GetFresh()[0].AsTime()) || r.GetFrame().GetComponent() != image {
		t.Fatalf("got frame %v, %d bytes", r.GetFrame(), len(r.GetJpeg()))
	}
	// asked for as planes, it is decoded: every frame comes as the format
	// asked for
	p, err := media.GrabFrame(ctx, &pb.GrabFrameRequest{EntityId: cam, Component: &image, Format: pb.PictureFormat_PictureFormatYCbCr420})
	if err != nil {
		t.Fatal(err)
	}
	if pw, ph, yc := int(p.GetWidth()), int(p.GetHeight()), p.GetYcbcr420(); pw != int(r.GetWidth()) || ph != int(r.GetHeight()) || p.GetJpeg() != nil ||
		len(yc.GetY()) != pw*ph || len(yc.GetCb()) != (pw+1)/2*((ph+1)/2) || len(yc.GetCr()) != len(yc.GetCb()) {
		t.Fatalf("planes of a JPEG image: %dx%d, %d+%d+%d bytes", pw, ph, len(yc.GetY()), len(yc.GetCb()), len(yc.GetCr()))
	}
	// and scaled down when it is wider than asked for
	half, err := media.GrabFrame(ctx, &pb.GrabFrameRequest{EntityId: cam, Component: &image, MaxWidth: proto.Uint32(r.GetWidth() - 1)})
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(half.GetJpeg())); err != nil || half.GetWidth() != r.GetWidth()/2 || cfg.Width != int(half.GetWidth()) || cfg.Height != int(half.GetHeight()) {
		t.Fatalf("scaled JPEG image: %dx%d (%v), says %dx%d", cfg.Width, cfg.Height, err, half.GetWidth(), half.GetHeight())
	}

	_, err = media.GrabFrame(ctx, &pb.GrabFrameRequest{EntityId: raw, Component: &image, WaitMs: proto.Uint32(2000)})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for a raw image, got %v", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("timed out instead of refusing")
	}
}

// A grabber that starts before the camera says what it writes (a camera
// and its detector starting together) decodes its frames once it has said
// so, rather than failing on the first.
func TestGrabFrameDeclaredLate(t *testing.T) {
	haltest.NeedVideoDecoder(t, "h264")
	aus, err := testvideo.Levels(320, 240, 14, 7)
	if err != nil {
		t.Fatal(err)
	}
	eng, conn := testEngine(t)
	streams := pb.NewStreamServiceClient(conn)
	media := pb.NewMediaServiceClient(conn)

	const cam = "camera.grab.late"
	push := func(e *pb.Entity) {
		t.Helper()
		if _, err := eng.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{e}})); err != nil {
			t.Fatal(err)
		}
	}
	push(&pb.Entity{Id: cam, Camera: &pb.CameraComponent{}})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got := make(chan error, 1)
	go func() {
		r, err := media.GrabFrame(ctx, &pb.GrabFrameRequest{EntityId: cam, WaitMs: proto.Uint32(15000)})
		if err == nil && r.GetWidth() != 320 {
			err = fmt.Errorf("%dx%d", r.GetWidth(), r.GetHeight())
		}
		got <- err
	}()
	time.Sleep(300 * time.Millisecond) // the grabber reads, nothing declared

	push(camera(cam, "avc1"))
	for _, au := range aus {
		if _, err := streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{
			videoFrame(cam, au.Data, au.Keyframe, time.Now()),
		}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := <-got; err != nil {
		t.Fatalf("declared after the read began: %v", err)
	}
}
