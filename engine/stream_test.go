package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	sbVideoFrame = sbKey{"cam", videoFrameNum}
	sbVideo      = sbKey{"cam", int32(pb.EntityComponent_EntityComponentVideo)}
	sbImage      = sbKey{"cam", imageNum}
)

func sbWorld() *WorldServer {
	return testWorld(map[string]*pb.Entity{"cam": {Id: "cam"}})
}

func sbAs(actor string) context.Context {
	return context.WithValue(context.Background(), actorKey, actor)
}

// sbFrame is a video frame of cam; its body says what it is: K… keyframes
func sbFrame(body string) *pb.Entity {
	return &pb.Entity{Id: "cam", VideoFrame: &pb.VideoFrameComponent{Body: []byte(body), Keyframe: proto.Bool(body[0] == 'K')}}
}

func sbAt(e *pb.Entity, fresh time.Time) *pb.Entity {
	e.Lifetime = &pb.Lifetime{Fresh: timestamppb.New(fresh)}
	return e
}

func sbWrite(t *testing.T, w *WorldServer, values ...*pb.Entity) []*timestamppb.Timestamp {
	t.Helper()
	resp, err := w.Write(sbAs("writer"), connect.NewRequest(&pb.StreamWriteRequest{Values: values}))
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	return resp.Msg.Fresh
}

// sbAttach makes a reader that takes values only when the test asks.
func sbAttach(t *testing.T, w *WorldServer, skipRetained bool, buffer uint32, keys ...sbKey) *sbReader {
	t.Helper()
	r, err := w.attach(keys, "reader", skipRetained, buffer)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	t.Cleanup(func() { w.detach(r) })
	return r
}

// sbBodies says what values are: frame bodies, image data, "video:"+codec
func sbBodies(values []*pb.Entity) string {
	var b []string
	for _, e := range values {
		switch {
		case e.VideoFrame != nil:
			b = append(b, string(e.VideoFrame.Body))
		case e.Image != nil:
			b = append(b, string(e.Image.Data))
		case e.Video != nil:
			b = append(b, "video:"+e.Video.Codec)
		default:
			b = append(b, "?")
		}
	}
	return strings.Join(b, ",")
}

func sbPop(r *sbReader) (string, uint64) {
	values, missed := r.pop(sbMaxBatch)
	return sbBodies(values), missed
}

// A reader of several components gets every value in the order written,
// reconciled ones (the codec) among the samples.
func TestStreamOrderAcrossComponents(t *testing.T) {
	w := sbWorld()
	r := sbAttach(t, w, true, 0, sbVideo, sbVideoFrame)
	sbWrite(t, w, &pb.Entity{Id: "cam", Video: &pb.VideoComponent{Codec: "h264"}})
	sbWrite(t, w, sbFrame("K1"), sbFrame("P1"))
	sbWrite(t, w, &pb.Entity{Id: "cam", Video: &pb.VideoComponent{Codec: "h265"}}, sbFrame("K2"))
	if got, _ := sbPop(r); got != "video:h264,K1,P1,video:h265,K2" {
		t.Errorf("got %q", got)
	}
	// the codec is in head, the frames are not (no preview yet for P1)
	if h := w.GetHead("cam"); h.GetVideo().GetCodec() != "h265" {
		t.Errorf("head: %v", h)
	}
}

