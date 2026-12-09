package mediaserver_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/hal/haltest"
	"github.com/projectqai/hydris/pkg/media/testvideo"
	"github.com/projectqai/hydris/pkg/mediaserver"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeHistory is a recording of one camera's video: 60 frames 50ms apart,
// a keyframe every 10, and a detector that analyzed every 4th frame and
// found one box whose x is the frame's number.
type fakeHistory struct {
	t0     time.Time
	frames []*pb.RecordedSample

	mu        sync.Mutex
	timelines []pb.HistoryTimeline // of every read, in turn
}

const replayCam = "camera.replay.test"

func newFakeHistory(t *testing.T) *fakeHistory {
	aus, err := testvideo.Levels(64, 48, 60, 10)
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHistory{t0: time.Unix(1700000000, 0)}
	for i, au := range aus {
		rec := &pb.RecordedSample{Event: &pb.EntityChangeEvent{Now: timestamppb.New(h.at(i).Add(replayLag)), Entity: &pb.Entity{
			Id:         replayCam,
			Lifetime:   &pb.Lifetime{Fresh: timestamppb.New(h.at(i))},
			Video:      &pb.VideoComponent{Codec: "avc1"},
			VideoFrame: &pb.VideoFrameComponent{Body: au.Data, Keyframe: proto.Bool(au.Keyframe)},
		}}}
		if i%4 == 0 {
			rec.Citing = []*pb.Entity{{Id: "det~0", Detection: &pb.DetectionComponent{
				Frame:     &pb.Reference{EntityId: replayCam, Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(h.at(i))},
				ImageBbox: &pb.ImageBoundingBox{X: uint32(2 * (i % 26)), Y: 20, Width: 4, Height: 20, FrameWidth: 64, FrameHeight: 48}, //nolint:gosec // small
			}}}
		}
		h.frames = append(h.frames, rec)
	}
	return h
}

func (h *fakeHistory) at(i int) time.Time { return h.t0.Add(time.Duration(i) * 50 * time.Millisecond) }

// replayLag is how much later than it was captured the fake node accepted
// each frame: four frames
const replayLag = 200 * time.Millisecond

// timeOf is a recorded frame's time on a timeline
func timeOf(f *pb.RecordedSample, tl pb.HistoryTimeline) time.Time {
	if tl == pb.HistoryTimeline_HistoryTimelineAccepted {
		return f.GetEvent().GetNow().AsTime()
	}
	return f.GetEvent().GetEntity().GetLifetime().GetFresh().AsTime()
}

func (h *fakeHistory) conn() *mediaserver.HistoryConn {
	return &mediaserver.HistoryConn{
		Read: func(_ context.Context, _ string, _ pb.EntityComponent, from time.Time, keyframe bool, tl pb.HistoryTimeline) (func() ([]*pb.RecordedSample, error), error) {
			h.mu.Lock()
			h.timelines = append(h.timelines, tl)
			h.mu.Unlock()
			start := len(h.frames)
			for i, f := range h.frames {
				if !timeOf(f, tl).Before(from) {
					start = i
					break
				}
			}
			if keyframe {
				// the last keyframe at or before from, also past the end
				if start == len(h.frames) || timeOf(h.frames[start], tl).After(from) {
					start--
				}
				for start > 0 && !h.frames[start].GetEvent().GetEntity().GetVideoFrame().GetKeyframe() {
					start--
				}
				start = max(start, 0)
			}
			rest := h.frames[start:]
			return func() ([]*pb.RecordedSample, error) {
				if len(rest) == 0 {
					return nil, io.EOF
				}
				n := min(8, len(rest))
				out := rest[:n]
				rest = rest[n:]
				return out, nil
			}, nil
		},
	}
}

