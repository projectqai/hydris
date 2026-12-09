package camera

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/engine"
	"github.com/projectqai/hydris/pkg/media/annexb"
	"github.com/projectqai/hydris/pkg/media/testvideo"
	"github.com/projectqai/hydris/pkg/media/webcodecs"
	"github.com/projectqai/hydris/pkg/mediaserver"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	engineOnce sync.Once
	testEngine *engine.WorldServer
	testWorld  pb.WorldServiceClient
	testStream pb.StreamServiceClient
)

func setup(t *testing.T) {
	t.Helper()
	engineOnce.Do(func() {
		testEngine = engine.NewWorldServer()
		testEngine.InitNodeIdentity()
		if err := testEngine.LoadDefaults(builtin.DefaultWorld()); err != nil {
			panic(err)
		}
		srv := engine.NewBuiltinServer(engine.NewAPIMux(testEngine, nil, nil, nil))
		go func() { _ = srv.Serve(builtin.GetBuiltinListener()) }()
		conn, err := builtin.BuiltinClientConn("camera-test")
		if err != nil {
			panic(err)
		}
		testWorld = pb.NewWorldServiceClient(conn)
		testStream = pb.NewStreamServiceClient(conn)
	})
}

func push(t *testing.T, e *pb.Entity) {
	t.Helper()
	if _, err := testEngine.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{e}})); err != nil {
		t.Fatal(err)
	}
}

