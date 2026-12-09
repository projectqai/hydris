package moxgo

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/engine"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	engineOnce sync.Once
	eng        *engine.WorldServer
	world      pb.WorldServiceClient
	streams    pb.StreamServiceClient
)

func startEngine(t *testing.T) {
	t.Helper()
	engineOnce.Do(func() {
		eng = engine.NewWorldServer()
		eng.InitNodeIdentity()
		if err := eng.LoadDefaults(builtin.DefaultWorld()); err != nil {
			panic(err)
		}
		srv := engine.NewBuiltinServer(engine.NewAPIMux(eng, nil, nil, nil))
		go func() { _ = srv.Serve(builtin.GetBuiltinListener()) }()
		conn, err := builtin.BuiltinClientConn("moxgo-test")
		if err != nil {
			panic(err)
		}
		world, streams = pb.NewWorldServiceClient(conn), pb.NewStreamServiceClient(conn)
	})
}

func push(t *testing.T, es ...*pb.Entity) {
	t.Helper()
	if _, err := eng.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: es})); err != nil {
		t.Fatal(err)
	}
}

func cfgOf(t *testing.T, m map[string]any) *pb.ConfigurationComponent {
	v, err := structpb.NewStruct(m)
	if err != nil {
		t.Fatal(err)
	}
	return &pb.ConfigurationComponent{Value: v}
}

func jpegCamera(id string) *pb.Entity {
	return &pb.Entity{
		Id:     id,
		Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{{Label: "snap", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolImage}}},
	}
}

// TestPipelinesEndToEnd runs the builtin against an engine and a fake moxgo
// server: two pipelines without a camera each take one of two cameras, read
// the JPEG frames written to them, and write detections back.
func TestPipelinesEndToEnd(t *testing.T) {
	startEngine(t)

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"inferenceTimeMs":4,"outputs":[{"name":"output0","detections":{"items":[
			{"label":"person","classId":0,"confidence":0.9,"x1":10,"y1":5,"x2":30,"y2":40},
			{"label":"car","classId":2,"confidence":0.1,"x1":0,"y1":0,"x2":5,"y2":5}]}}]}`))
	}))
	defer fake.Close()

	push(t, jpegCamera("e2e.cam.a"), jpegCamera("e2e.cam.b"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, slog.Default(), "") }()

	// wait for the service entity, then configure it and add two pipelines
	waitFor(t, 5*time.Second, func() bool {
		r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: serviceEntity})
		return err == nil && r.GetEntity().GetConfigurable() != nil
	})
	push(t, &pb.Entity{Id: serviceEntity, Config: cfgOf(t, map[string]any{"mode": "server", "url": fake.URL})})
	for _, id := range []string{"e2e.pipeline.1", "e2e.pipeline.2"} {
		push(t, &pb.Entity{
			Id:     id,
			Device: &pb.DeviceComponent{Parent: proto.String(serviceEntity), Class: proto.String(pipelineClass)},
			Config: cfgOf(t, map[string]any{"fps": 20}),
		})
	}

	img := testJPEG(t, 64, 48)
	for _, cam := range []string{"e2e.cam.a", "e2e.cam.b"} {
		// keep writing frames until a detection comes back: the pipeline
		// starts grabbing at some point after it claimed the camera
		written := map[time.Time]bool{}
		captured := time.Unix(1700000000, 0)
		var det *pb.Entity
		deadline := time.Now().Add(10 * time.Second)
		for det == nil {
			if time.Now().After(deadline) {
				t.Fatalf("%s: no detection entity", cam)
			}
			captured = captured.Add(time.Millisecond)
			w, err := streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{{
				Id: cam, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(captured)},
				Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}, Data: img},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			written[w.GetFresh()[0].AsTime()] = true
			time.Sleep(100 * time.Millisecond)
			if r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: cam + "~moxgo~0"}); err == nil && r.GetEntity().GetDetection() != nil {
				det = r.GetEntity()
			}
		}

		d := det.GetDetection()
		b := d.GetImageBbox()
		if d.GetDetectorEntityId() != cam || det.GetLabel() != "person" || d.GetConfidence() != 0.9 ||
			b.GetX() != 10 || b.GetY() != 5 || b.GetWidth() != 20 || b.GetHeight() != 35 ||
			b.GetFrameWidth() != 64 || b.GetFrameHeight() != 48 || det.GetLifetime().GetUntil() == nil {
			t.Fatalf("%s: detection entity %v", cam, det)
		}
		// the 0.1 car is below the default confidence
		if r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: cam + "~moxgo~1"}); err == nil && r.GetEntity().GetDetection() != nil {
			t.Fatalf("%s: unwanted detection %v", cam, r.GetEntity())
		}
		// it names the exact frame it was found in
		if f := d.GetFrame(); f.GetEntityId() != cam || f.GetComponent() != pb.EntityComponent_EntityComponentImage || !written[f.GetFrom().AsTime()] {
			t.Fatalf("%s: detection frame %v is none written", cam, f)
		}

	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