// A replay plays the recording from an instant, each frame with the
// detections of its frame drawn in, also of a camera that no longer exists.
// A seek that pauses ends on the picture at the instant, with its
// detections. RTP time only grows, whatever the replay jumps to.
func TestSessionReplay(t *testing.T) {
	haltest.NeedVideoDecoder(t, "h264", "no H264 decoder on this node: replays play as recorded")
	mediaserver.WithSoftwareEncoders(t)
	h := newFakeHistory(t)
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: h.conn(),
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()

	// from frame 12, four times as fast: from the keyframe at 10
	c := dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "r", "entity": replayCam, "component": "video_frame", "at": h.at(12).UnixMilli(), "rate": 4})
	})
	c.waitFor("the replay to play with detections drawn in", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		n := 0
		for _, p := range c.pics["r"] {
			if p.box >= 0 {
				n++
			}
		}
		return c.st["r"] == "playing" && c.mode["r"] == "synced" && n >= 12
	})
	c.mu.Lock()
	pics := c.pics["r"]
	c.mu.Unlock()
	// each picture with the boxes of the analyzed frame at or before it (a
	// replay knows no later ones yet); frames read before the first
	// analyzed one have none
	for i, p := range pics {
		if p.box < 0 {
			continue
		}
		if d := ((p.frame-p.box/2)%26 + 26) % 26; d > 3 {
			t.Fatalf("picture %d, frame %d, has the boxes of frame %d: %+v", i, p.frame, p.box/2, pics)
		}
	}

	// seek back to frame 25 and hold: the picture shown is frame 25's,
	// with frame 24's boxes
	c.sendAny(map[string]any{"op": "seek", "sub": "r", "at": h.at(25).UnixMilli(), "paused": true})
	c.waitFor("the paused picture with its detections", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		p := c.pics["r"]
		return len(p) > 0 && p[len(p)-1].frame == 25 && p[len(p)-1].box == 48
	})
	// it is sent again a few times (see holdStill), then only now and then
	time.Sleep(1500 * time.Millisecond)
	c.mu.Lock()
	n := len(c.order["r"])
	c.mu.Unlock()
	time.Sleep(2 * time.Second)
	c.mu.Lock()
	order := append([]uint32(nil), c.order["r"]...)
	c.mu.Unlock()
	if more := len(order) - n; more > 3 {
		t.Errorf("paused, yet %d more frames came in 2s", more)
	}
	for i := 1; i < len(order); i++ {
		if int32(order[i]-order[i-1]) <= 0 { //nolint:gosec // RTP time comparison
			t.Fatalf("RTP time went back at frame %d: %d after %d", i, order[i], order[i-1])
		}
	}
}

// A replay shows the recording on the timeline asked: synced, the frame
// captured at the instant; unsynchronized, the frame this node had then,
// captured replayLag (four frames) earlier. Seeking to the other timeline,
// even in place, shows the other picture, and back.
func TestSessionReplayTimeline(t *testing.T) {
	haltest.NeedVideoDecoder(t, "h264", "no H264 decoder on this node: replays play as recorded")
	h := newFakeHistory(t)
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: h.conn(),
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()

	at := h.at(20).UnixMilli() // frames read back modulo 26: these do not wrap
	last := -1
	defer func() {
		c0.mu.Lock()
		var fs []int
		for _, p := range c0.pics["r"] {
			fs = append(fs, p.frame)
		}
		c0.mu.Unlock()
		t.Logf("last picture shown: frame %d; all: %v", last, fs)
	}()
	shows := func(what string, frame int) {
		t.Helper()
		c := c0
		c.waitFor(what, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			p := c.pics["r"]
			if len(p) > 0 {
				last = p[len(p)-1].frame
			}
			return len(p) > 0 && p[len(p)-1].frame == frame
		})
	}
	c0 = dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "r", "entity": replayCam, "component": "video_frame", "at": at, "paused": true, "timeline": "accepted"})
	})
	shows("unsynchronized: the frame accepted at the instant", 16)
	c0.sendAny(map[string]any{"op": "seek", "sub": "r", "at": at, "paused": true, "timeline": "fresh"})
	shows("synced: the frame captured at the instant", 20)
	c0.sendAny(map[string]any{"op": "seek", "sub": "r", "at": at, "paused": true, "timeline": "accepted"})
	shows("unsynchronized again", 16)

	h.mu.Lock()
	defer h.mu.Unlock()
	saw := map[pb.HistoryTimeline]bool{}
	for _, tl := range h.timelines {
		saw[tl] = true
	}
	if !saw[pb.HistoryTimeline_HistoryTimelineAccepted] || !saw[pb.HistoryTimeline_HistoryTimelineFresh] {
		t.Errorf("history read on %v, want both timelines", h.timelines)
	}
}

var c0 *client