// New readers get the group of pictures since the last keyframe, the latest
// image, the head value of a reconciled component; skip_retained none.
func TestStreamRetention(t *testing.T) {
	w := sbWorld()
	sbWrite(t, w, &pb.Entity{Id: "cam", Video: &pb.VideoComponent{Codec: "h264"}})
	sbWrite(t, w, sbFrame("K1"), sbFrame("P1"), sbFrame("K2"), sbFrame("P2"))
	sbWrite(t, w, &pb.Entity{Id: "cam", Image: &pb.ImageComponent{Data: []byte("i1")}},
		&pb.Entity{Id: "cam", Image: &pb.ImageComponent{Data: []byte("i2")}})
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbVideoFrame)); got != "K2,P2" {
		t.Errorf("video: %q", got)
	}
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbImage)); got != "i2" {
		t.Errorf("image: %q", got)
	}
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbVideo, sbVideoFrame)); got != "video:h264,K2,P2" {
		t.Errorf("codec and video: %q", got)
	}
	if got, _ := sbPop(sbAttach(t, w, true, 0, sbVideoFrame)); got != "" {
		t.Errorf("skip_retained: %q", got)
	}

	// past its lifetime a value is not handed to new readers
	old := sbFrame("K3")
	old.Lifetime = &pb.Lifetime{Until: timestamppb.New(time.Now().Add(-time.Second))}
	sbWrite(t, w, old)
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbVideoFrame)); got != "" {
		t.Errorf("expired: %q", got)
	}
}

// What is retained always starts with a keyframe: frames before the first
// keyframe are not kept, and a group past sbMaxKeep is dropped whole until
// the next keyframe, never trimmed to frames a new reader cannot decode.
// A peer replaying a whole retained group is taken for duplicates.
func TestStreamRetentionStartsAtKeyframe(t *testing.T) {
	w := sbWorld()
	sbWrite(t, w, sbFrame("P0"))
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbVideoFrame)); got != "" {
		t.Errorf("before any keyframe: %q", got)
	}

	base := time.Now()
	group := func() []*pb.Entity { // written values are taken apart: anew each time
		g := []*pb.Entity{sbAt(sbFrame("K1"), base)}
		for i := 1; i <= sbMaxKeep; i++ {
			g = append(g, sbAt(sbFrame(fmt.Sprintf("P%d", i)), base.Add(time.Duration(i)*time.Millisecond)))
		}
		return g
	}
	sbWrite(t, w, group()...)
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbVideoFrame)); got != "" {
		t.Errorf("a group past the cap: got %.20q…, want nothing", got)
	}
	sbWrite(t, w, sbAt(sbFrame("P_after"), base.Add(time.Second)))
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbVideoFrame)); got != "" {
		t.Errorf("after the dropped group, before a keyframe: %q", got)
	}

	// the whole group again, as a peer replays it: all duplicates
	r := sbAttach(t, w, true, 0, sbVideoFrame)
	g := group()
	sbWrite(t, w, g[len(g)-sbMaxKeep+1:]...)
	if got, _ := sbPop(r); got != "" {
		t.Errorf("a replayed group was taken as new samples: %.40q…", got)
	}

	sbWrite(t, w, sbAt(sbFrame("K2"), base.Add(2*time.Second)), sbAt(sbFrame("P"), base.Add(2*time.Second+time.Millisecond)))
	if got, _ := sbPop(sbAttach(t, w, false, 0, sbVideoFrame)); got != "K2,P" {
		t.Errorf("after the next keyframe: %q", got)
	}
}

// A reader that falls behind loses its oldest values; after losing a video
// frame it skips to the next keyframe.
func TestStreamSkipsToKeyframe(t *testing.T) {
	w := sbWorld()
	r := sbAttach(t, w, true, 3, sbVideoFrame)
	sbWrite(t, w, sbFrame("K1"), sbFrame("P1"), sbFrame("P2"), sbFrame("P3"))
	got, missed := sbPop(r)
	if got != "" || missed != 4 {
		t.Errorf("got %q missed %d: K1 dropped, nothing decodable after it", got, missed)
	}
	sbWrite(t, w, sbFrame("P4"), sbFrame("K2"), sbFrame("P5"))
	if got, missed := sbPop(r); got != "K2,P5" || missed != 1 {
		t.Errorf("got %q missed %d, want K2,P5 and 1", got, missed)
	}
}

