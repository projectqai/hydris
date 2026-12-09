package mediaserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/projectqai/hydris/pkg/media/testvideo"
	"github.com/projectqai/hydris/pkg/mediaserver"
	pb "github.com/projectqai/proto/go"
)

// A new live subscription starts with the frames the engine kept since the
// last keyframe: they must not go out before the client has the track, or
// it shows nothing until the next keyframe. Here there is no next one.
func TestSessionStartsWithKeptKeyframe(t *testing.T) {
	_, conn := testEngine(t)
	streams := pb.NewStreamServiceClient(conn)
	world := pb.NewWorldServiceClient(conn)
	aus, err := testvideo.Levels(64, 48, 3, 10)
	if err != nil {
		t.Fatal(err)
	}
	const cam = "camera.kept.test"
	ctx := context.Background()
	if _, err := world.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{camera(cam, "avc1")}}); err != nil {
		t.Fatal(err)
	}
	for _, au := range aus {
		if _, err := streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{
			videoFrame(cam, au.Data, au.Keyframe, time.Now()),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{
		API:  api,
		Open: func(*http.Request) (*mediaserver.Conn, error) { return mediaserver.GRPCConn(world, streams), nil },
	})
	defer srv.Close()
	c := dial(t, srv.URL, func(c *client) {
		c.send(map[string]string{"op": "subscribe", "sub": "k", "entity": cam, "mode": "live"})
	})
	c.waitFor("the kept frames", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.order["k"]) == 3
	})
}