// A replay that starts paused sends its picture once: it must not go out
// before the browser has the track, or the browser never shows it.
func TestSessionReplayStartsPaused(t *testing.T) {
	h := newFakeHistory(t)
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: h.conn(),
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()

	c := dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "p", "entity": replayCam, "component": "video_frame", "at": h.at(25).UnixMilli(), "paused": true})
		// between 25 and 26: 25 is the picture then, 26 not yet captured
		c.sendAny(map[string]any{"op": "subscribe", "sub": "q", "entity": replayCam, "component": "video_frame", "at": h.at(25).UnixMilli() + 40, "paused": true})
	})
	c.waitFor("the paused pictures to arrive", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.order["p"]) > 0 && len(c.order["q"]) > 0
	})
	// the picture at 25 alone, decoded from the keyframe at 20 but encoded
	// on its own, then again a few times (see holdStill)
	time.Sleep(2 * time.Second)
	c.mu.Lock()
	byQ := map[string][]seenPic{"p": c.pics["p"], "q": c.pics["q"]}
	c.mu.Unlock()
	if hal.VideoDecoderAvailable("h264") == nil {
		for sub, pics := range byQ {
			for _, p := range pics {
				if p.frame != 25 {
					t.Fatalf("%s: pictures %+v, want frame 25's only", sub, pics)
				}
			}
			if len(pics) < 2 {
				t.Fatalf("%s: pictures %+v, want frame 25's, sent again", sub, pics)
			}
		}
	}
}

// A paused replay of still images sends its picture a few times over: a
// player that shows a picture only once more frames follow (Android's
// hardware decoders) shows nothing of a single one.
func TestSessionReplayHoldsStill(t *testing.T) {
	haltest.NeedAnyVideoEncoder(t, "h264", "vp8")
	img := grayJPEG(t)
	t0 := time.Unix(1700000000, 0)
	var frames []*pb.Entity
	for i := range 10 {
		frames = append(frames, &pb.Entity{
			Id:       replayCam,
			Lifetime: &pb.Lifetime{Fresh: timestamppb.New(t0.Add(time.Duration(i) * 100 * time.Millisecond))},
			Image:    &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}, Data: img},
		})
	}
	hist := &mediaserver.HistoryConn{
		Read: func(_ context.Context, _ string, _ pb.EntityComponent, from time.Time, _ bool, _ pb.HistoryTimeline) (func() ([]*pb.RecordedSample, error), error) {
			var rest []*pb.RecordedSample
			for _, f := range frames {
				if !f.GetLifetime().GetFresh().AsTime().Before(from) {
					rest = append(rest, &pb.RecordedSample{Event: &pb.EntityChangeEvent{Entity: f}})
				}
			}
			return func() ([]*pb.RecordedSample, error) {
				if len(rest) == 0 {
					return nil, io.EOF
				}
				out := rest
				rest = nil
				return out, nil
			}, nil
		},
	}
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: hist,
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()
	// with its detections drawn in, and as recorded
	c := dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "s", "entity": replayCam, "component": "image", "at": t0.Add(500 * time.Millisecond).UnixMilli(), "paused": true})
		c.sendAny(map[string]any{"op": "subscribe", "sub": "raw", "entity": replayCam, "component": "image", "at": t0.Add(500 * time.Millisecond).UnixMilli(), "paused": true, "mode": "live"})
	})
	c.waitFor("the held picture, sent several times, both ways", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.order["s"]) >= 4 && len(c.order["raw"]) >= 4
	})
	// and still, long after: a view attaching to the track later shows
	// only frames that come after it (a browser's <video> on a shared
	// subscription, a picture-in-picture opened afterwards), and stayed
	// black once the first few were out
	time.Sleep(2500 * time.Millisecond)
	c.mu.Lock()
	n, nRaw := len(c.order["s"]), len(c.order["raw"])
	c.mu.Unlock()
	time.Sleep(2500 * time.Millisecond)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.order["s"]) == n || len(c.order["raw"]) == nRaw {
		t.Errorf("a held picture is no longer sent: %d→%d, raw %d→%d", n, len(c.order["s"]), nRaw, len(c.order["raw"]))
	}
}