func startDriver(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d := &Driver{World: testWorld, Streams: testStream, Logger: slog.Default()}
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func eventually(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func entity(t *testing.T, id string) *pb.Entity {
	resp, err := testWorld.GetEntity(context.Background(), &pb.GetEntityRequest{Id: id})
	if err != nil {
		return nil
	}
	return resp.Entity
}

// read opens a read session on a component of an entity.
func read(t *testing.T, ctx context.Context, id string, c pb.EntityComponent) pb.StreamService_OpenReadClient {
	t.Helper()
	r, err := testStream.OpenRead(ctx, &pb.OpenStream{Read: []*pb.StreamScope{{EntityId: id, Component: c}}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// an MJPEG camera that counts who is connected
func mjpegCamera(t *testing.T) (*httptest.Server, *atomic.Int32) {
	img := image.NewGray(image.Rect(0, 0, 32, 16))
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, img, nil); err != nil {
		t.Fatal(err)
	}
	var open atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open.Add(1)
		defer open.Add(-1)
		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
		for r.Context().Err() == nil {
			_, err := fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", jb.Len())
			if err == nil {
				_, err = w.Write(append(jb.Bytes(), "\r\n"...))
			}
			if err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &open
}

// The driver writes each camera stream it can pull to the camera or the
// child entity of its role, pulls a source only while it is read, and
// writes its frames as they come.
func TestDriverWritesCameraStreams(t *testing.T) {
	setup(t)
	cam, open := mjpegCamera(t)
	const id = "camera.test.test"
	push(t, &pb.Entity{
		Id: id,
		Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{
			{Label: "main", Url: cam.URL + "/video", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg},
			{Label: "small", Url: cam.URL + "/other", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg, Role: pb.MediaStreamRole_MediaStreamRoleSub},
			{Label: "embed", Url: "https://example.com", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolIframe},
		}},
	})
	startDriver(t)

	eventually(t, "the sub stream's entity", 10*time.Second, func() bool {
		return entity(t, id+".sub").GetDevice().GetParent() == id
	})
	if e := entity(t, id+".embed"); e != nil {
		t.Errorf("an entity for a stream that cannot be pulled: %v", e)
	}

	time.Sleep(300 * time.Millisecond)
	if open.Load() != 0 {
		t.Fatal("the camera was pulled before anyone read it")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	r := read(t, ctx, id, pb.EntityComponent_EntityComponentImage)
	var n int
	for n < 3 {
		resp, err := r.Recv()
		if err != nil {
			t.Fatalf("after %d frames: %v", n, err)
		}
		for _, v := range resp.GetValues().GetValues() {
			img := v.GetImage()
			if _, err := jpeg.Decode(bytes.NewReader(img.GetData())); err != nil || img.GetCodec().GetType() != "image/jpeg" || v.GetLifetime().GetFresh() == nil {
				t.Fatalf("value %d is not a JPEG with its time: %v", n, err)
			}
			n++
		}
	}
	if open.Load() != 1 {
		t.Errorf("%d sources pulled, want only the main one", open.Load())
	}
	cancel()
	eventually(t, "the camera to be let go after its reader left", 20*time.Second, func() bool { return open.Load() == 0 })
}

// What one node publishes reaches another over the media server's RTSP
// server, as a federated camera would: H264 frames are served as they are,
// pulled by the driver, and written again.
func TestDriverPullsRTSPFromMediaServer(t *testing.T) {
	setup(t)
	const up, down = "camera.rtsp.up", "camera.rtsp.down"
	push(t, &pb.Entity{Id: up, Video: &pb.VideoComponent{Codec: "avc1"}})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rtsp := mediaserver.NewRTSPServer(mediaserver.GRPCConn(testWorld, testStream), nil)
	if err := rtsp.Start(ln); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rtsp.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		sps := []byte{0x67, 0x42, 0xc0, 0x1f, 0xda}
		pps := []byte{0x68, 0xce, 0x3c, 0x80}
		idr := []byte{0x65, 0x88, 0x84, 0x00, 0x33}
		pf := []byte{0x41, 0x9a, 0x02, 0x04}
		au := func(nalus ...[]byte) []byte {
			var b []byte
			for _, n := range nalus {
				b = append(append(b, 0, 0, 0, 1), n...)
			}
			return b
		}
		for i := 0; ctx.Err() == nil; i++ {
			key := i%10 == 0
			body := au(pf)
			if key {
				body = au(sps, pps, idr)
			}
			_, _ = testStream.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{{
				Id: up, Lifetime: &pb.Lifetime{Fresh: timestamppb.Now()},
				VideoFrame: &pb.VideoFrameComponent{Body: body, Keyframe: proto.Bool(key)},
			}}})
			time.Sleep(33 * time.Millisecond)
		}
	}()

	push(t, &pb.Entity{Id: down, Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{{
		Url:      fmt.Sprintf("rtsp://%s/media/rtsp/%s?component=video_frame", ln.Addr(), up),
		Protocol: pb.MediaStreamProtocol_MediaStreamProtocolRtsp,
		// declared, but not what the stream says: never copied
		Width: proto.Int32(1920), Height: proto.Int32(1080),
	}}}})
	startDriver(t)
	eventually(t, "the downstream declaration", 10*time.Second, func() bool {
		return webcodecs.ContentType(entity(t, down).GetVideo().GetCodec()) == webcodecs.ContentTypeH264
	})

	rctx, rcancel := context.WithTimeout(ctx, 20*time.Second)
	defer rcancel()
	r := read(t, rctx, down, pb.EntityComponent_EntityComponentVideoFrame)
	var keys, frames int
	for frames < 15 {
		resp, err := r.Recv()
		if err != nil {
			t.Fatalf("after %d frames: %v", frames, err)
		}
		for _, v := range resp.GetValues().GetValues() {
			f := v.GetVideoFrame()
			if f == nil {
				continue
			}
			if f.GetKeyframe() {
				keys++
				if !bytes.Contains(f.GetBody(), sps()) {
					t.Error("a keyframe without its parameter sets")
				}
			}
			frames++
		}
	}
	if keys == 0 {
		t.Error("no keyframe in 15 frames")
	}
	// the SPS is too short to say a size: none is known, none is written
	if v := entity(t, down).GetVideo(); v.Width != nil || v.Height != nil {
		t.Errorf("a size the stream does not say: %v", v)
	}
}

// h264Camera serves bare H264 over HTTP, in a loop: the frames of *at.
func h264Camera(t *testing.T, at *atomic.Pointer[[]testvideo.AccessUnit]) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; r.Context().Err() == nil; i++ {
			aus := *at.Load()
			if _, err := w.Write(aus[i%len(aus)].Data); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// VideoComponent width and height are what the stream's SPS says, cropping
// applied, not what the camera stream declares: unset until the stream was
// read, then the size found, and written again when it changes, before the
// first frame of the new size.
func TestDriverWritesVideoSizeFromStream(t *testing.T) {
	setup(t)
	big, err := testvideo.Levels(100, 74, 20, 5) // cropped: not whole macroblocks
	if err != nil {
		t.Fatal(err)
	}
	small, err := testvideo.Levels(64, 48, 20, 5)
	if err != nil {
		t.Fatal(err)
	}
	var at atomic.Pointer[[]testvideo.AccessUnit]
	at.Store(&big)
	cam := h264Camera(t, &at)

	// its own entity each run: the engine, and what it retains, is shared
	id := fmt.Sprintf("camera.test.size.%d", time.Now().UnixNano())
	push(t, &pb.Entity{Id: id, Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{{
		Url: cam.URL + "/video.h264", Codec: "H264",
		Width: proto.Int32(1920), Height: proto.Int32(1080), // wrong
	}}}})
	startDriver(t)
	eventually(t, "the declaration", 10*time.Second, func() bool {
		return webcodecs.ContentType(entity(t, id).GetVideo().GetCodec()) == webcodecs.ContentTypeH264
	})
	if v := entity(t, id).GetVideo(); v.Width != nil || v.Height != nil {
		t.Fatalf("a size before the stream was read: %v", v)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := testStream.OpenRead(ctx, &pb.OpenStream{Read: []*pb.StreamScope{
		{EntityId: id, Component: pb.EntityComponent_EntityComponentVideo},
		{EntityId: id, Component: pb.EntityComponent_EntityComponentVideoFrame},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// every keyframe comes after a VideoComponent of the size its SPS says
	var w, h uint32
	keys := map[[2]uint32]int{}
	for keys[[2]uint32{64, 48}] < 2 {
		resp, err := r.Recv()
		if err != nil {
			t.Fatalf("after keyframes %v: %v", keys, err)
		}
		for _, v := range resp.GetValues().GetValues() {
			if vc := v.GetVideo(); vc != nil {
				w, h = vc.GetWidth(), vc.GetHeight()
			}
			f := v.GetVideoFrame()
			if f == nil || !f.GetKeyframe() {
				continue
			}
			var p annexb.Params
			_, _, _ = p.Prepare(annexb.Split(f.GetBody()))
			if uint32(p.Width) != w || uint32(p.Height) != h {
				t.Fatalf("a %dx%d keyframe after VideoComponent %dx%d", p.Width, p.Height, w, h)
			}
			size := [2]uint32{w, h}
			keys[size]++
			if size == [2]uint32{100, 74} && keys[size] == 2 {
				at.Store(&small) // the camera changes its resolution
			}
		}
	}
	if v := entity(t, id).GetVideo(); v.GetWidth() != 64 || v.GetHeight() != 48 || !strings.HasPrefix(v.GetCodec(), "avc1.") {
		t.Errorf("the entity's video: %v", v)
	}
}

func sps() []byte { return []byte{0x67, 0x42, 0xc0, 0x1f, 0xda} }

// A stream the camera says is H265 is declared as such, so that a viewer is
// refused at once instead of waiting for frames; and a stream that turns out
// unplayable while pulling says why in its DeviceComponent.
func TestDriverReportsUnplayableStreams(t *testing.T) {
	setup(t)
	const id = "camera.unplayable"
	push(t, &pb.Entity{Id: id, Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{{
		Url:      "rtsp://127.0.0.1:1/h264Preview_01_main",
		Protocol: pb.MediaStreamProtocol_MediaStreamProtocolRtsp,
		Codec:    "H265",
	}}}})
	startDriver(t)
	eventually(t, "the H265 declaration", 10*time.Second, func() bool {
		return entity(t, id).GetVideo().GetCodec() == webcodecs.H265
	})

	d := &Driver{World: testWorld, Streams: testStream, Logger: slog.Default()}
	d.setState(context.Background(), id, id, fmt.Errorf("unsupported camera stream: only [H265]"))
	dev := entity(t, id).GetDevice()
	if dev.GetState() != pb.DeviceState_DeviceStateFailed || dev.GetError() != "unsupported camera stream: only [H265]" {
		t.Fatalf("got %v", dev)
	}
}

// A delta frame says it is not a keyframe: one that does not say is taken
// for one a reader of the recording can start at.
func TestSampleSaysKeyframe(t *testing.T) {
	epoch := time.Unix(1000, 0)
	key := Sample("cam", Frame{ContentType: ContentTypeH264, Keyframe: true, Captured: epoch})
	delta := Sample("cam", Frame{ContentType: ContentTypeH264, Captured: epoch.Add(40 * time.Millisecond)})
	if k := key.GetVideoFrame().Keyframe; k == nil || !*k {
		t.Fatalf("keyframe: %v", k)
	}
	if k := delta.GetVideoFrame().Keyframe; k == nil || *k {
		t.Fatalf("delta frame: %v, want an explicit false", k)
	}
	if !delta.GetLifetime().GetFresh().AsTime().Equal(epoch.Add(40 * time.Millisecond)) {
		t.Fatal("the sample's time is not its capture time")
	}
}

// A camera owned by another node is that node's to pull: its frames come
// through federation, the driver leaves its sources alone.
func TestDriverLeavesRemoteCameras(t *testing.T) {
	setup(t)
	cam, open := mjpegCamera(t)
	const id = "camera.test.remote"
	fed, err := builtin.BuiltinClientConn("federation") // only federation writes another node's entities
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fed.Close() }()
	if _, err := pb.NewWorldServiceClient(fed).Push(context.Background(), &pb.EntityChangeRequest{Changes: []*pb.Entity{{
		Id:         id,
		Controller: &pb.Controller{Node: proto.String("some-other-node")},
		Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{
			{Label: "main", Url: cam.URL + "/video", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg},
		}},
	}}}); err != nil {
		t.Fatal(err)
	}
	startDriver(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = read(t, ctx, id, pb.EntityComponent_EntityComponentImage)
	eventually(t, "the reader to be listed", 10*time.Second, func() bool {
		return len(entity(t, id).GetStream().GetStreams()) > 0
	})
	time.Sleep(500 * time.Millisecond)
	if open.Load() != 0 {
		t.Fatal("the driver pulled a camera of another node")
	}
}

// The child stream entities of a routed camera are routed as the camera is.
func TestChildStreamsCopyRouting(t *testing.T) {
	setup(t)
	cam, _ := mjpegCamera(t)
	const id = "camera.test.routed"
	push(t, &pb.Entity{
		Id:      id,
		Routing: &pb.Routing{Channels: []*pb.Channel{{Name: "ops"}}},
		Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{
			{Label: "main", Url: cam.URL + "/video", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg},
			{Label: "small", Url: cam.URL + "/other", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg, Role: pb.MediaStreamRole_MediaStreamRoleSub},
		}},
	})
	startDriver(t)
	eventually(t, "the sub stream routed as the camera", 10*time.Second, func() bool {
		cs := entity(t, id+".sub").GetRouting().GetChannels()
		return len(cs) == 1 && cs[0].GetName() == "ops"
	})
}

// A camera removed and pushed again has its stream entities declared
// again, also those removed while it was gone.
func TestCameraBackDeclaresStreamsAgain(t *testing.T) {
	setup(t)
	cam, _ := mjpegCamera(t)
	const id = "camera.test.back"
	camera := &pb.Entity{
		Id: id,
		Camera: &pb.CameraComponent{Streams: []*pb.MediaStream{
			{Label: "main", Url: cam.URL + "/video", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg},
			{Label: "small", Url: cam.URL + "/other", Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg, Role: pb.MediaStreamRole_MediaStreamRoleSub},
		}},
	}
	push(t, camera)
	startDriver(t)
	eventually(t, "the sub stream declared", 10*time.Second, func() bool {
		return entity(t, id+".sub").GetDevice().GetParent() == id
	})
	expire := func(id string) {
		t.Helper()
		if _, err := testEngine.ExpireEntity(context.Background(), connect.NewRequest(&pb.ExpireEntityRequest{Id: id})); err != nil {
			t.Fatal(err)
		}
	}
	expire(id)
	eventually(t, "the camera gone", 10*time.Second, func() bool { return entity(t, id) == nil })
	expire(id + ".sub")
	eventually(t, "the sub stream gone", 10*time.Second, func() bool { return entity(t, id+".sub") == nil })
	time.Sleep(200 * time.Millisecond) // the driver sees the camera gone
	push(t, camera)
	eventually(t, "the sub stream declared again", 10*time.Second, func() bool {
		return entity(t, id+".sub").GetDevice().GetParent() == id
	})
}
