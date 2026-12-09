package mediaserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal/haltest"

	"connectrpc.com/connect"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/pkg/media/annexb"
	"github.com/projectqai/hydris/pkg/mediaserver"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	sps = []byte{0x67, 0x42, 0xc0, 0x1f, 0xda}
	pps = []byte{0x68, 0xce, 0x3c, 0x80}
	idr = []byte{0x65, 0x88, 0x84, 0x00, 0x33}
	pfr = []byte{0x41, 0x9a, 0x02, 0x04}
)

func annexB(nalus ...[]byte) []byte {
	var b []byte
	for _, n := range nalus {
		b = append(b, 0, 0, 0, 1)
		b = append(b, n...)
	}
	return b
}

// videoFrame is a video sample of an entity, of time fresh.
func videoFrame(entity string, body []byte, keyframe bool, fresh time.Time) *pb.Entity {
	return &pb.Entity{
		Id:         entity,
		Lifetime:   &pb.Lifetime{Fresh: timestamppb.New(fresh)},
		VideoFrame: &pb.VideoFrameComponent{Body: body, Keyframe: proto.Bool(keyframe)},
	}
}

// imageValue is an image sample of an entity, of time fresh.
func imageValue(entity, format string, data []byte, fresh time.Time) *pb.Entity {
	return &pb.Entity{
		Id:       entity,
		Lifetime: &pb.Lifetime{Fresh: timestamppb.New(fresh)},
		Image:    &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: format}}, Data: data},
	}
}

// rawImage is a raw 4×4 RGB image sample of an entity, of time fresh.
func rawImage(entity string, data []byte, fresh time.Time) *pb.Entity {
	e := imageValue(entity, "", data, fresh)
	e.Image.Encoding = &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatRGB}}
	e.Image.Width, e.Image.Height = proto.Uint32(4), proto.Uint32(4)
	return e
}

// camera is an entity with video of a codec.
func camera(id, codec string) *pb.Entity {
	return &pb.Entity{Id: id, Video: &pb.VideoComponent{Codec: codec}}
}

func grayJPEG(t *testing.T) []byte {
	img := image.NewGray(image.Rect(0, 0, 32, 16))
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type client struct {
	t   *testing.T
	pc  *webrtc.PeerConnection
	dc  *webrtc.DataChannel
	mu  sync.Mutex
	rtp map[string]map[uint32]bool // sub → RTP timestamps seen
	st  map[string]string          // sub → last state
	err map[string]string

	order map[string][]uint32    // sub → RTP timestamps of its frames, as they came
	came  map[string][]time.Time // sub → when each of order came
	mode  map[string]string      // sub → mode of its last playing state
	delay map[string]int64       // sub → its playout delay, ms
	pics  map[string][]seenPic   // sub → the pictures decoded, in order
	tails map[string][]tail      // sub → the last byte of each frame's last packet, as they came
	codec map[string]string      // sub → the MIME type of its track
	// sub → frames whose first packet said when it was captured, a moment
	// before it came (abs-capture-time)
	captured map[string]int
}

type tail struct {
	b  byte
	at time.Time
}

// seenPic is a picture as decoded: which frame of a testvideo stream it is
// (its brightness), and the x of the green box drawn into it, -1: none.
type seenPic struct {
	frame, box int
}

// frameOf is which frame of a testvideo stream a picture is, from its
// brightness away from anything drawn (its bottom right pixel); frames
// repeat their brightness every 26.
func frameOf(m *image.YCbCr) int {
	y := int(m.Y[m.YOffset(m.Rect.Max.X-1, m.Rect.Max.Y-1)])
	return (y - 16 + 4) / 8
}

// boxColumn is the left edge of the green box outline the media server drew
// into a picture, -1 when it has none: a column of pixels green in Cb and
// Cr (Cb < 80, Cr < 80) over at least 4 rows. Its x is in the picture's
// pixels.
func boxColumn(m *image.YCbCr) int {
	for x := 0; x < m.Rect.Dx(); x++ {
		rows := 0
		for y := 0; y < m.Rect.Dy(); y++ {
			i := m.COffset(x, y)
			if m.Cb[i] < 80 && m.Cr[i] < 80 {
				rows++
			}
		}
		if rows >= 4 {
			return x
		}
	}
	return -1
}

func (c *client) send(m map[string]string) {
	b, _ := json.Marshal(m)
	if err := c.dc.SendText(string(b)); err != nil {
		c.t.Error(err)
	}
}

func (c *client) sendAny(m map[string]any) {
	b, _ := json.Marshal(m)
	if err := c.dc.SendText(string(b)); err != nil {
		c.t.Error(err)
	}
}

func (c *client) state(sub string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st[sub]
}

func (c *client) frames(sub string) map[uint32]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[uint32]bool{}
	for k := range c.rtp[sub] {
		out[k] = true
	}
	return out
}

