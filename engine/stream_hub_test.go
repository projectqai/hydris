package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

func sbRetained(w *WorldServer, k sbKey) int {
	h := w.sb()
	h.mu.Lock()
	st := h.streams[k]
	h.mu.Unlock()
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.kept)
}

// What all streams retain together is capped: the streams written longest
// ago lose what they retain first.
func TestStreamRetentionCap(t *testing.T) {
	w := sbWorld()
	frame := func(id string) *pb.Entity {
		return &pb.Entity{Id: id, VideoFrame: &pb.VideoFrameComponent{Body: make([]byte, 1000), Keyframe: proto.Bool(true)}}
	}
	size := int64(proto.Size(sbAt(frame("a"), time.Now())))
	w.SetStreamRetention(2*size + size/2) // two streams' worth
	for _, id := range []string{"a", "b", "c"} {
		sbWrite(t, w, frame(id))
		time.Sleep(2 * time.Millisecond) // written in this order
	}
	got := map[string]int{}
	for _, id := range []string{"a", "b", "c"} {
		got[id] = sbRetained(w, sbKey{id, videoFrameNum})
	}
	if got["a"] != 0 || got["b"] != 1 || got["c"] != 1 {
		t.Errorf("retained %v, want the oldest (a) evicted", got)
	}
	if r := w.sb().retained.Load(); r > 2*size+size/2 {
		t.Errorf("retained %d bytes, over the cap", r)
	}
}

// A stream nobody reads or writes is forgotten, with what it retains; so
// are an entity's streams when it expires, and all of them on a reset.
func TestStreamForgotten(t *testing.T) {
	w := sbWorld()
	sbWrite(t, w, sbFrame("K1"))
	h := w.sb()
	if sbRetained(w, sbVideoFrame) != 1 || h.retained.Load() == 0 {
		t.Fatal("nothing retained")
	}
	h.sweep(time.Now()) // just written: kept
	if sbRetained(w, sbVideoFrame) != 1 {
		t.Fatal("forgotten while fresh")
	}
	// a reader keeps it
	r := sbAttach(t, w, true, 0, sbVideoFrame)
	h.sweep(time.Now().Add(2 * sbIdle))
	if sbRetained(w, sbVideoFrame) != 1 {
		t.Fatal("forgotten while read")
	}
	w.detach(r)
	h.sweep(time.Now().Add(2 * sbIdle))
	if sbRetained(w, sbVideoFrame) != 0 || h.retained.Load() != 0 {
		t.Errorf("an idle stream kept %d values, %d bytes", sbRetained(w, sbVideoFrame), h.retained.Load())
	}

	// expiry
	sbWrite(t, w, sbFrame("K2"))
	w.l.Lock()
	w.expireEntity(context.Background(), "cam", w.head["cam"])
	w.l.Unlock()
	if sbRetained(w, sbVideoFrame) != 0 || h.retained.Load() != 0 {
		t.Error("an expired entity's stream retained")
	}

	// reset: readers stay and get what comes after
	sbWrite(t, w, sbFrame("K3"))
	r2 := sbAttach(t, w, true, 0, sbVideoFrame)
	h.reset()
	if sbRetained(w, sbVideoFrame) != 0 || h.retained.Load() != 0 {
		t.Error("retained after a reset")
	}
	sbWrite(t, w, sbFrame("K4"))
	if s, _ := sbPop(r2); s != "K4" {
		t.Errorf("a reader after the reset got %q", s)
	}
	// a write after it is not a duplicate of one before
	if sbRetained(w, sbVideoFrame) != 1 {
		t.Error("not retained after the reset")
	}
}

