package camera

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"
	"time"

	"github.com/aep/gaal/rtsp/rtsptest"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmjpeg"
	pb "github.com/projectqai/proto/go"
)

const testSSRC = 0x1234

// senderReport is an RTCP sender report saying that RTP time ts is wall.
func senderReport(wall time.Time, ts uint32) []byte {
	sr := make([]byte, 28)
	sr[0], sr[1], sr[3] = 0x80, 200, 6
	binary.BigEndian.PutUint32(sr[4:], testSSRC)
	sec := uint64(wall.Unix() + 2208988800) //nolint:gosec // test values
	frac := uint64(wall.Nanosecond()) << 32 / 1e9
	binary.BigEndian.PutUint64(sr[8:], sec<<32|frac)
	binary.BigEndian.PutUint32(sr[16:], ts)
	return sr
}

// An RTSP camera sending MJPEG: complete JPEG images come out, timed by
// the camera's sender reports while they are plausible.
func TestRTSPSourceMJPEG(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	img.Set(0, 0, color.White)
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	enc := &rtpmjpeg.Encoder{}
	if err := enc.Init(); err != nil {
		t.Fatal(err)
	}

	// the camera's clock: its frames 200 ms old on arrival
	const age = 200 * time.Millisecond
	srv := &rtsptest.Server{
		SDP: "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=test\r\nt=0 0\r\na=control:*\r\n" +
			// an H265 track first: not taken
			"m=video 0 RTP/AVP 98\r\na=rtpmap:98 H265/90000\r\na=control:track0\r\n" +
			"m=video 0 RTP/AVP 26\r\na=control:track1\r\n",
		OnPlay: func(st *rtsptest.Stream) {
			ts := uint32(1000)
			for i := 0; ; i++ {
				if i%5 == 0 {
					_ = st.WriteRTCP(0, senderReport(time.Now().Add(-age), ts))
				}
				pkts, err := enc.Encode(jb.Bytes())
				if err != nil {
					t.Error(err)
					return
				}
				for _, p := range pkts {
					p.Timestamp, p.SSRC = ts, testSSRC
					b, _ := p.Marshal()
					if st.WriteRTP(0, b) != nil {
						return
					}
				}
				ts += 9000
				select {
				case <-st.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		},
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)

	src, err := NewSource(&pb.MediaStream{Url: srv.URL(), Protocol: pb.MediaStreamProtocol_MediaStreamProtocolRtsp}, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	frames := make(chan Frame, 64)
	done := make(chan error, 1)
	go func() { done <- src.Run(ctx, func(f Frame) { frames <- f }) }()

	var prev time.Time
	reported := 0
	for n := 0; n < 8; n++ {
		var f Frame
		select {
		case f = <-frames:
		case err := <-done:
			t.Fatalf("after %d frames: %v", n, err)
		case <-ctx.Done():
			t.Fatalf("after %d frames: %v", n, ctx.Err())
		}
		arrived := time.Now()
		if f.ContentType != ContentTypeJPEG || !f.Keyframe {
			t.Fatalf("frame %d: %s key=%v", n, f.ContentType, f.Keyframe)
		}
		m, err := jpeg.Decode(bytes.NewReader(f.Body))
		if err != nil {
			t.Fatalf("frame %d is no complete JPEG: %v", n, err)
		}
		if b := m.Bounds(); b.Dx() != 64 || b.Dy() != 32 {
			t.Fatalf("frame %d is %v", n, b)
		}
		if !f.Captured.After(prev) {
			t.Fatalf("frame %d at %v, not after %v", n, f.Captured, prev)
		}
		prev = f.Captured
		// timed by the sender report: about age before its arrival
		if d := arrived.Sub(f.Captured); d > age-50*time.Millisecond && d < age+100*time.Millisecond {
			reported++
		}
	}
	if reported < 5 {
		t.Errorf("only %d of 8 frames timed by the sender reports", reported)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("ended with %v", err)
	}
}

// An RTSP stream with nothing that can be played says so, and what it has.
func TestRTSPSourceUnsupported(t *testing.T) {
	srv := &rtsptest.Server{
		SDP: "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=test\r\nt=0 0\r\na=control:*\r\n" +
			"m=video 0 RTP/AVP 98\r\na=rtpmap:98 H265/90000\r\na=control:track0\r\n",
		OnPlay: func(st *rtsptest.Stream) { <-st.Done() },
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	src, err := NewSource(&pb.MediaStream{Url: srv.URL(), Protocol: pb.MediaStreamProtocol_MediaStreamProtocolRtsp}, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = src.Run(ctx, func(Frame) {})
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "H265") {
		t.Fatalf("got %v", err)
	}
}
