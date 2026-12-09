package simcam

import (
	"bytes"
	"context"
	"image/jpeg"
	"log/slog"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/engine"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

var (
	streamEngineOnce sync.Once
	streamTestEngine *engine.WorldServer
	streamClient     pb.StreamServiceClient
)

func streamEngine(t *testing.T) pb.StreamServiceClient {
	t.Helper()
	streamEngineOnce.Do(func() {
		streamTestEngine = engine.NewWorldServer()
		streamTestEngine.InitNodeIdentity()
		if err := streamTestEngine.LoadDefaults(builtin.DefaultWorld()); err != nil {
			panic(err)
		}
		srv := engine.NewBuiltinServer(engine.NewAPIMux(streamTestEngine, nil, nil, nil))
		go func() { _ = srv.Serve(builtin.GetBuiltinListener()) }()
		conn, err := builtin.BuiltinClientConn(controllerName)
		if err != nil {
			panic(err)
		}
		streamClient = pb.NewStreamServiceClient(conn)
	})
	return streamClient
}

// a running camera with someone reading its entity's stream writes frames
// that are whole JPEGs, and says so in its state
func TestCameraWritesStream(t *testing.T) {
	sb := streamEngine(t)
	// no imagery from the network: the ground is drawn procedurally
	oldTiles := globalTiles
	globalTiles = newTileCache(func(tileKey) *tile { return nil })
	defer func() { globalTiles = oldTiles }()

	entity := &pb.Entity{
		Id:     "simcam.stream.test",
		Geo:    &pb.GeoSpatialComponent{Latitude: 48.1, Longitude: 11.5},
		Device: &pb.DeviceComponent{Parent: proto.String("simcam.service"), Class: proto.String("camera")},
	}
	if _, err := streamTestEngine.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{entity}})); err != nil {
		t.Fatal(err)
	}

	started := time.Now() // what an earlier run (-count) wrote is older
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() { done <- runCamera(ctx, slog.Default(), entity, func() { close(ready) }) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("camera did not stop")
		}
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("camera ended: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("camera did not start")
	}

	scope := []*pb.StreamScope{{EntityId: entity.Id, Component: pb.EntityComponent_EntityComponentImage}}
	// nobody reads: the camera renders nothing and writes nothing, so the
	// first frame a reader gets (retained ones come first) is made after
	// it started reading
	time.Sleep(300 * time.Millisecond)
	opened := time.Now()

	readCtx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	stream, err := sb.OpenRead(readCtx, &pb.OpenStream{Read: scope})
	if err != nil {
		t.Fatal(err)
	}
	var frames []*pb.Entity
	for len(frames) < 3 {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatalf("after %d frames: %v", len(frames), err)
		}
		frames = append(frames, resp.GetValues().GetValues()...)
	}
	if first := frames[0].GetLifetime().GetFresh().AsTime(); first.After(started) && first.Before(opened) {
		t.Fatalf("a frame was written before anyone read, at %v (read from %v)", first, opened)
	}
	for i, f := range frames {
		img, err := jpeg.Decode(bytes.NewReader(f.GetImage().GetData()))
		if err != nil {
			t.Fatalf("frame %d is not a JPEG: %v", i, err)
		}
		if b := img.Bounds(); b.Dx() != streamWidth || b.Dy() != streamHeight {
			t.Errorf("frame %d is %dx%d, want %dx%d", i, b.Dx(), b.Dy(), streamWidth, streamHeight)
		}
		if f.GetImage().GetCodec().GetType() != imageFormat || f.GetLifetime().GetFresh() == nil {
			t.Errorf("frame %d is not described as a JPEG with its time: %v", i, f.GetImage().GetCodec().GetType())
		}
		if i > 0 && !f.GetLifetime().GetFresh().AsTime().After(frames[i-1].GetLifetime().GetFresh().AsTime()) {
			t.Errorf("frame %d: time does not advance", i)
		}
	}

	// the latest frame is kept, so a reader that comes later gets a picture
	// at once
	stop()
	lateCtx, lateStop := context.WithTimeout(ctx, 5*time.Second)
	defer lateStop()
	late, err := sb.OpenRead(lateCtx, &pb.OpenStream{Read: scope})
	if err != nil {
		t.Fatal(err)
	}
	var first []*pb.Entity
	for first == nil {
		resp, err := late.Recv() // after the session's opened response
		if err != nil {
			t.Fatalf("a later reader: %v", err)
		}
		first = resp.GetValues().GetValues()
	}
	if len(first) != 1 || first[0].GetLifetime().GetFresh().AsTime().Before(frames[len(frames)-1].GetLifetime().GetFresh().AsTime()) {
		t.Errorf("a later reader got %d frames first, want exactly the latest", len(first))
	}
	lateStop()

	resp, err := streamTestEngine.GetEntity(context.Background(), connect.NewRequest(&pb.GetEntityRequest{Id: entity.Id}))
	if err != nil {
		t.Fatal(err)
	}
	if u := resp.Msg.Entity.GetCamera().GetStreams()[0].GetUrl(); u != "" {
		t.Errorf("the camera stream has a source %q: its frames are written to the entity alone", u)
	}
}

// a slow writer never holds up the emitter: the newest frame wins
func TestStreamEmitterNeverBlocks(t *testing.T) {
	cam := &camera{id: "x", logger: slog.Default()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := cam.newStreamEmitter(ctx, blockedStream{})
	start := time.Now()
	for range 1000 {
		e.emit([]byte("frame"), time.Now(), nil)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("1000 frames took %v with a writer that never returns", d)
	}
}

// blockedStream is a stream service whose sessions never open.
type blockedStream struct{ pb.StreamServiceClient }

func (blockedStream) Open(ctx context.Context, _ ...grpc.CallOption) (pb.StreamService_OpenClient, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
