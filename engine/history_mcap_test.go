package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/engine/history"
	"github.com/projectqai/hydris/pkg/media/testvideo"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// An export carries each cited frame's detections as a Foxglove
// ImageAnnotations right after the frame, with the frame's timestamp (its
// fresh), its boxes scaled from the image the detector saw to the stream's
// size; other frames get none.
func TestExportDetectionsAsAnnotations(t *testing.T) {
	w := NewWorldServer()
	w.nodeID = "annnode"
	startTestRecorder(t, w, history.Options{KeyframeInterval: 50 * time.Millisecond})
	ctx := context.Background()
	push := func(es ...*pb.Entity) {
		t.Helper()
		if _, err := w.Push(ctx, connect.NewRequest(&pb.EntityChangeRequest{Changes: es})); err != nil {
			t.Fatal(err)
		}
	}
	push(&pb.Entity{Id: "cam2", Video: &pb.VideoComponent{Codec: "avc1"}})
	aus, err := testvideo.Levels(64, 48, 6, 5)
	if err != nil {
		t.Fatal(err)
	}
	type written struct {
		now, captured time.Time
	}
	var frames []written
	for _, au := range aus {
		captured := time.Now().Add(-40 * time.Millisecond).Truncate(time.Microsecond)
		_, err := w.Write(ctx, connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{{
			Id: "cam2", Lifetime: &pb.Lifetime{Fresh: timestamppb.New(captured)},
			VideoFrame: &pb.VideoFrameComponent{Body: au.Data, Keyframe: proto.Bool(au.Keyframe)},
		}}}))
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, written{time.Now(), captured})
		time.Sleep(time.Millisecond)
	}
	ref := func(i int) *pb.Reference {
		return &pb.Reference{EntityId: "cam2", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(frames[i].captured)}
	}
	// frame 1: one person in a 32×24 image (half the stream)
	push(&pb.Entity{Id: "det2~0", Label: proto.String("person"), Detection: &pb.DetectionComponent{
		DetectorEntityId: proto.String("det2"), Frame: ref(1), Confidence: proto.Float32(0.87),
		ImageBbox: &pb.ImageBoundingBox{X: 4, Y: 2, Width: 10, Height: 8, FrameWidth: 32, FrameHeight: 24},
	}})
	time.Sleep(100 * time.Millisecond)

	rec := httptest.NewRecorder()
	handleHistoryExport(w).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, historyExportPath+"?foxglove=1", nil))

	rd, err := mcap.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	it, err := rd.Messages(mcap.UsingIndex(false))
	if err != nil {
		t.Fatal(err)
	}
	var desc protoreflect.MessageDescriptor
	type ann struct {
		logT   uint64
		points int
		corner [2]float64
		label  string
		ts     time.Time
	}
	var anns []ann
	var lastFrame uint64
	for {
		sc, ch, m, err := it.NextInto(nil)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch ch.Topic {
		case history.RawTopic("cam2", "video_frame"):
			lastFrame = m.LogTime
		case history.RawTopic("cam2", "video_frame") + history.AnnotationsSuffix:
			if sc.Name != "foxglove.ImageAnnotations" || m.LogTime != lastFrame {
				t.Fatalf("annotation %s at %d, after frame %d", sc.Name, m.LogTime, lastFrame)
			}
			if desc == nil {
				var set descriptorpb.FileDescriptorSet
				if err := proto.Unmarshal(sc.Data, &set); err != nil {
					t.Fatal(err)
				}
				files, err := protodesc.NewFiles(&set)
				if err != nil {
					t.Fatal(err)
				}
				d, err := files.FindDescriptorByName("foxglove.ImageAnnotations")
				if err != nil {
					t.Fatal(err)
				}
				desc = d.(protoreflect.MessageDescriptor)
			}
			msg := dynamicpb.NewMessage(desc)
			if err := proto.Unmarshal(m.Data, msg); err != nil {
				t.Fatal(err)
			}
			j, _ := protojson.Marshal(msg)
			var v struct {
				Timestamp time.Time `json:"timestamp"`
				Points    []struct {
					Type   string `json:"type"`
					Points []struct{ X, Y float64 }
				} `json:"points"`
				Texts []struct{ Text string } `json:"texts"`
			}
			if err := json.Unmarshal(j, &v); err != nil {
				t.Fatal(err)
			}
			a := ann{logT: m.LogTime, ts: v.Timestamp}
			if len(v.Points) > 0 {
				a.points = len(v.Points[0].Points)
				a.corner = [2]float64{v.Points[0].Points[0].X, v.Points[0].Points[0].Y}
				if v.Points[0].Type != "LINE_LOOP" {
					t.Fatalf("box type %s", v.Points[0].Type)
				}
			}
			if len(v.Texts) > 0 {
				a.label = v.Texts[0].Text
			}
			anns = append(anns, a)
		}
	}
	if len(anns) != 1 {
		t.Fatalf("annotations %+v, want one (frame 1)", anns)
	}
	if a := anns[0]; a.logT != lastFrameOf1(t, frames[1].now, a.logT) || !a.ts.Equal(frames[1].captured) || a.points != 4 ||
		a.corner != [2]float64{8, 4} || a.label != "person 87%" {
		t.Fatalf("frame 1: %+v (frame captured %v)", a, frames[1].captured)
	}
}

// lastFrameOf1 checks that an annotation's log time (the frame's accepted
// time) is no later than when the test saw the write return.
func lastFrameOf1(t *testing.T, returned time.Time, logT uint64) uint64 {
	t.Helper()
	if logT > uint64(returned.UnixNano()) { //nolint:gosec // test
		t.Fatalf("annotation at %d, after the write returned at %v", logT, returned)
	}
	return logT
}