func (c *client) waitFor(what string, cond func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for %s (states %v)", what, c.st)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// dial opens a session the way the frontend does: a control channel, an
// offer POSTed, then answering the server's offers.
func dial(t *testing.T, url string, onOpen func(*client)) *client {
	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	dc, err := pc.CreateDataChannel("control", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, pc: pc, dc: dc, rtp: map[string]map[uint32]bool{}, st: map[string]string{}, err: map[string]string{},
		mode: map[string]string{}, delay: map[string]int64{}, pics: map[string][]seenPic{}, order: map[string][]uint32{}, came: map[string][]time.Time{}, tails: map[string][]tail{}, codec: map[string]string{}, captured: map[string]int{}}
	pc.OnTrack(func(tr *webrtc.TrackRemote, rcv *webrtc.RTPReceiver) {
		sub := tr.StreamID()
		var captureID uint8
		for _, e := range rcv.GetParameters().HeaderExtensions {
			if e.URI == "http://www.webrtc.org/experiments/rtp-hdrext/abs-capture-time" {
				captureID = uint8(e.ID) //nolint:gosec // an extension ID
			}
		}
		c.mu.Lock()
		c.codec[sub] = tr.Codec().MimeType
		c.mu.Unlock()
		// decode what comes, where this node can, to see what was drawn in
		depack := &rtph264.Decoder{}
		_ = depack.Init()
		var dec hal.VideoDecoder
		if hal.VideoDecoderAvailable("h264") == nil {
			dec, _ = hal.OpenVideoDecoder("h264")
		}
		defer func() {
			if dec != nil {
				dec.Close()
			}
		}()
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if dec != nil {
				if au, err := depack.Decode(p); err == nil && len(au) > 0 {
					if pic, err := dec.Decode(annexb.Join(au)); err == nil && pic != nil {
						c.mu.Lock()
						c.pics[sub] = append(c.pics[sub], seenPic{frame: frameOf(pic), box: boxColumn(pic)})
						c.mu.Unlock()
					}
				}
			}
			c.mu.Lock()
			if c.rtp[sub] == nil {
				c.rtp[sub] = map[uint32]bool{}
			}
			if !c.rtp[sub][p.Timestamp] {
				var ext rtp.AbsCaptureTimeExtension
				if b := p.GetExtension(captureID); captureID != 0 && b != nil && ext.Unmarshal(b) == nil {
					if age := time.Since(ext.CaptureTime()); age >= 0 && age < 10*time.Second {
						c.captured[sub]++
					}
				}
				c.order[sub] = append(c.order[sub], p.Timestamp)
				c.came[sub] = append(c.came[sub], time.Now())
			}
			c.rtp[sub][p.Timestamp] = true
			if p.Marker && len(p.Payload) > 0 {
				c.tails[sub] = append(c.tails[sub], tail{p.Payload[len(p.Payload)-1], time.Now()})
			}
			c.mu.Unlock()
		}
	})
	dc.OnOpen(func() { onOpen(c) })
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		var m map[string]string
		_ = json.Unmarshal(msg.Data, &m)
		switch m["op"] {
		case "offer":
			if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: m["sdp"]}); err != nil {
				t.Error(err)
				return
			}
			ans, err := pc.CreateAnswer(nil)
			if err == nil {
				err = pc.SetLocalDescription(ans)
			}
			if err != nil {
				t.Error(err)
				return
			}
			c.send(map[string]string{"op": "answer", "sdp": pc.LocalDescription().SDP})
		case "state":
			var st struct {
				DelayMs int64 `json:"delay_ms"`
			}
			_ = json.Unmarshal(msg.Data, &st)
			c.mu.Lock()
			c.st[m["sub"]], c.err[m["sub"]] = m["state"], m["error"]
			if m["mode"] != "" {
				c.mode[m["sub"]], c.delay[m["sub"]] = m["mode"], st.DelayMs
			}
			c.mu.Unlock()
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	resp, err := http.Post(url, "application/sdp", bytes.NewBufferString(pc.LocalDescription().SDP))
	if err != nil {
		t.Fatal(err)
	}
	var answer bytes.Buffer
	_, _ = answer.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("session: %s %s", resp.Status, answer.String())
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.String()}); err != nil {
		t.Fatal(err)
	}
	return c
}