// A sample's fresh is its own or stamped, unique and increasing; a second
// one with the same fresh is dropped; a late one is delivered but not
// retained.
func TestStreamIdentity(t *testing.T) {
	w := sbWorld()
	r := sbAttach(t, w, true, 0, sbVideoFrame)
	fresh := sbWrite(t, w, sbFrame("K1"), sbFrame("P1"), sbFrame("P2"))
	for i := 1; i < len(fresh); i++ {
		if !fresh[i].AsTime().After(fresh[i-1].AsTime()) {
			t.Fatalf("stamped fresh not increasing: %v", fresh)
		}
	}
	at := time.Now().Add(time.Hour)
	got := sbWrite(t, w, sbAt(sbFrame("K2"), at), sbAt(sbFrame("K2dup"), at), sbAt(sbFrame("Klate"), at.Add(-time.Minute)))
	if !got[0].AsTime().Equal(at) {
		t.Errorf("own fresh changed: %v", got[0])
	}
	if s, _ := sbPop(r); s != "K1,P1,P2,K2,Klate" {
		t.Errorf("delivered %q", s)
	}
	if s, _ := sbPop(sbAttach(t, w, false, 0, sbVideoFrame)); s != "K2" {
		t.Errorf("retained %q", s)
	}
}

// A push of samples alone does not wait for the world lock; a preview does
// reach head.
func TestStreamPushSamplesWithoutWorldLock(t *testing.T) {
	w := sbWorld()
	sbWrite(t, w, sbFrame("K0")) // the preview, now
	r := sbAttach(t, w, true, 0, sbVideoFrame)
	w.l.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{sbFrame("K1"), sbFrame("P1")}}))
		done <- err
	}()
	select {
	case err := <-done:
		w.l.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		w.l.Unlock()
		t.Fatal("a push of samples waited for the world lock")
	}
	if s, _ := sbPop(r); s != "K1,P1" {
		t.Errorf("delivered %q", s)
	}
	if h := w.GetHead("cam"); string(h.GetVideoFrame().GetBody()) != "K0" {
		t.Errorf("head has %q, want the preview K0", h.GetVideoFrame().GetBody())
	}
}

// A mixed push is split: its state reconciled, its samples streamed.
func TestStreamPushSplitsMixed(t *testing.T) {
	w := sbWorld()
	r := sbAttach(t, w, true, 0, sbVideoFrame)
	e := sbFrame("P1")
	e.Label = proto.String("front")
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{e}})); err != nil {
		t.Fatal(err)
	}
	h := w.GetHead("cam")
	if h.GetLabel() != "front" || h.GetVideoFrame() != nil {
		t.Errorf("head: %v", h)
	}
	if s, _ := sbPop(r); s != "P1" {
		t.Errorf("delivered %q", s)
	}
}

