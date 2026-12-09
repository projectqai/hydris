package detector

import (
	"fmt"
	"strings"

	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/pkg/media/webcodecs"
	pb "github.com/projectqai/proto/go"
)

// Stream is what a detector reads of a camera: the entity its frames are
// written to, and the component they are.
type Stream struct {
	Entity      string
	Component   pb.EntityComponent
	ContentType string // what the frames will most likely be
	Index       int    // the camera stream (CameraComponent.streams)
}

// PickStream finds what to analyze of a camera: the camera stream asked
// for, else its sub stream (`<cam>.sub`), else its main stream (the camera
// entity itself).
func PickStream(cam *pb.Entity, want *int) (Stream, error) {
	streams := cam.GetCamera().GetStreams()
	if cam.GetCamera() == nil {
		return Stream{}, fmt.Errorf("entity %q is not a camera", cam.GetId())
	}
	pick := func(i int) Stream {
		s := streams[i]
		out := Stream{Entity: goclient.CameraStreamEntity(cam.GetId(), s), Index: i}
		out.ContentType = contentTypeOf(s)
		if ct := webcodecs.ContentType(cam.GetVideo().GetCodec()); out.Entity == cam.GetId() && ct != "" {
			out.ContentType = ct
		}
		out.Component = pb.EntityComponent_EntityComponentVideoFrame
		if strings.HasPrefix(out.ContentType, "image/") {
			out.Component = pb.EntityComponent_EntityComponentImage
		}
		return out
	}
	if want != nil {
		if *want < 0 || *want >= len(streams) {
			return Stream{}, fmt.Errorf("camera %q has no stream %d", cam.GetId(), *want)
		}
		return pick(*want), nil
	}
	for i, s := range streams {
		if s.GetRole() == pb.MediaStreamRole_MediaStreamRoleSub {
			return pick(i), nil
		}
	}
	for i, s := range streams {
		if goclient.CameraStreamEntity(cam.GetId(), s) == cam.GetId() {
			return pick(i), nil
		}
	}
	return Stream{}, fmt.Errorf("camera %q has no main or sub stream", cam.GetId())
}

// contentTypeOf is what a camera stream's frames will most likely be, by
// its codec, else its protocol.
func contentTypeOf(s *pb.MediaStream) string {
	switch strings.ToUpper(s.GetCodec()) {
	case "MJPEG", "JPEG":
		return "image/jpeg"
	case "H265", "HEVC":
		return "video/H265"
	case "H264":
		return "video/H264"
	}
	switch s.GetProtocol() {
	case pb.MediaStreamProtocol_MediaStreamProtocolMjpeg, pb.MediaStreamProtocol_MediaStreamProtocolImage:
		return "image/jpeg"
	}
	return "video/H264"
}
