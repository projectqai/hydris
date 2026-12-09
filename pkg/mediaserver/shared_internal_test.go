package mediaserver

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal/haltest"

	"github.com/pion/rtcp"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// jpegFeed is a Conn whose reads get a JPEG image every 10 ms, and which
// counts the reads opened and those open.
type jpegFeed struct {
	opened, open atomic.Int32
	deny         atomic.Bool // reads are refused
}

func (f *jpegFeed) conn(t *testing.T) *Conn {
	img := image.NewYCbCr(image.Rect(0, 0, 32, 32), image.YCbCrSubsampleRatio420)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	body := b.Bytes()
	return &Conn{
		GetEntity: func(_ context.Context, id string) (*pb.Entity, error) { return &pb.Entity{Id: id}, nil },
		Read: func(ctx context.Context, req *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
			if f.deny.Load() {
				return nil, errors.New("denied")
			}
			f.opened.Add(1)
			f.open.Add(1)
			var once sync.Once
			id := req.GetRead()[0].GetEntityId()
			return func() (*pb.StreamReadResponse, error) {
				select {
				case <-ctx.Done():
					once.Do(func() { f.open.Add(-1) })
					return nil, ctx.Err()
				case <-time.After(10 * time.Millisecond):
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

var imageComponent = pb.EntityComponent_EntityComponentImage

func joinTranscoded(t *testing.T, srv *SessionServer, conn *Conn, authorize func(context.Context) error) *encodedFeed {
	t.Helper()
	key := encodeKey{entity: "cam", component: imageComponent, kind: encodeTranscoded}
	f, err := srv.joinEncoder(t.Context(), key, authorize, srv.transcodedEncoder(conn, "cam", imageComponent, "", "h264"))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func nextUnit(t *testing.T, f *encodedFeed, sub *subscription) encodedUnit {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	u, err := f.nextFor(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// Two subscriptions of one stream share one read and one encode; each
// starts on a keyframe, the one that joins later on one made for it, not
// the next of the group of pictures. The encoder stops after the last.
func TestSharedEncoder(t *testing.T) {
	haltest.NeedAnyVideoEncoder(t, "h264")
	feed := &jpegFeed{}
	conn := feed.conn(t)
	srv := &SessionServer{}
	subA, subB := &subscription{}, &subscription{}

	a := joinTranscoded(t, srv, conn, nil)
	if u := nextUnit(t, a, subA); !u.key {
		t.Fatal("the first unit is not a keyframe")
	}
	for range 3 {
		if u := nextUnit(t, a, subA); u.key {
			t.Fatal("a keyframe in the group of pictures")
		}
	}
	authorized := false
	b := joinTranscoded(t, srv, conn, func(context.Context) error { authorized = true; return nil })
	if !authorized {
		t.Fatal("the session that joined was not checked")
	}
	start := time.Now()
	if u := nextUnit(t, b, subB); !u.key {
		t.Fatal("the feed that joined started on a picture it cannot decode")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("its keyframe took %s: not made for it", d)
	}
	if n := feed.opened.Load(); n != 1 {
		t.Fatalf("%d reads for two subscriptions, want 1", n)
	}

	a.close()
	nextUnit(t, b, subB) // still running for b
	b.close()
	deadline := time.Now().Add(2 * time.Second)
	for feed.open.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the encoder kept reading after its last feed left")
		}
		time.Sleep(10 * time.Millisecond)
	}
	srv.encMu.Lock()
	n := len(srv.encoders)
	srv.encMu.Unlock()
	if n != 0 {
		t.Fatalf("%d encoders left", n)
	}
}

// A session that may not read the stream does not get the encode another
// one started.
func TestSharedEncoderAuthorizes(t *testing.T) {
	feed := &jpegFeed{}
	srv := &SessionServer{}
	a := joinTranscoded(t, srv, feed.conn(t), nil)
	defer a.close()
	key := encodeKey{entity: "cam", component: imageComponent, kind: encodeTranscoded}
	denied := &jpegFeed{}
	denied.deny.Store(true)
	dconn := denied.conn(t)
	_, err := srv.joinEncoder(t.Context(), key,
		func(ctx context.Context) error { return authorizeRead(ctx, dconn, "cam", imageComponent, false) },
		srv.transcodedEncoder(dconn, "cam", imageComponent, "", "h264"))
	if err == nil {
		t.Fatal("joined without the right to read")
	}
}

// A keyframe request from a receiver (PLI) gets the next picture as a
// keyframe, not the next of the group of pictures.
func TestKeyframeRequest(t *testing.T) {
	haltest.NeedAnyVideoEncoder(t, "h264")
	feed := &jpegFeed{}
	srv := &SessionServer{}
	sub := &subscription{}
	f := joinTranscoded(t, srv, feed.conn(t), nil)
	defer f.close()
	nextUnit(t, f, sub)
	for range 3 {
		if u := nextUnit(t, f, sub); u.key {
			t.Fatal("a keyframe in the group of pictures")
		}
	}

	now := time.Now()
	last := sub.heedRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{}}, time.Time{}, now)
	if !sub.wantKey.Load() {
		t.Fatal("PLI not heeded")
	}
	sawKey := false
	for range 3 { // the request reaches the encoder with the next unit
		if nextUnit(t, f, sub).key {
			sawKey = true
			break
		}
	}
	if !sawKey {
		t.Fatal("no keyframe after a PLI")
	}

	// another one right after is not: a keyframe costs
	sub.heedRTCP([]rtcp.Packet{&rtcp.FullIntraRequest{}}, last, now.Add(100*time.Millisecond))
	if sub.wantKey.Load() {
		t.Fatal("a second request within keyRequestInterval was heeded")
	}
	sub.heedRTCP([]rtcp.Packet{&rtcp.FullIntraRequest{}}, last, now.Add(keyRequestInterval))
	if !sub.wantKey.Load() {
		t.Fatal("FIR after keyRequestInterval not heeded")
	}

	sub.heedRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 500_000}}, last, now)
	if sub.remb.Load() != 500_000 {
		t.Fatalf("REMB %d", sub.remb.Load())
	}
}

// A feed that is behind loses frames, then waits for a keyframe made for
// it, instead of being sent pictures it cannot decode.
func TestSharedEncoderFeedBehind(t *testing.T) {
	e := &sharedEncoder{feeds: map[*encodedFeed]struct{}{}}
	f := &encodedFeed{enc: e, ch: make(chan encodedUnit, feedQueue)}
	e.feeds[f] = struct{}{}
	for range feedQueue + 1 {
		e.emit(encodedUnit{})
	}
	if !f.needKey || !e.takeKeyframeRequest() {
		t.Fatal("a feed that lost a unit waits for no keyframe")
	}
	for len(f.ch) > 0 {
		<-f.ch
	}
	e.emit(encodedUnit{})
	if len(f.ch) != 0 {
		t.Fatal("sent a picture it cannot decode")
	}
	e.emit(encodedUnit{key: true})
	if len(f.ch) != 1 || f.needKey {
		t.Fatal("the keyframe did not reach it")
	}
}