// Every scope is checked at open, one denial fails it; a write outside the
// write scopes fails; Rebuild ends a session that lost its right.
func TestStreamPolicy(t *testing.T) {
	allowSecret := true
	rules := func() []*pb.PolicyRule {
		r := []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionDeny, Cel: celStr(`is.stream && is.write && component == "image" && actor.id != "camera"`)},
		}
		if !allowSecret {
			r = append(r, &pb.PolicyRule{Action: pb.PolicyAction_PolicyActionDeny, Cel: celStr(`is.stream && is.read && change.id == "secret"`)})
		}
		return append(r, &pb.PolicyRule{Action: pb.PolicyAction_PolicyActionAllow})
	}
	w := testWorld(map[string]*pb.Entity{
		"cam":             {Id: "cam"},
		"secret":          {Id: "secret"},
		authzPolicyEntity: {Id: authzPolicyEntity, Policy: &pb.PolicyComponent{Rules: rules()}},
	})
	w.policyEval = NewPolicyEvaluator(w)
	w.policyEval.Rebuild()

	scope := func(e string, c pb.EntityComponent) *pb.StreamScope {
		return &pb.StreamScope{EntityId: e, Component: c}
	}
	vf, img := pb.EntityComponent_EntityComponentVideoFrame, pb.EntityComponent_EntityComponentImage
	open := func(actor string, o *pb.OpenStream) (*sbSession, context.Context, error) {
		ctx, end := context.WithCancelCause(sbAs(actor))
		t.Cleanup(func() { end(nil) })
		sess, err := w.openSession(ctx, "test", "", o, end)
		if err == nil {
			t.Cleanup(func() { w.closeSession(sess) })
		}
		return sess, ctx, err
	}
	if _, _, err := open("operator", &pb.OpenStream{Read: []*pb.StreamScope{scope("cam", vf)}, Write: []*pb.StreamScope{scope("cam", img)}}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("operator writing image: got %v, want permission denied", err)
	}
	sess, _, err := open("camera", &pb.OpenStream{Write: []*pb.StreamScope{scope("cam", img)}})
	if err != nil {
		t.Fatalf("camera writing image: %v", err)
	}
	if _, err := w.sessionWrite(sbAs("camera"), "", sess, &pb.StreamWriteRequest{Values: []*pb.Entity{sbFrame("K1")}}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a write outside the scopes: got %v", err)
	}
	if _, err := w.sessionWrite(sbAs("camera"), "", sess, &pb.StreamWriteRequest{Values: []*pb.Entity{{Id: "cam", Image: &pb.ImageComponent{Data: []byte("x")}}}}); err != nil {
		t.Errorf("a write within: %v", err)
	}
	if _, err := w.Write(sbAs("operator"), connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{{Id: "cam", Image: &pb.ImageComponent{}}}})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("Write checks per call: %v", err)
	}

	_, ctx, err := open("operator", &pb.OpenStream{Read: []*pb.StreamScope{scope("secret", vf)}})
	if err != nil {
		t.Fatalf("reading secret: %v", err)
	}
	allowSecret = false
	w.head[authzPolicyEntity].entity.Policy.Rules = rules()
	w.policyEval.Rebuild()
	select {
	case <-ctx.Done():
		if connect.CodeOf(context.Cause(ctx)) != connect.CodePermissionDenied {
			t.Errorf("ended with %v", context.Cause(ctx))
		}
	case <-time.After(time.Second):
		t.Error("a session that lost its right goes on")
	}
	if _, _, err := open("operator", &pb.OpenStream{Read: []*pb.StreamScope{scope("cam", vf), scope("secret", vf)}}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("one denied scope fails the open: %v", err)
	}
}

// Readers are listed in the entity's StreamComponent, a moment longer after
// they left; StreamComponent cannot be pushed.
func TestStreamReadersAreState(t *testing.T) {
	w := sbWorld()
	w.sb().linger = 50 * time.Millisecond
	readers := func() []string {
		for _, s := range w.GetHead("cam").GetStream().GetStreams() {
			if s.GetComponent() == pb.EntityComponent_EntityComponentVideoFrame {
				return s.GetReaders()
			}
		}
		return nil
	}
	r, err := w.attach([]sbKey{sbVideoFrame}, "viewer", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.publishStream("cam")
	if got := readers(); len(got) != 1 || got[0] != "viewer" {
		t.Fatalf("readers %v", got)
	}
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{{Id: "cam", Stream: &pb.StreamComponent{}}}})); err != nil {
		t.Fatal(err)
	}
	if got := readers(); len(got) != 1 {
		t.Fatalf("a pushed StreamComponent replaced the engine's: %v", got)
	}
	w.detach(r)
	if got := readers(); len(got) != 1 {
		t.Errorf("gone at once: %v", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(readers()) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := readers(); len(got) != 0 {
		t.Errorf("still listed after the linger: %v", got)
	}
}

// The latency of a stream is how long after a sample a detection citing it
// arrives.
func TestStreamLatency(t *testing.T) {
	w := sbWorld()
	at := time.Now().Add(-300 * time.Millisecond)
	sbWrite(t, w, sbAt(sbFrame("K1"), at))
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{{
		Id: "det1", Detection: &pb.DetectionComponent{Frame: &pb.Reference{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(at)}},
	}}})); err != nil {
		t.Fatal(err)
	}
	w.publishStream("cam")
	st := w.GetHead("cam").GetStream().GetStreams()
	if len(st) != 1 || st[0].GetLatencyMs() < 300 || !st[0].GetLast().AsTime().Equal(at) {
		t.Errorf("stream %v", st)
	}
}

