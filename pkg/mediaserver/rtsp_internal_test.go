package mediaserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/timestamppb"

	"bytes"
	"image"
	"image/jpeg"
)

// rtspFeed is a Conn whose every read gets a JPEG image every 20 ms, and
// which counts the reads open.
type rtspFeed struct {
	open atomic.Int32
	// ends ends every read open now, as a producer that failed
	mu   sync.Mutex
	ends []context.CancelFunc
}

func (f *rtspFeed) conn(t *testing.T) *Conn {
	img := image.NewYCbCr(image.Rect(0, 0, 16, 16), image.YCbCrSubsampleRatio420)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	body := b.Bytes()
	return &Conn{
		GetEntity: func(_ context.Context, id string) (*pb.Entity, error) { return &pb.Entity{Id: id}, nil },
		Read: func(ctx context.Context, req *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			ctx, end := context.WithCancel(ctx)
			f.mu.Lock()
			f.ends = append(f.ends, end)
			f.mu.Unlock()
			f.open.Add(1)
			var once sync.Once
			done := func() { once.Do(func() { f.open.Add(-1) }) }
			id := req.GetRead()[0].GetEntityId()
			return func() (*pb.StreamReadResponse, error) {
				select {
				case <-ctx.Done():
					done()
					return nil, errors.New("read ended")
				case <-time.After(20 * time.Millisecond):
				}
				return &pb.StreamReadResponse{Values: []*pb.Entity{{
					Id:       id,
					Lifetime: &pb.Lifetime{Fresh: timestamppb.Now()},
					Image:    &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}, Data: body},
				}}}, nil
			}, nil
		},
	}
}

// endAll ends the reads open now.
func (f *rtspFeed) endAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, end := range f.ends {
		end()
	}
	f.ends = nil
}

func (rs *RTSPServer) streamCount() int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return len(rs.streams)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startRTSP(t *testing.T, conn *Conn) (*RTSPServer, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rs := NewRTSPServer(conn, nil)
	rs.server = &gortsplib.Server{
		Handler:     rs,
		RTSPAddress: ln.Addr().String(),
		Listen:      func(string, string) (net.Listener, error) { return ln, nil },
	}
	if err := rs.server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rs.Close)
	return rs, fmt.Sprintf("rtsp://%s/media/rtsp/cam?component=image", ln.Addr())
}

// play plays url over TCP until a packet arrives, and returns the client.
func play(t *testing.T, url string) *gortsplib.Client {
	t.Helper()
	u, err := base.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	desc, _, err := c.Describe(u)
	if err != nil {
		c.Close()
		t.Fatal(err)
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		c.Close()
		t.Fatal(err)
	}
	got := make(chan struct{}, 1)
	var m *format.MJPEG
	medi := desc.FindFormat(&m)
	if medi == nil {
		c.Close()
		t.Fatal("no MJPEG in the description")
	}
	c.OnPacketRTP(medi, m, func(*rtp.Packet) {
		select {
		case got <- struct{}{}:
		default:
		}
	})
	if _, err := c.Play(nil); err != nil {
		c.Close()
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		c.Close()
		t.Fatal("no packet")
	}
	return c
}

// Two players share one read of the component; it stops after the last.
func TestRTSPRefCount(t *testing.T) {
	feed := &rtspFeed{}
	rs, url := startRTSP(t, feed.conn(t))

	a := play(t, url)
	b := play(t, url)
	if n := feed.open.Load(); n != 1 {
		t.Fatalf("%d reads open for two players, want 1", n)
	}
	a.Close()
	time.Sleep(200 * time.Millisecond)
	if rs.streamCount() != 1 || feed.open.Load() != 1 {
		t.Fatalf("after the first player left: %d streams, %d reads", rs.streamCount(), feed.open.Load())
	}
	b.Close()
	waitUntil(t, "the read to stop after the last player", func() bool {
		return rs.streamCount() == 0 && feed.open.Load() == 0
	})
}

// A stream that ended is replaced under its key; a player of the old one
// leaving does not stop the new one.
func TestRTSPReplacedStream(t *testing.T) {
	feed := &rtspFeed{}
	rs, url := startRTSP(t, feed.conn(t))

	old := play(t, url)
	defer old.Close()
	feed.endAll() // the producer fails: the stream ends
	waitUntil(t, "the ended stream to go", func() bool { return rs.streamCount() == 0 })

	fresh := play(t, url)
	defer fresh.Close()
	old.Close()
	time.Sleep(200 * time.Millisecond)
	if rs.streamCount() != 1 || feed.open.Load() != 1 {
		t.Fatalf("the old player leaving stopped the new stream: %d streams, %d reads", rs.streamCount(), feed.open.Load())
	}
}

// release on its own: a session of a replaced stream leaves the stream in
// the map alone.
func TestRTSPReleaseReplaced(t *testing.T) {
	rs := NewRTSPServer(nil, nil)
	var oldCancelled, newCancelled bool
	oldSt := &rtspStream{key: "k", cancel: func() { oldCancelled = true }, refCount: 1}
	newSt := &rtspStream{key: "k", cancel: func() { newCancelled = true }, refCount: 1}
	s1, s2 := &gortsplib.ServerSession{}, &gortsplib.ServerSession{}
	rs.sessions[s1] = oldSt
	rs.sessions[s2] = newSt
	rs.streams["k"] = newSt

	rs.release(s1)
	if !oldCancelled || newCancelled || rs.streams["k"] != newSt {
		t.Fatalf("old cancelled %v, new cancelled %v, current %p", oldCancelled, newCancelled, rs.streams["k"])
	}
	rs.release(s2)
	if !newCancelled || len(rs.streams) != 0 {
		t.Fatal("the new stream was not stopped after its last session")
	}
}
