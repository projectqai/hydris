package detector

import (
	"testing"

	pb "github.com/projectqai/proto/go"
)

func TestFilter(t *testing.T) {
	cfg := Config{MinConfidence: 0.4, Labels: map[string]bool{"person": true, "car": true}}
	res := cfg.Filter(100, 50, []Detection{
		{Label: "car", Confidence: 0.5, X1: -5, Y1: 10.2, X2: 20.5, Y2: 70},
		{Label: "Person", Confidence: 0.9, X1: 10, Y1: 10, X2: 20, Y2: 20},
		{Label: "person", Confidence: 0.3, X1: 10, Y1: 10, X2: 20, Y2: 20}, // too unsure
		{Label: "dog", Confidence: 0.9, X1: 10, Y1: 10, X2: 20, Y2: 20},    // not wanted
		{Label: "car", Confidence: 0.9, X1: 120, Y1: 10, X2: 130, Y2: 20},  // off frame
	})
	want := []Box{
		{Label: "Person", Confidence: 0.9, X: 10, Y: 10, Width: 10, Height: 10, FrameWidth: 100, FrameHeight: 50},
		{Label: "car", Confidence: 0.5, X: 0, Y: 10, Width: 21, Height: 40, FrameWidth: 100, FrameHeight: 50},
	}
	if len(res) != len(want) {
		t.Fatalf("got %+v", res)
	}
	for i := range want {
		if res[i] != want[i] {
			t.Errorf("box %d: got %+v want %+v", i, res[i], want[i])
		}
	}
}

func TestPickStream(t *testing.T) {
	cam := &pb.Entity{
		Id: "cam",
		Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{
			{Role: pb.MediaStreamRole_MediaStreamRoleMain, Protocol: pb.MediaStreamProtocol_MediaStreamProtocolRtsp},
			{Role: pb.MediaStreamRole_MediaStreamRoleSub, Codec: "H264"},
			{Role: pb.MediaStreamRole_MediaStreamRoleSnapshot, Protocol: pb.MediaStreamProtocol_MediaStreamProtocolImage},
		}},
	}
	if s, err := PickStream(cam, nil); err != nil || s.Entity != "cam.sub" || s.Index != 1 || s.Component != pb.EntityComponent_EntityComponentVideoFrame {
		t.Fatalf("default: %+v %v", s, err)
	}
	two := 2
	if s, err := PickStream(cam, &two); err != nil || s.Entity != "cam.snapshot" || s.ContentType != "image/jpeg" || s.Component != pb.EntityComponent_EntityComponentImage {
		t.Fatalf("explicit: %+v %v", s, err)
	}
	five := 5
	if _, err := PickStream(cam, &five); err == nil {
		t.Fatal("want error for a stream the camera does not have")
	}
	cam.Camera.Streams[1].Role = pb.MediaStreamRole_MediaStreamRoleMain
	cam.Video = &pb.VideoComponent{Codec: "hvc1"}
	if s, err := PickStream(cam, nil); err != nil || s.Entity != "cam" || s.Index != 0 || s.ContentType != "video/H265" {
		t.Fatalf("main: %+v %v", s, err)
	}
	if _, err := PickStream(&pb.Entity{Id: "x"}, nil); err == nil {
		t.Fatal("want error for non-camera")
	}
}