// Streams of entities reach a client as tracks of one peer connection,
// subscribed over the control channel: H264 video as it is, JPEG images
// encoded, by the codec the entity declares or the image's own codec. What the
// server cannot play is refused, and unsubscribing one track keeps the
// others.
func TestSession(t *testing.T) {
	haltest.NeedAnyVideoEncoder(t, "h264", "vp8")
	eng, conn := testEngine(t)
	streams := pb.NewStreamServiceClient(conn)
	world := pb.NewWorldServiceClient(conn)

	const camA, camB, snap, h265 = "camera.session.a", "camera.session.b", "camera.session.jpeg", "camera.session.h265"
	if _, err := eng.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{
		camera(camA, "avc1"),
		camera(camB, "avc1"),
		{Id: snap, Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}}},
		camera(h265, "hvc1"),
	}})); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	img := grayJPEG(t)
	// the producer: H264 at 30 fps on a and b, with a keyframe every 10
	// frames, and an image. Video frames say nothing of their codec: their
	// entities do.
	go func() {
		tk := time.NewTicker(33 * time.Millisecond)
		defer tk.Stop()
		for i := 0; ctx.Err() == nil; i++ {
			body := annexB(pfr)
			if i%10 == 0 {
				body = annexB(sps, pps, idr)
			}
			now := time.Now()
			_, _ = streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{
				videoFrame(camA, body, i%10 == 0, now),
				videoFrame(camB, body, i%10 == 0, now),
				imageValue(snap, "image/jpeg", img, now),
			}})
			select {
			case <-ctx.Done():
			case <-tk.C:
			}
		}
	}()

	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewServer(&mediaserver.SessionServer{
		API:  api,
		Open: func(*http.Request) (*mediaserver.Conn, error) { return mediaserver.GRPCConn(world, streams), nil },
	})
	defer httpSrv.Close()

	c := dial(t, httpSrv.URL, func(c *client) {
		c.send(map[string]string{"op": "subscribe", "sub": "s1", "entity": camA})
		c.send(map[string]string{"op": "subscribe", "sub": "s2", "entity": camB, "component": "video_frame"})
		c.send(map[string]string{"op": "subscribe", "sub": "s3", "entity": snap, "component": "image"})
		c.send(map[string]string{"op": "subscribe", "sub": "s4", "entity": camA, "component": "audio_frame"})
		c.send(map[string]string{"op": "subscribe", "sub": "s5", "entity": h265})
	})

	c.waitFor("all playable streams to play", func() bool {
		return len(c.frames("s1")) >= 5 && len(c.frames("s2")) >= 5 && len(c.frames("s3")) >= 3 &&
			c.state("s1") == "playing" && c.state("s2") == "playing" && c.state("s3") == "playing"
	})
	c.waitFor("unplayable streams to fail with a reason", func() bool {
		return c.state("s4") == "error" && c.state("s5") == "error"
	})
	c.mu.Lock()
	h265Err := c.err["s5"]
	captured, frames := c.captured["s1"], len(c.order["s1"])
	c.mu.Unlock()
	// every frame says when it was captured, the retained ones it starts
	// with too
	if captured != frames {
		t.Errorf("%d of %d frames say when they were captured", captured, frames)
	}
	if h265Err != "cannot play video/H265" {
		t.Errorf("H265 video: error %q", h265Err)
	}

	c.send(map[string]string{"op": "unsubscribe", "sub": "s1"})
	c.waitFor("s1 to end", func() bool { return c.state("s1") == "ended" })
	before := len(c.frames("s2"))
	time.Sleep(500 * time.Millisecond)
	if after := len(c.frames("s2")); after <= before {
		t.Errorf("s2 stopped after s1 was unsubscribed: %d → %d frames", before, after)
	}
}

