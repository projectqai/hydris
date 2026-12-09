package history

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Past its last message a recording's state is kept for any later instant:
// a seek back and forth past its end does not read it again.
func TestStatePastEndKept(t *testing.T) {
	w := startWorld(t, startNode(t), Options{})
	w.set(track("a", 1))
	w.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	w.set(track("a", 2))
	w.r.Flush()
	rec := w.r.snapshotRecs()[0]
	_, last := w.r.span(w.r.snapshotRecs(), Fresh)

	later := last + uint64(time.Hour)
	if got := state(t, w.r, later); got["a"] != 2 {
		t.Fatalf("an hour past the end: %v", got)
	}
	if rec.cache(Fresh).at != last {
		t.Fatalf("the state is at %d, not the end %d", rec.cache(Fresh).at, last)
	}
	// earlier, still past the end: the state in hand, as it is
	kept := rec.cache(Fresh).state
	if got := state(t, w.r, last+uint64(time.Minute)); got["a"] != 2 {
		t.Fatalf("a minute past the end: %v", got)
	}
	if len(kept) == 0 {
		t.Fatal("no state kept")
	}
	if !sameMap(kept, rec.cache(Fresh).state) {
		t.Error("the state was built again")
	}
}

// A seek abandoned while the changes are read leaves no state half
// applied: the next seek builds it whole.
func TestStateAbandonedNotKept(t *testing.T) {
	w := startWorld(t, startNode(t), Options{})
	w.set(track("a", 1))
	w.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	t0 := mark()
	w.set(track("a", 2))
	t1 := mark()
	w.set(track("a", 3))
	w.r.Flush()

	if got := state(t, w.r, t0); got["a"] != 1 {
		t.Fatalf("at t0: %v", got)
	}
	// on from t0, abandoned while reading
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := w.r.LatestAt(ctx, t1, Fresh); err == nil {
		t.Fatal("an abandoned seek answered")
	}
	if got := state(t, w.r, t1); got["a"] != 2 {
		t.Errorf("at t1 after an abandoned seek: %v", got)
	}
}

// sameMap: the same map, not an equal one.
func sameMap[K comparable, V any](a, b map[K]V) bool {
	if len(a) != len(b) {
		return false
	}
	const k = "\x00probe"
	var zero V
	ka, ok := any(k).(K)
	if !ok {
		return false
	}
	a[ka] = zero
	_, in := b[ka]
	delete(a, ka)
	return in
}

// Chunks larger than wholeChunk are read a run of records at a time:
// frames between compressed changes, the changes decoded with those before
// them, of the file being written and once it is sealed.
func TestLargeChunks(t *testing.T) {
	w := startWorld(t, startNode(t), Options{Compress: true})
	w.set(track("a", 0))
	w.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	const n = 40
	var want []string
	var at []uint64
	for i := range n {
		body := strings.Repeat(string(rune('a'+i%26)), 300<<10) + strconv.Itoa(i)
		publishFrame(t, w.r, "cam.1", vf, time.Now(), true, body)
		want = append(want, body)
		w.set(track("a", float64(i+1)))
		at = append(at, mark())
	}
	w.r.Flush()

	check := func(when string) {
		t.Helper()
		got := readJoined(t, w.r, "cam.1", vf, 0, false)
		if len(got) != n {
			t.Fatalf("%s: %d frames, want %d", when, len(got), n)
		}
		for i, rec := range got {
			if bodyOf(rec.Frame) != want[i] {
				t.Fatalf("%s: frame %d differs", when, i)
			}
		}
		// backwards, so each is built from the keyframe
		for i := n - 1; i >= 0; i -= 7 {
			if got := state(t, w.r, at[i]); got["a"] != float64(i+1) {
				t.Fatalf("%s: at %d: %v", when, i, got)
			}
		}
		var changes int
		w.r.Changes(context.Background(), 0, ^uint64(0), Fresh, func(*pb.EntityChangeEvent) bool { changes++; return true })
		if changes < n {
			t.Fatalf("%s: %d changes, want %d or more", when, changes, n)
		}
		// a reader that stops early
		seen := 0
		if err := w.r.ReadFrames(context.Background(), "cam.1", vf, 0, ^uint64(0), false, Accepted, 0, func(*Recorded) bool {
			seen++
			return seen < 3
		}); err != nil || seen != 3 {
			t.Fatalf("%s: stopped after %d: %v", when, seen, err)
		}
	}
	check("written")
	big := false
	for _, f := range w.r.snapshotRecs()[0].snapshotFiles() {
		ix, err := w.r.fileIndex(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range ix.chunks {
			big = big || c.recordsLen > wholeChunk
		}
	}
	if !big {
		t.Fatal("no chunk larger than wholeChunk")
	}
	w.r.requestKeyframe() // seals the file
	time.Sleep(50 * time.Millisecond)
	w.r.Flush()
	check("sealed")
}

// forEachChange reads of a batch what decoding it whole would give.
func TestForEachChange(t *testing.T) {
	b := &pb.EntityChangeBatch{Events: []*pb.EntityChangeEvent{
		{Entity: track("a", 1), T: pb.EntityChange_EntityChangeUpdated, Now: timestamppb.Now()},
		{T: pb.EntityChange_EntityChangeHeartbeat},
		{Entity: &pb.Entity{Id: "b"}, T: pb.EntityChange_EntityChangeExpired},
		{Entity: &pb.Entity{Label: proto.String("no id")}, T: pb.EntityChange_EntityChangeUpdated},
	}}
	data, err := proto.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	forEachChange(data, func(change pb.EntityChange, id string, entity []byte) {
		var e pb.Entity
		if err := proto.Unmarshal(entity, &e); err != nil || e.GetId() != id {
			t.Errorf("%q: decodes to %q: %v", id, e.GetId(), err)
		}
		got = append(got, change.String()+":"+id)
	})
	want := "EntityChangeUpdated:a EntityChangeExpired:b EntityChangeUpdated:"
	if strings.Join(got, " ") != want {
		t.Errorf("got %q, want %q", strings.Join(got, " "), want)
	}
	// cut short: what parses, and no more
	forEachChange(data[:len(data)-3], func(pb.EntityChange, string, []byte) {})
}

// The index cache lets the least recently used go first, by size.
func TestIndexCache(t *testing.T) {
	sized := func(entries int) *fileIndex {
		ix := newFileIndex("")
		ix.chunks = []*chunkInfo{{index: map[uint16][]indexEntry{1: make([]indexEntry, entries)}}}
		return ix
	}
	per := cachedIndexBytes / 4
	var c indexCache
	for _, p := range []string{"a", "b", "c"} {
		c.put(p, sized(per/16))
	}
	if c.get("a") == nil {
		t.Fatal("a is let go")
	}
	c.put("d", sized(per/16)) // over the bound: b, used least recently, goes
	if c.get("b") != nil || c.get("a") == nil || c.get("c") == nil || c.get("d") == nil {
		t.Errorf("kept: a %v b %v c %v d %v", c.get("a") != nil, c.get("b") != nil, c.get("c") != nil, c.get("d") != nil)
	}
	c.put("huge", sized(cachedIndexBytes/8))
	if c.get("huge") == nil || c.lru.Len() != 1 {
		t.Errorf("one larger than the bound: %d kept", c.lru.Len())
	}
	c.forget("huge")
	if c.lru.Len() != 0 || c.bytes != 0 {
		t.Errorf("after forget: %d, %d bytes", c.lru.Len(), c.bytes)
	}
}