// The evidence of a detection or track is what was written plus the ids of
// its references.
func TestEvidenceUnion(t *testing.T) {
	w := sbWorld()
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{
		{Id: "d", Detection: &pb.DetectionComponent{Evidence: []string{"a", "b"}, References: []*pb.Reference{{EntityId: "b"}, {EntityId: "c"}}}},
		{Id: "t", Track: &pb.TrackComponent{References: []*pb.Reference{{EntityId: "d"}}}},
	}})); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(w.GetHead("d").GetDetection().GetEvidence(), ","); got != "a,b,c" {
		t.Errorf("detection evidence %q", got)
	}
	if got := strings.Join(w.GetHead("t").GetTrack().GetEvidence(), ","); got != "d" {
		t.Errorf("track evidence %q", got)
	}
}

// A session as a client sees it, over HTTP/2: open, write, read back.
func TestStreamSessionOverHTTP2(t *testing.T) {
	w := sbWorld()
	mux := http.NewServeMux()
	mux.Handle(_goconnect.NewStreamServiceHandler(w))
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	client := _goconnect.NewStreamServiceClient(srv.Client(), srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sbWrite(t, w, sbFrame("K0"))
	scope := []*pb.StreamScope{{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame}}
	s := client.Open(ctx)
	if err := s.Send(&pb.StreamRequest{Msg: &pb.StreamRequest_Open{Open: &pb.OpenStream{Read: scope, Write: scope}}}); err != nil {
		t.Fatal(err)
	}
	var values []string
	acks := 0
	if m, err := s.Receive(); err != nil || m.GetOpened() == nil {
		t.Fatalf("first response %v %v", m, err)
	}
	if err := s.Send(&pb.StreamRequest{Msg: &pb.StreamRequest_Write{Write: &pb.StreamWriteRequest{Values: []*pb.Entity{sbFrame("P1")}}}}); err != nil {
		t.Fatal(err)
	}
	for len(values) < 2 || acks < 1 {
		m, err := s.Receive()
		if err != nil {
			t.Fatalf("receive: %v", err)
		}
		if a := m.GetAck(); a != nil {
			acks++
			if len(a.Fresh) != 1 {
				t.Errorf("ack %v", a)
			}
		}
		for _, v := range m.GetValues().GetValues() {
			values = append(values, string(v.GetVideoFrame().GetBody()))
		}
	}
	if strings.Join(values, ",") != "K0,P1" {
		t.Errorf("read %v", values)
	}
	_ = s.CloseRequest()
	_ = s.CloseResponse()

	read, err := client.OpenRead(ctx, connect.NewRequest(&pb.OpenStream{Read: scope}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = read.Close() }()
	if !read.Receive() || read.Msg().GetOpened() == nil {
		t.Fatalf("OpenRead: %v", read.Err())
	}
	if !read.Receive() || sbBodies(read.Msg().GetValues().GetValues()) != "K0,P1" {
		t.Fatalf("OpenRead values: %v %v", read.Msg(), read.Err())
	}
}

// A track citing a detection that cites a frame counts against that frame's
// stream: the stream's latency covers the tracker's delay too.
func TestStreamLatencyTransitive(t *testing.T) {
	w := sbWorld()
	at := time.Now().Add(-100 * time.Millisecond)
	sbWrite(t, w, sbAt(sbFrame("K1"), at))
	push := func(e *pb.Entity) {
		t.Helper()
		if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{e}})); err != nil {
			t.Fatal(err)
		}
	}
	push(&pb.Entity{Id: "det1", Detection: &pb.DetectionComponent{Frame: &pb.Reference{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(at)}}})
	latency := func() uint32 {
		w.publishStream("cam")
		st := w.GetHead("cam").GetStream().GetStreams()
		if len(st) != 1 {
			t.Fatalf("stream %v", st)
		}
		return st[0].GetLatencyMs()
	}
	if l := latency(); l < 100 || l >= 400 {
		t.Fatalf("direct latency %d", l)
	}
	time.Sleep(400 * time.Millisecond)
	// two hops: a track of a track of the detection, by evidence
	push(&pb.Entity{Id: "trk1", Track: &pb.TrackComponent{References: []*pb.Reference{{EntityId: "det1"}}}})
	if l := latency(); l < 500 {
		t.Errorf("track latency %d, want >= 500", l)
	}
	time.Sleep(100 * time.Millisecond)
	push(&pb.Entity{Id: "fused", Track: &pb.TrackComponent{Evidence: []string{"trk1"}}})
	if l := latency(); l < 600 {
		t.Errorf("fused latency %d, want >= 600", l)
	}
	// a cycle ends
	push(&pb.Entity{Id: "a", Track: &pb.TrackComponent{Evidence: []string{"b"}}})
	push(&pb.Entity{Id: "b", Track: &pb.TrackComponent{Evidence: []string{"a"}}})
}

