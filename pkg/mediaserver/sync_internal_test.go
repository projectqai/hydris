package mediaserver

import (
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A frame is shown with the detections of the analyzed frame nearest to
// it, before or after: a frame counts as analyzed once a detection names
// it; one after counts only within half the interval of analyzed frames,
// one before only within one and a half of it (until the next result is
// due): a frame further from any is shown with none.
// Detections of other entities' or components' frames do not count. The
// delay detections need is the stream's latency_ms plus half the interval.
func TestDetectionsAt(t *testing.T) {
	d := newDetections("cam", pb.EntityComponent_EntityComponentVideoFrame)
	t0 := time.Now()
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	ref := func(entity string, ms int) *pb.Reference {
		return &pb.Reference{EntityId: entity, Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(at(ms))}
	}
	upd := func(e *pb.Entity) { d.apply(&pb.EntityChangeEvent{T: pb.EntityChange_EntityChangeUpdated, Entity: e}) }
	box := func(id string, frame *pb.Reference, x uint32) *pb.Entity {
		return &pb.Entity{Id: id, Detection: &pb.DetectionComponent{Frame: frame, ImageBbox: &pb.ImageBoundingBox{X: x}}}
	}

	if f, b := d.at(at(0)); f != 0 || len(b) != 0 {
		t.Fatalf("nothing analyzed: %d %v", f, b)
	}
	upd(&pb.Entity{Id: "cam", Stream: &pb.StreamComponent{Streams: []*pb.StreamComponent_Stream{
		{Component: pb.EntityComponent_EntityComponentVideoFrame, LatencyMs: proto.Uint32(250)},
	}}})
	// frame 100: two boxes; frame 300: one, the same entity as before;
	// frame 1000, after a pause: one
	upd(box("a", ref("cam", 100), 1))
	withMask := box("b", ref("cam", 100), 2)
	withMask.Detection.ImageMask = &pb.ImageMask{X: 2, Y: 3, Width: 4, Height: 2, Data: []byte{0xf0}}
	upd(withMask)
	if _, b := d.at(at(100)); len(b) != 2 || b[1].Mask == nil || b[1].Mask.Width != 4 || b[1].Mask.Bits[0] != 0xf0 || b[0].Mask != nil {
		t.Fatalf("frame 100: the mask of b is not passed on: %+v", b)
	}
	upd(box("a", ref("cam", 300), 3))
	upd(box("x", ref("other", 250), 9)) // another camera's
	image := ref("cam", 260)
	image.Component = pb.EntityComponent_EntityComponentImage.Enum()
	upd(box("y", image, 9)) // another component's

	check := func(cases []struct {
		ms    int
		frame int
		xs    []uint32
	}) {
		t.Helper()
		for _, c := range cases {
			f, b := d.at(at(c.ms))
			want := int64(0)
			if c.frame > 0 {
				want = at(c.frame).UnixNano()
			}
			if f != want || len(b) != len(c.xs) {
				t.Fatalf("at %dms: frame %d boxes %v, want frame %d boxes %v", c.ms, f, b, c.frame, c.xs)
			}
			for i, x := range c.xs {
				if b[i].X != x {
					t.Fatalf("at %dms: boxes %v, want %v", c.ms, b, c.xs)
				}
			}
		}
	}
	// analyzed every 200ms: one after counts within 100ms, one before within
	// 300ms
	check([]struct {
		ms    int
		frame int
		xs    []uint32
	}{
		{-10, 0, nil},
		{0, 100, []uint32{1, 2}},
		{100, 100, []uint32{1, 2}},
		{199, 100, []uint32{1, 2}},
		{200, 100, []uint32{1, 2}}, // a tie
		{201, 300, []uint32{3}},
		{600, 300, []uint32{3}},
	})
	// a frame shown before the next result could have come (live: now is
	// its fresh) keeps the newest boxes until that result is overdue, by
	// the stream's latency (250ms) after it was due
	d.now = func() time.Time { return at(700) }
	check([]struct {
		ms    int
		frame int
		xs    []uint32
	}{
		{700, 300, []uint32{3}},
	})
	d.now = func() time.Time { return at(851) }
	check([]struct {
		ms    int
		frame int
		xs    []uint32
	}{
		{700, 0, nil}, // overdue: what 300 found may be gone
	})
	// synced frames play once their detections are in: by then, a frame
	// past the next result's due is shown with none
	d.now = func() time.Time { return at(2000) }
	check([]struct {
		ms    int
		frame int
		xs    []uint32
	}{
		{601, 0, nil}, // the next result was due: what 300 found may be gone
		{999, 0, nil},
	})

	// the detections of 300 need it shown 250ms + 100ms after its fresh
	if ok, lat := d.active(); !ok || lat != 350*time.Millisecond+playoutMargin {
		t.Fatalf("active: %v %v", ok, lat)
	}

	// after a pause, the next detections do not show long before their
	// frame (the interval is now the median of 200 and 700ms)
	upd(box("a", ref("cam", 1000), 4))
	check([]struct {
		ms    int
		frame int
		xs    []uint32
	}{
		{649, 300, []uint32{3}},
		{651, 1000, []uint32{4}},
	})

	if _, lat := d.active(); lat != 600*time.Millisecond+playoutMargin {
		t.Fatalf("active: %v", lat)
	}
	d.apply(&pb.EntityChangeEvent{T: pb.EntityChange_EntityChangeUnobserved, Entity: &pb.Entity{Id: "cam"}})
	if _, lat := d.active(); lat != 350*time.Millisecond+playoutMargin {
		t.Fatalf("the latency of a camera gone counts: %v", lat)
	}
}

// A stream counts as analyzed while detections name its frames, or while
// a detector takes its frames, finding nothing.
func TestDetectionsActiveWhileAnalyzing(t *testing.T) {
	d := newDetections("cam", pb.EntityComponent_EntityComponentVideoFrame)
	if ok, _ := d.active(); ok {
		t.Fatal("active with nothing analyzed and no detector")
	}
	grabbing := false
	d.analyzing = func() bool { return grabbing }
	if ok, _ := d.active(); ok {
		t.Fatal("active with no detector")
	}
	grabbing = true
	if ok, _ := d.active(); !ok {
		t.Fatal("not active while a detector takes frames")
	}
}

// A live track's RTP time follows its own frames' fresh, never goes back,
// and carries on from the last frame sent after a mode change.
func TestTrackClock(t *testing.T) {
	sub := &subscription{}
	c := &trackClock{}
	t0 := time.Now()
	a := c.at(sub, t0)
	sub.lastTS, sub.sentTS = a, true
	if b := c.at(sub, t0.Add(time.Second)); b-a != h264Clock {
		t.Fatalf("a second later: %d ticks, want %d", b-a, h264Clock)
	}
	sub.lastTS = a + h264Clock
	if b := c.at(sub, t0.Add(-time.Second)); b != sub.lastTS {
		t.Fatalf("an older frame went back: %d, want %d", b, sub.lastTS)
	}
	c2 := &trackClock{}
	if b := c2.at(sub, t0.Add(time.Hour)); b != sub.lastTS+h264Clock/30 {
		t.Fatalf("a new clock does not carry on: %d", b-sub.lastTS)
	}
}

// A synced frame goes out when it is due, at the playout delay every synced
// subscription of the session plays at, even when its own detections are
// in sooner: so the session's cameras show the same instant.
func TestWaitDetectionsUntilDue(t *testing.T) {
	s := testSession(newPlayout())
	s.delay.delay.Store(int64(200 * time.Millisecond))
	sub := &subscription{dets: newDetections("cam", pb.EntityComponent_EntityComponentVideoFrame)}
	accepted := time.Now()
	go func() {
		time.Sleep(30 * time.Millisecond)
		sub.dets.mu.Lock()
		sub.dets.mark(accepted.UnixNano())
		sub.dets.mu.Unlock()
	}()
	start := time.Now()
	if _, ok := waitDetections(t.Context(), sub.dets, s.delay, accepted); !ok {
		t.Fatal("ended")
	}
	if d := time.Since(start); d < 180*time.Millisecond || d > 400*time.Millisecond {
		t.Fatalf("waited %s, want the 200ms until it is due, not the 30ms until its detections were in", d)
	}

	// a frame no detector will analyze goes when due as well
	s.delay.delay.Store(int64(100 * time.Millisecond))
	start = time.Now()
	waitDetections(t.Context(), sub.dets, s.delay, time.Now().Add(time.Millisecond))
	if d := time.Since(start); d < 80*time.Millisecond || d > 400*time.Millisecond {
		t.Fatalf("an unanalyzed frame waited %s, want the 100ms delay", d)
	}
}

// A detector that keeps up with the stream analyzes every frame, which is
// shown with its own detections: no frame waits for a later one's.
func TestActiveEveryFrameAnalyzed(t *testing.T) {
	d := newDetections("cam", pb.EntityComponent_EntityComponentVideoFrame)
	d.latency = 40 * time.Millisecond
	period := 16 * time.Millisecond
	base := time.Unix(1000, 0)
	for i := range 10 {
		d.frame(base.Add(time.Duration(i) * period))
	}
	d.interval = period
	if _, lat := d.active(); lat != 40*time.Millisecond+playoutMargin {
		t.Fatalf("every frame analyzed: %v, want 40ms", lat)
	}
	// every third frame: the two between show the nearest analyzed one,
	// one frame later at most
	d.interval = 3 * period
	if _, lat := d.active(); lat != 40*time.Millisecond+playoutMargin+period {
		t.Fatalf("every third frame: %v, want %v", lat, 40*time.Millisecond+playoutMargin+period)
	}
}

// Once enough frames were analyzed, a frame is held for as long as its
// detections took to reach the media server of late (their 99th
// percentile and a small margin), not for the engine's latency and a
// margin for the way here. Boxes after a frame's first do not count.
func TestActiveByArrival(t *testing.T) {
	d := newDetections("cam", pb.EntityComponent_EntityComponentVideoFrame)
	d.latency = 47 * time.Millisecond
	now := time.Unix(1000, 0)
	d.now = func() time.Time { return now }
	period := 16 * time.Millisecond
	frameOf := func(fresh time.Time) *pb.Reference {
		return &pb.Reference{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(fresh)}
	}
	det := func(id string, fresh time.Time) *pb.EntityChangeEvent {
		return &pb.EntityChangeEvent{T: pb.EntityChange_EntityChangeUpdated, Entity: &pb.Entity{
			Id: id, Detection: &pb.DetectionComponent{Frame: frameOf(fresh), ImageBbox: &pb.ImageBoundingBox{}},
		}}
	}
	for i := range arrivalMin - 1 {
		fresh := now.Add(-44 * time.Millisecond)
		d.frame(fresh)
		d.apply(det("a", fresh))
		now = now.Add(period)
		d.apply(det("b", fresh)) // the frame's second box, later: not counted
		if i == 0 {
			d.interval = period
		}
	}
	if _, lat := d.active(); lat != 47*time.Millisecond+playoutMargin {
		t.Fatalf("too few arrivals yet: %v, want the engine's latency and margin", lat)
	}
	for range 100 {
		fresh := now.Add(-44 * time.Millisecond)
		d.frame(fresh)
		d.apply(det("a", fresh))
		now = now.Add(period)
	}
	if _, lat := d.active(); lat != 44*time.Millisecond+arrivalMargin {
		t.Fatalf("by arrival: %v, want %v", lat, 44*time.Millisecond+arrivalMargin)
	}
	// arrivals older than the window are forgotten
	now = now.Add(arrivalWindow + time.Second)
	if _, lat := d.active(); lat != 47*time.Millisecond+playoutMargin {
		t.Fatalf("stale arrivals: %v", lat)
	}
}