// A replay faster than its frames can be shown keeps its RTP time near
// the wall clock: a receiver drops frames due far ahead (Safari), and RTP
// time that ran ahead would stay ahead.
func TestSessionReplayFastStaysNearWallClock(t *testing.T) {
	h := newFakeHistory(t)
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: h.conn(),
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()

	// 60 frames, 3s of recording, at 10 times the speed: a frame due every
	// 5ms, more than are sent (replayFrameGap)
	c := dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "r", "entity": replayCam, "component": "video_frame", "at": h.at(0).UnixMilli(), "rate": 10})
	})
	c.waitFor("frames", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.order["r"]) >= 5
	})
	time.Sleep(time.Second)
	c.mu.Lock()
	order := append([]uint32(nil), c.order["r"]...)
	came := append([]time.Time(nil), c.came["r"]...)
	c.mu.Unlock()
	for i := range order {
		rtp := time.Duration(int64(order[i]-order[0]) * int64(time.Second) / 90000) //nolint:gosec // RTP time difference
		wall := came[i].Sub(came[0])
		if ahead := rtp - wall; ahead > 400*time.Millisecond {
			t.Fatalf("frame %d of %d: RTP time %v ahead of the wall clock", i, len(order), ahead)
		}
	}
}

// An instant the stream was not recorded at shows no picture: not a frame
// recorded later, which would claim the wrong time. A seek back into the
// recording plays again.
func TestSessionReplayUnrecordedInstant(t *testing.T) {
	h := newFakeHistory(t)
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: h.conn(),
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()

	before := h.t0.Add(-5 * time.Second)
	c := dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "r", "entity": replayCam, "component": "video_frame", "at": before.UnixMilli(), "paused": true})
	})
	c.waitFor("the gap", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st["r"] == "gap"
	})
	time.Sleep(500 * time.Millisecond)
	c.mu.Lock()
	n := len(c.order["r"])
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d frames sent for an instant not recorded", n)
	}

	c.sendAny(map[string]any{"op": "seek", "sub": "r", "at": h.at(25).UnixMilli(), "paused": true})
	c.waitFor("the picture at frame 25", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st["r"] == "playing" && len(c.order["r"]) > 0
	})
}

// A replay asked for live plays the frames as recorded: no detections drawn
// in, though they were recorded.
func TestSessionReplayLive(t *testing.T) {
	haltest.NeedVideoDecoder(t, "h264", "no H264 decoder on this node to look at the pictures")
	h := newFakeHistory(t)
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: h.conn(),
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()
	c := dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "r", "entity": replayCam, "component": "video_frame", "at": h.at(12).UnixMilli(), "rate": 4, "mode": "live"})
	})
	c.waitFor("the replay to play", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.mode["r"] == "live" && len(c.pics["r"]) >= 12
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pics["r"] {
		if p.box >= 0 {
			t.Fatalf("boxes drawn into a replay asked for live: %+v", c.pics["r"])
		}
	}
}

// A replay faster than its frames can be shown keeps up with the timeline:
// it shows what the timeline is at, dropping frames in between, and is at
// the end of the recording after the recording's length over the rate.
func TestSessionReplayFastKeepsUp(t *testing.T) {
	haltest.NeedVideoDecoder(t, "h264", "no H264 decoder on this node to look at the pictures")
	h := newFakeHistory(t)
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	conn := &mediaserver.Conn{
		GetEntity: func(context.Context, string) (*pb.Entity, error) { return nil, errors.New("not found") },
		Read: func(context.Context, *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			return nil, errors.New("not live")
		},
		History: h.conn(),
	}
	srv := httptest.NewServer(&mediaserver.SessionServer{API: api, Open: func(*http.Request) (*mediaserver.Conn, error) { return conn, nil }})
	defer srv.Close()

	// 60 frames, 3s of recording, at 20 times the speed: 150ms of playing
	c := dial(t, srv.URL, func(c *client) {
		c.sendAny(map[string]any{"op": "subscribe", "sub": "r", "entity": replayCam, "component": "video_frame", "at": h.at(0).UnixMilli(), "rate": 20})
	})
	last := (len(h.frames) - 1) % 26
	c.waitFor("the last frame", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		p := c.pics["r"]
		return len(p) > 0 && p[len(p)-1].frame == last
	})
	// from the first picture on: the connection takes its own time
	c.mu.Lock()
	came := c.came["r"]
	playing := came[len(came)-1].Sub(came[0])
	c.mu.Unlock()
	if playing > time.Second {
		t.Errorf("at the end %s after the first picture, want about 150ms", playing)
	}
	c.mu.Lock()
	n := len(c.pics["r"])
	c.mu.Unlock()
	if n >= len(h.frames) {
		t.Errorf("%d pictures of %d frames: none dropped to keep up", n, len(h.frames))
	}
}