// A session that opens while the policy changes never outlives a right it
// lost: it is denied at open, or ended by the recheck.
func TestStreamPolicyRebuildDuringOpen(t *testing.T) {
	allow := func(ok bool) []*pb.PolicyRule {
		if ok {
			return []*pb.PolicyRule{{Action: pb.PolicyAction_PolicyActionAllow}}
		}
		return []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionDeny, Cel: celStr(`is.stream && is.read && change.id == "secret"`)},
			{Action: pb.PolicyAction_PolicyActionAllow},
		}
	}
	w := testWorld(map[string]*pb.Entity{
		"secret":          {Id: "secret"},
		authzPolicyEntity: {Id: authzPolicyEntity, Policy: &pb.PolicyComponent{Rules: allow(true)}},
	})
	w.policyEval = NewPolicyEvaluator(w)
	setRules := func(ok bool) {
		w.l.Lock()
		w.head[authzPolicyEntity].entity.Policy = &pb.PolicyComponent{Rules: allow(ok)}
		w.l.Unlock()
		w.policyEval.Rebuild()
	}
	scope := &pb.StreamScope{EntityId: "secret", Component: pb.EntityComponent_EntityComponentVideoFrame}
	for i := 0; i < 200; i++ {
		setRules(true)
		ctx, end := context.WithCancelCause(sbAs("operator"))
		var sess *sbSession
		var err error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			sess, err = w.openSession(ctx, "test", "", &pb.OpenStream{Read: []*pb.StreamScope{scope}}, end)
		}()
		go func() {
			defer wg.Done()
			setRules(false)
		}()
		wg.Wait()
		if err == nil {
			if ctx.Err() == nil {
				t.Fatalf("round %d: a session opened across a policy change kept a right it lost", i)
			}
			w.closeSession(sess)
		}
		end(nil)
	}
}

// A value that makes no sense as one write is rejected, whole, and nothing
// of the request is written: a component only the engine produces, and a
// sample together with anything else.
func TestWriteRejectsMixedValues(t *testing.T) {
	w := sbWorld()
	r := sbAttach(t, w, false, 0, sbVideoFrame)
	for name, e := range map[string]*pb.Entity{
		"managed only":          {Id: "new", Stream: &pb.StreamComponent{}},
		"managed and label":     {Id: "cam", Stream: &pb.StreamComponent{}, Label: proto.String("x")},
		"two samples":           {Id: "cam", VideoFrame: &pb.VideoFrameComponent{Body: []byte("K1")}, Image: &pb.ImageComponent{}},
		"sample and reconciled": {Id: "cam", VideoFrame: &pb.VideoFrameComponent{Body: []byte("K1")}, Label: proto.String("x")},
	} {
		_, err := w.Write(sbAs("writer"), connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{sbFrame("K0"), e}}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: got %v, want invalid argument", name, err)
		}
	}
	if w.GetHead("new") != nil || w.GetHead("cam").GetLabel() != "" {
		t.Error("a rejected write reached head")
	}
	if vs, _ := r.pop(100); len(vs) != 0 {
		t.Errorf("a rejected write was streamed: %d values", len(vs))
	}
	// a sample with Controller is still one sample
	sbWrite(t, w, &pb.Entity{Id: "cam", VideoFrame: &pb.VideoFrameComponent{Body: []byte("K2")}, Controller: &pb.Controller{}})
}