// Streams are written in parallel, each in order, and a reader that
// attaches meanwhile gets each sample once: either retained or offered.
func TestStreamParallelWriters(t *testing.T) {
	w := sbWorld()
	const streams, frames = 8, 200
	var wg sync.WaitGroup
	readers := make([]*sbReader, streams)
	for i := range streams {
		id := fmt.Sprintf("cam%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range frames {
				body := fmt.Sprintf("K%d", j)
				if _, err := w.Write(sbAs("writer"), connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{
					{Id: id, VideoFrame: &pb.VideoFrameComponent{Body: []byte(body), Keyframe: proto.Bool(j%10 == 0)}},
				}})); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		// attached while its stream is written
		readers[i] = sbAttach(t, w, false, frames*2, sbKey{id, videoFrameNum})
	}
	wg.Wait()
	for i, r := range readers {
		values, missed := r.pop(frames * 2)
		seen := map[string]bool{}
		last := -1
		for _, v := range values {
			var j int
			if _, err := fmt.Sscanf(string(v.GetVideoFrame().GetBody()), "K%d", &j); err != nil {
				t.Fatalf("cam%d: body %q: %v", i, v.GetVideoFrame().GetBody(), err)
			}
			if seen[string(v.GetVideoFrame().GetBody())] {
				t.Errorf("cam%d: %d twice", i, j)
			}
			seen[string(v.GetVideoFrame().GetBody())] = true
			if j <= last {
				t.Errorf("cam%d: %d after %d", i, j, last)
			}
			last = j
		}
		if missed != 0 || last != frames-1 {
			t.Errorf("cam%d: missed %d, last %d", i, missed, last)
		}
	}
}

// StreamComponent changes reach watchers, not the history: a stream's
// readers and last sample are volatile, and recording them would record
// the whole entity again every second.
func TestStreamComponentNotRecorded(t *testing.T) {
	w := sbWorld()
	var recorded atomic.Int32
	w.bus.SetTap(func(id string, _ *pb.Entity, _ pb.EntityChange) {
		if id == "cam" {
			recorded.Add(1)
		}
	})
	r, err := w.attach([]sbKey{sbVideoFrame}, "viewer", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.detach(r)
	w.publishStream("cam")
	if w.GetHead("cam").GetStream() == nil {
		t.Fatal("no StreamComponent in head")
	}
	sbWrite(t, w, sbFrame("P1")) // not a preview: no keyframe
	w.publishStream("cam")
	if n := recorded.Load(); n != 0 {
		t.Errorf("recorded %d StreamComponent changes", n)
	}
	// a real change is recorded
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{{Id: "cam", Label: proto.String("x")}}})); err != nil {
		t.Fatal(err)
	}
	if recorded.Load() != 1 {
		t.Errorf("a label change recorded %d times", recorded.Load())
	}
}

// A sample with Controller set (who wrote it) takes no world lock: Controller
// is not a component reconciled into head.
func TestStreamSampleWithControllerWithoutWorldLock(t *testing.T) {
	w := sbWorld()
	r := sbAttach(t, w, true, 0, sbVideoFrame)
	w.l.Lock()
	done := make(chan error, 1)
	go func() {
		e := sbFrame("P1")
		e.Controller = &pb.Controller{Id: proto.String("cam.driver")}
		_, err := w.Write(sbAs("writer"), connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{e}}))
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
		t.Fatal("a sample with Controller waited for the world lock")
	}
	if s, _ := sbPop(r); s != "P1" {
		t.Errorf("delivered %q", s)
	}
}

// A reader that opens before its entity exists is listed once the entity
// appears, so that its producer starts.
func TestStreamReaderBeforeEntity(t *testing.T) {
	w := testWorld(map[string]*pb.Entity{})
	k := sbKey{"late", videoFrameNum}
	r, err := w.attach([]sbKey{k}, "viewer", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.detach(r)
	w.publishStream("late")
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{{Id: "late", Label: proto.String("cam")}}})); err != nil {
		t.Fatal(err)
	}
	waitReaders(t, w, "late", "viewer")

	// it expires and comes back, or the world is reset: listed again
	w.l.Lock()
	es := w.head["late"]
	w.expireEntity(context.Background(), "late", es)
	w.l.Unlock()
	if w.GetHead("late") != nil {
		t.Fatal("still in head after expiry")
	}
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{{Id: "late", Label: proto.String("cam")}}})); err != nil {
		t.Fatal(err)
	}
	waitReaders(t, w, "late", "viewer")
}

// waitReaders waits until the entity's StreamComponent in head lists reader.
func waitReaders(t *testing.T, w *WorldServer, entity, reader string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range w.GetHead(entity).GetStream().GetStreams() {
			if slices.Contains(st.GetReaders(), reader) {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s: reader %s never listed in its StreamComponent: %v", entity, reader, w.GetHead(entity).GetStream())
}