// A live subscription sends each frame as it arrives: a stream in the same
// session whose frames come a second and a half after their fresh holds
// none of them back, and its state names no delay.
func TestLiveNotHeldBack(t *testing.T) {
	eng, conn := testEngine(t)
	streams := pb.NewStreamServiceClient(conn)
	world := pb.NewWorldServiceClient(conn)

	const fast, slow = "camera.live.fast", "camera.live.slow"
	if _, err := eng.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{
		camera(fast, "avc1"), camera(slow, "avc1"),
	}})); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	written := map[byte]time.Time{} // fast frame tag → when it was written
	go func() {
		tk := time.NewTicker(33 * time.Millisecond)
		defer tk.Stop()
		for i := 0; ctx.Err() == nil; i++ {
			tag := byte(i%250 + 1)
			p := append(append([]byte{}, pfr...), tag)
			body := annexB(p)
			if i%10 == 0 {
				body = annexB(sps, pps, append(append([]byte{}, idr...), tag))
			}
			now := time.Now()
			mu.Lock()
			written[tag] = now
			mu.Unlock()
			_, _ = streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{
				videoFrame(fast, body, i%10 == 0, now),
				videoFrame(slow, body, i%10 == 0, now.Add(-1500*time.Millisecond)),
			}})
			select {
			case <-ctx.Done():
			case <-tk.C:
			}
		}
	}()

	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewServer(&mediaserver.SessionServer{
		API:  api,
		Open: func(*http.Request) (*mediaserver.Conn, error) { return mediaserver.GRPCConn(world, streams), nil },
	})
	defer httpSrv.Close()

	c := dial(t, httpSrv.URL, func(c *client) {
		c.send(map[string]string{"op": "subscribe", "sub": "slow", "entity": slow, "mode": "live"})
		c.send(map[string]string{"op": "subscribe", "sub": "fast", "entity": fast, "mode": "live"})
	})
	c.waitFor("both to play a while", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.tails["fast"]) >= 60 && len(c.tails["slow"]) >= 30
	})
	c.mu.Lock()
	tails := append([]tail{}, c.tails["fast"]...)
	mode, delay := c.mode["fast"], c.delay["fast"]
	c.mu.Unlock()
	if mode != "live" || delay != 0 {
		t.Errorf("state: mode %q delay %d ms, want live without a delay", mode, delay)
	}
	// past the retained frames a subscription starts with, every frame
	// comes about when it was written
	late, matched := 0, 0
	mu.Lock()
	for _, tl := range tails[20:] {
		if w, ok := written[tl.b]; ok {
			matched++
			if tl.at.Sub(w) > 400*time.Millisecond {
				late++
			}
		}
	}
	mu.Unlock()
	if matched < 30 {
		t.Fatalf("only %d frames told which they were", matched)
	}
	if late > 3 {
		t.Errorf("%d of %d live frames came over 400ms after they were written", late, len(tails)-20)
	}
}

// A node without an H264 encoder sends what it encodes as VP8, and H264
// video on as it is.
func TestSessionWithoutH264Encoder(t *testing.T) {
	if hal.VideoEncoderAvailable("vp8") != nil {
		t.Skip("no VP8 encoder on this node")
	}
	mediaserver.WithoutH264Encoder(t)
	eng, conn := testEngine(t)
	streams := pb.NewStreamServiceClient(conn)
	world := pb.NewWorldServiceClient(conn)

	const cam, snap = "camera.vp8.h264", "camera.vp8.jpeg"
	if _, err := eng.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{
		camera(cam, "avc1"),
		{Id: snap, Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}}},
	}})); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	img := grayJPEG(t)
	go func() {
		tk := time.NewTicker(33 * time.Millisecond)
		defer tk.Stop()
		for i := 0; ctx.Err() == nil; i++ {
			body := annexB(pfr)
			if i%10 == 0 {
				body = annexB(sps, pps, idr)
			}
			now := time.Now()
			_, _ = streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{
				videoFrame(cam, body, i%10 == 0, now),
				imageValue(snap, "image/jpeg", img, now),
			}})
			select {
			case <-ctx.Done():
			case <-tk.C:
			}
		}
	}()

	api, err := mediaserver.NewLoopbackWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewServer(&mediaserver.SessionServer{
		API:  api,
		Open: func(*http.Request) (*mediaserver.Conn, error) { return mediaserver.GRPCConn(world, streams), nil },
	})
	defer httpSrv.Close()

	c := dial(t, httpSrv.URL, func(c *client) {
		c.send(map[string]string{"op": "subscribe", "sub": "video", "entity": cam})
		c.send(map[string]string{"op": "subscribe", "sub": "image", "entity": snap, "component": "image"})
	})
	c.waitFor("both to play", func() bool {
		return len(c.frames("video")) >= 5 && len(c.frames("image")) >= 3 &&
			c.state("video") == "playing" && c.state("image") == "playing"
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.codec["video"] != webrtc.MimeTypeH264 || c.codec["image"] != webrtc.MimeTypeVP8 {
		t.Fatalf("tracks %v, want H264 video as it is and the image as VP8", c.codec)
	}
}
