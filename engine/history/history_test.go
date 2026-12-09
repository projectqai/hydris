package history

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projectqai/hydris/pkg/missionpkg"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// world is a stand-in for the engine's head: Record is called under its
// lock, as the bus tap is, and Snapshot emits it under the same lock.
type world struct {
	mu   sync.RWMutex
	head map[string]*pb.Entity
	r    *Recorder
}

func (w *world) set(e *pb.Entity) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.head[e.Id] = e
	w.r.Record(e.Id, e, pb.EntityChange_EntityChangeUpdated)
}

func (w *world) expire(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.head[id]
	delete(w.head, id)
	w.r.Record(id, e, pb.EntityChange_EntityChangeExpired)
}

func (w *world) snapshot(record func(marshal func(now time.Time) ([]byte, error))) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	record(func(now time.Time) ([]byte, error) {
		b := &pb.EntityChangeBatch{}
		for _, e := range w.head {
			b.Events = append(b.Events, &pb.EntityChangeEvent{Entity: e, T: pb.EntityChange_EntityChangeUpdated, Now: timestamppb.New(now)})
		}
		return proto.Marshal(b)
	})
}

// startNode is the directory a recorder keeps its recordings in.
func startNode(t *testing.T) string { return t.TempDir() }

func startWorld(t *testing.T, dir string, o Options) *world {
	t.Helper()
	w := &world{head: map[string]*pb.Entity{}}
	o.Dir, o.Snapshot = dir, w.snapshot
	if o.KeyframeInterval == 0 {
		o.KeyframeInterval = time.Hour
	}
	r, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	w.r = r
	stop := make(chan struct{})
	go r.Run(stop)
	t.Cleanup(func() { close(stop); <-r.Done() })
	return w
}

func track(id string, lat float64) *pb.Entity {
	return &pb.Entity{Id: id, Label: proto.String(id), Track: &pb.TrackComponent{}, Geo: &pb.GeoSpatialComponent{Latitude: lat}}
}

// mark returns a time between what was recorded before and after it.
func mark() uint64 {
	time.Sleep(2 * time.Millisecond)
	t := nowNS()
	time.Sleep(2 * time.Millisecond)
	return t
}

func state(t *testing.T, r *Recorder, at uint64) map[string]float64 {
	t.Helper()
	ents, _, err := r.LatestAt(context.Background(), at, Fresh)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, e := range ents {
		out[e.Id] = e.GetGeo().GetLatitude()
	}
	return out
}

func TestLatestAtChangesHistogram(t *testing.T) {
	w := startWorld(t, startNode(t), Options{})
	w.set(track("a", 1))
	w.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond) // the keyframe holds a
	t0 := mark()
	w.set(track("a", 2))
	w.set(track("b", 10))
	t1 := mark()
	w.expire("a")
	t2 := mark()
	w.r.Flush()

	if got := state(t, w.r, t0); len(got) != 1 || got["a"] != 1 {
		t.Errorf("at t0: %v", got)
	}
	if got := state(t, w.r, t1); len(got) != 2 || got["a"] != 2 || got["b"] != 10 {
		t.Errorf("at t1: %v", got)
	}
	// backwards (cache rebuilt), then forwards again (cache continued)
	if got := state(t, w.r, t0); got["a"] != 1 {
		t.Errorf("at t0 again: %v", got)
	}
	if got := state(t, w.r, t2); len(got) != 1 || got["b"] != 10 {
		t.Errorf("at t2: %v", got)
	}

	var ids []string
	w.r.Changes(context.Background(), t0, t2, Accepted, func(ev *pb.EntityChangeEvent) bool {
		ids = append(ids, ev.GetEntity().GetId()+":"+ev.T.String())
		return true
	})
	if strings.Join(ids, ",") != "a:EntityChangeUpdated,b:EntityChangeUpdated,a:EntityChangeExpired" {
		t.Errorf("changes: %v", ids)
	}

	buckets, events, _ := w.r.Histogram(t0-uint64(time.Minute), t2+uint64(time.Minute), 0, Fresh)
	var changes uint32
	for _, b := range buckets {
		changes += b.Changes
	}
	if changes != 4 {
		t.Errorf("histogram counts %d changes, want 4", changes)
	}
	kinds := map[pb.HistoryEventKind]int{}
	for _, e := range events {
		kinds[e.Kind]++
	}
	if kinds[pb.HistoryEventKind_HistoryEventKindTrackNew] != 2 || kinds[pb.HistoryEventKind_HistoryEventKindTrackLost] != 1 {
		t.Errorf("markers: %v", events)
	}
}

func TestHistogramAffiliation(t *testing.T) {
	w := startWorld(t, startNode(t), Options{})
	t0 := mark()
	friend := track("f", 1)
	friend.Classification = &pb.ClassificationComponent{Identity: pb.ClassificationIdentity_ClassificationIdentityFriend.Enum()} //nolint:staticcheck // the identity counted
	w.set(friend)
	w.set(friend)
	hostile := track("h", 2)
	hostile.Symbol = &pb.SymbolComponent{MilStd2525C: "SHGP-----------"}
	w.set(hostile)
	w.set(track("n", 3)) // no affiliation
	t1 := mark()
	w.r.Flush()

	buckets, _, _ := w.r.Histogram(t0-uint64(time.Minute), t1+uint64(time.Minute), 0, Fresh)
	var changes uint32
	sum := &pb.HistoryAffiliationCounts{}
	for _, b := range buckets {
		changes += b.Changes
		if b.Affiliation != nil {
			addAffiliations(sum, b.Affiliation)
		}
	}
	// the friend changed twice and counts once
	if changes != 4 || sum.GetFriend() != 1 || sum.GetHostile() != 1 || sum.GetUnknown() != 0 {
		t.Errorf("changes %d, by affiliation %v", changes, sum)
	}
}

// test components: video frames, and a sampled component without keyframes
const (
	vf = int32(pb.EntityComponent_EntityComponentVideoFrame)
	wf = int32(pb.EntityComponent_EntityComponentAudioFrame)
)

// publishFrame records a sample as the stream hub hands it over, its fresh
// at
func publishFrame(t *testing.T, r *Recorder, entity string, component int32, at time.Time, key bool, body string) {
	t.Helper()
	e := &pb.Entity{Id: entity, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(at)}}
	if component == vf {
		e.VideoFrame = &pb.VideoFrameComponent{Body: []byte(body), Keyframe: proto.Bool(key)}
	} else {
		e.AudioFrame = &pb.AudioFrameComponent{Data: []byte(body)}
	}
	data, _ := SampleEvent(e, at)
	r.RecordSample(e, component, at, data)
}

// bodyOf is what publishFrame carried
func bodyOf(e *pb.Entity) string {
	if v := e.GetVideoFrame(); v != nil {
		return string(v.GetBody())
	}
	return string(e.GetAudioFrame().GetData())
}

func init() { settleDefault = 50 * time.Millisecond }

func readJoined(t *testing.T, r *Recorder, entity string, component int32, from uint64, keyframe bool) []*Recorded {
	t.Helper()
	time.Sleep(2 * settleDefault) // the last frames' detections could still come before
	var out []*Recorded
	if err := r.ReadFrames(context.Background(), entity, component, from, ^uint64(0), keyframe, Fresh, 0, func(rec *Recorded) bool {
		out = append(out, rec)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func readFrames(t *testing.T, r *Recorder, entity string, component int32, from uint64, keyframe bool) string {
	t.Helper()
	var bodies []string
	for _, rec := range readJoined(t, r, entity, component, from, keyframe) {
		bodies = append(bodies, bodyOf(rec.Frame))
	}
	return strings.Join(bodies, ",")
}

func TestFrames(t *testing.T) {
	n := startNode(t)
	w := startWorld(t, n, Options{})
	var at []time.Time
	for i, b := range []string{"K1", "P1", "P2", "K2", "P3"} {
		now := time.Now()
		at = append(at, now)
		publishFrame(t, w.r, "cam.1", vf, now, b[0] == 'K', b)
		publishFrame(t, w.r, "cam.1", wf, now, true, "k"+string(rune('0'+i)))
		time.Sleep(2 * time.Millisecond)
	}
	w.r.Flush()

	if got := readFrames(t, w.r, "cam.1", vf, 0, false); got != "K1,P1,P2,K2,P3" {
		t.Errorf("all: %q", got)
	}
	from := uint64(at[2].UnixNano())
	if got := readFrames(t, w.r, "cam.1", vf, from, false); got != "P2,K2,P3" {
		t.Errorf("from P2: %q", got)
	}
	if got := readFrames(t, w.r, "cam.1", vf, from, true); got != "K1,P1,P2,K2,P3" {
		t.Errorf("from the keyframe before P2: %q", got)
	}
	if got := readFrames(t, w.r, "cam.1", wf, from, false); got != "k2,k3,k4" {
		t.Errorf("another topic: %q", got)
	}

	// paused: nothing is captured
	w.r.SetPaused(true)
	publishFrame(t, w.r, "cam.1", vf, time.Now(), true, "K3")
	w.r.Flush()
	w.r.SetPaused(false)
	if got := readFrames(t, w.r, "cam.1", vf, 0, false); got != "K1,P1,P2,K2,P3" {
		t.Errorf("after a pause: %q", got)
	}
}

// Each frame comes with exactly the detections citing it; frames whose
// detections may still come are held back.
func TestFramesWithDetections(t *testing.T) {
	n := startNode(t)
	w := startWorld(t, n, Options{})
	var at []time.Time
	for _, b := range []string{"K1", "P1", "P2", "P3"} {
		now := time.Now()
		at = append(at, now)
		publishFrame(t, w.r, "cam", vf, now, b[0] == 'K', b)
		time.Sleep(2 * time.Millisecond)
	}
	ref := func(i int) *pb.Reference {
		return &pb.Reference{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(at[i])}
	}
	det := func(id string, i int) *pb.Entity {
		return &pb.Entity{Id: id, Detection: &pb.DetectionComponent{Frame: ref(i)}}
	}
	// frame 0: two detections; frame 1: nothing; frame 2: one, updated
	// for the same frame. Another camera's detection of the same instant
	// is not this camera's.
	w.set(det("d1", 0))
	w.set(det("d2", 0))
	w.set(det("d3", 2))
	moved := det("d3", 2)
	moved.Label = proto.String("moved")
	w.set(moved)
	other := det("x", 0)
	other.Detection.Frame.EntityId = "othercam"
	w.set(other)
	w.r.Flush()

	got := readJoined(t, w.r, "cam", vf, 0, false)
	if len(got) != 4 {
		t.Fatalf("%d frames", len(got))
	}
	ids := func(rec *Recorded) string {
		var s []string
		for _, e := range rec.Detections {
			s = append(s, e.GetId()+e.GetLabel())
		}
		return strings.Join(s, ",")
	}
	for i, want := range []string{"d1,d2", "", "d3moved", ""} {
		if ids(got[i]) != want {
			t.Errorf("frame %d: detections %q, want %q", i, ids(got[i]), want)
		}
	}

	// a frame just written waits for its detections
	publishFrame(t, w.r, "cam", vf, time.Now(), true, "K2")
	w.r.Flush()
	var bodies []string
	if err := w.r.ReadFrames(context.Background(), "cam", vf, 0, ^uint64(0), false, Fresh, 0, func(rec *Recorded) bool {
		bodies = append(bodies, bodyOf(rec.Frame))
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(bodies, ",") != "K1,P1,P2,P3" {
		t.Errorf("right after the frame: %v, want it held back", bodies)
	}
}

// A detection citing a span of samples (its references, from and until)
// is joined to every sample whose fresh lies in it, and only to those; two
// detections' spans may overlap. A detection updated to cite another span
// leaves the first.
func TestFramesWithSpans(t *testing.T) {
	n := startNode(t)
	w := startWorld(t, n, Options{})
	var at []time.Time
	for i := range 6 {
		now := time.Now()
		at = append(at, now)
		publishFrame(t, w.r, "mic", vf, now, true, fmt.Sprint("F", i))
		time.Sleep(2 * time.Millisecond)
	}
	spanOf := func(a, b int) *pb.Reference {
		return &pb.Reference{EntityId: "mic", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(),
			From: timestamppb.New(at[a]), Until: timestamppb.New(at[b])}
	}
	det := func(id string, refs ...*pb.Reference) *pb.Entity {
		return &pb.Entity{Id: id, Detection: &pb.DetectionComponent{References: refs}}
	}
	w.set(det("a", spanOf(0, 2)))
	w.set(det("b", spanOf(1, 3)))
	w.set(det("c", spanOf(0, 1)))
	w.set(det("c", spanOf(4, 5))) // moved
	other := det("x", spanOf(0, 5))
	other.Detection.References[0].EntityId = "othermic"
	w.set(other)
	w.r.Flush()

	got := readJoined(t, w.r, "mic", vf, 0, false)
	if len(got) != 6 {
		t.Fatalf("%d frames", len(got))
	}
	for i, want := range []string{"a", "a,b", "a,b", "b", "c", "c"} {
		var ids []string
		for _, e := range got[i].Detections {
			ids = append(ids, e.GetId())
		}
		if strings.Join(ids, ",") != want {
			t.Errorf("frame %d: cited by %q, want %q", i, strings.Join(ids, ","), want)
		}
	}
}

type lastWins struct{}

func (lastWins) Merge(vs []*pb.Entity) *pb.Entity { return vs[len(vs)-1] }

// exportMCAP exports a history as a pack does.
func exportMCAP(t *testing.T, r *Recorder) []byte { return exportWith(t, r, ExportOptions{}) }

// exportWith exports a history with options.
func exportWith(t *testing.T, r *Recorder, o ExportOptions) []byte {
	t.Helper()
	var buf bytes.Buffer
	var chans []missionpkg.Channel
	for _, c := range Channels() {
		chans = append(chans, missionpkg.Channel{Topic: c.Topic, Schema: c.Schema})
	}
	p := missionpkg.NewMCAPPacker(&buf, time.Now(), chans, map[string]string{"node": "test", "recording": r.LocalID()})
	if err := r.Export(context.Background(), p, o); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func importMCAP(t *testing.T, r *Recorder, replace bool, files ...[]byte) ImportStats {
	t.Helper()
	var rds []io.Reader
	for _, f := range files {
		rds = append(rds, bytes.NewReader(f))
	}
	st, err := r.Import(context.Background(), rds, ImportOptions{Replace: replace})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestExportImportMerge(t *testing.T) {
	na := startNode(t)
	a := startWorld(t, na, Options{Node: "a"})
	a.set(track("from.a", 1))
	a.set(track("shared", 1))
	a.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	publishFrame(t, a.r, "cam", vf, time.Now(), true, "fa")
	a.r.Flush()
	ta := mark()
	file := exportMCAP(t, a.r)

	b := startWorld(t, startNode(t), Options{Node: "b", Merger: lastWins{}})
	b.set(track("from.b", 2))
	b.set(track("shared", 2))
	b.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	tb := mark()

	st := importMCAP(t, b.r, false, file)
	if st.Messages == 0 || st.Frames != 1 {
		t.Errorf("import stats %+v", st)
	}
	got := state(t, b.r, max(ta, tb))
	if len(got) != 3 || got["from.a"] != 1 || got["from.b"] != 2 || got["shared"] != 2 {
		t.Errorf("merged state %v", got)
	}
	if got := readFrames(t, b.r, "cam", vf, 0, false); got != "fa" {
		t.Errorf("imported frames %q", got)
	}
	// the same again: held twice, read once
	importMCAP(t, b.r, false, file)
	if got := readFrames(t, b.r, "cam", vf, 0, false); got != "fa" {
		t.Errorf("frames after importing twice %q", got)
	}
	if st := b.r.Stats(); st.Segments != 2 {
		t.Errorf("%d recordings after importing twice, want 2", st.Segments)
	}
	if got := state(t, b.r, max(ta, tb)); len(got) != 3 || got["shared"] != 2 {
		t.Errorf("merged state after importing twice %v", got)
	}

	// replacing: only a's history is left, at the times it was recorded,
	// and a new local recording
	importMCAP(t, b.r, true, file)
	if got := state(t, b.r, ta); len(got) != 2 || got["from.a"] != 1 {
		t.Errorf("after replacing: %v", got)
	}
	// imported at its own times, not at the time of the import
	if st := b.r.Stats(); st.Min == 0 || st.Min >= ta {
		t.Errorf("the history starts at %d, after %d when a recorded it", st.Min, ta)
	}
	// and exported again, the same file: times and frames as they were
	again := exportMCAP(t, b.r)
	c := startWorld(t, startNode(t), Options{Node: "c"})
	importMCAP(t, c.r, true, again)
	if got := readJoined(t, c.r, "cam", vf, 0, false); len(got) != 1 || bodyOf(got[0].Frame) != "fa" {
		t.Errorf("after two round trips: %v", got)
	}

	b.r.Clear()
	if st := b.r.Stats(); st.Segments != 1 || st.Bytes > 4096 {
		t.Errorf("after clear: %+v", st)
	}
}

// A restart goes on with the same recording, after the file a crash left
// open was completed: nothing recorded is lost.
func TestReopen(t *testing.T) {
	dir := t.TempDir()
	w := &world{head: map[string]*pb.Entity{}}
	r, err := New(Options{Dir: dir, Snapshot: w.snapshot, KeyframeInterval: time.Hour, Compress: true})
	if err != nil {
		t.Fatal(err)
	}
	w.r = r
	w.set(track("a", 1))
	r.keyframe(true)
	w.set(track("a", 2))
	publishFrame(t, r, "cam", vf, time.Now(), true, "f1")
	r.Flush()
	t0 := mark()
	recorded := r.last
	id := r.local.id
	// a crash: the writer stops, its file left open

	r2, err := New(Options{Dir: dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	<-r2.recovered
	if r2.local.id != id {
		t.Errorf("recording %s after restart, want %s", r2.local.id, id)
	}
	if got := state(t, r2, t0); got["a"] != 2 {
		t.Errorf("after restart: %v", got)
	}
	if got := readFrames(t, r2, "cam", vf, 0, false); got != "f1" {
		t.Errorf("frames after restart: %q", got)
	}
	// its clock goes on after what was recorded, whatever the wall clock
	if r2.last < recorded {
		t.Errorf("clock %d after restart, before %d recorded", r2.last, recorded)
	}
}

// countChanges is how many changes are recorded, all recordings together.
func countChanges(r *Recorder) int {
	n := 0
	r.Changes(context.Background(), 0, ^uint64(0), Accepted, func(*pb.EntityChangeEvent) bool { n++; return true })
	return n
}

// What several recordings hold the same reads once: a node's own history
// exported and imported reads as before, and exports of overlapping spans
// give each change and frame once.
func TestImportDuplicatesReadOnce(t *testing.T) {
	a := startWorld(t, startNode(t), Options{Node: "a"})
	a.set(track("t1", 1))
	publishFrame(t, a.r, "cam", vf, time.Now(), true, "f1")
	a.r.Flush()
	early := exportMCAP(t, a.r)
	mark()
	a.set(track("t2", 2))
	publishFrame(t, a.r, "cam", vf, time.Now(), false, "f2")
	a.r.Flush()
	late := exportMCAP(t, a.r) // holds all of early, and more

	// its own history: nothing new
	before := countChanges(a.r)
	importMCAP(t, a.r, false, late)
	if got := countChanges(a.r); got != before || a.r.Stats().Segments != 1 {
		t.Errorf("%d changes in %d recordings after importing its own history, want %d in 1", got, a.r.Stats().Segments, before)
	}

	// overlapping exports, in one import and one after the other: once each
	b := startWorld(t, startNode(t), Options{Node: "b"})
	importMCAP(t, b.r, false, early, late)
	importMCAP(t, b.r, false, late)
	if got, want := countChanges(b.r), countChanges(a.r); got != want {
		t.Errorf("%d changes after importing overlapping exports, want %d", got, want)
	}
	if got := readFrames(t, b.r, "cam", vf, 0, false); got != "f1,f2" {
		t.Errorf("frames after importing overlapping exports %q, want f1,f2", got)
	}
	if got := state(t, b.r, nowNS()); len(got) != 2 || got["t1"] != 1 || got["t2"] != 2 {
		t.Errorf("state %v", got)
	}
}

// A detector slower than the settle waited for: given its latency, every
// frame comes with its detection; without it, the first frames come
// without theirs, and from then on the read waits as long as they took.
func TestFramesSlowDetector(t *testing.T) {
	w := startWorld(t, startNode(t), Options{})
	const frames, lag = 40, 30 // a detection comes 30 frames (~150ms) after its frame
	var at []time.Time
	for i := range frames + lag {
		if i < frames {
			now := time.Now()
			at = append(at, now)
			publishFrame(t, w.r, "cam", vf, now, i == 0, fmt.Sprint(i))
		}
		if d := i - lag; d >= 0 {
			w.set(&pb.Entity{Id: fmt.Sprint("d", d), Detection: &pb.DetectionComponent{Frame: &pb.Reference{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(at[d])}}})
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.r.Flush()
	time.Sleep(time.Second) // past any settle the reads below use

	joined := func(settle time.Duration) []bool {
		var out []bool
		if err := w.r.ReadFrames(context.Background(), "cam", vf, 0, ^uint64(0), false, Fresh, settle, func(rec *Recorded) bool {
			out = append(out, len(rec.Detections) == 1)
			return true
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := joined(SettleFor(lag * 5 * time.Millisecond * 2)); len(got) != frames || slices.Contains(got, false) {
		t.Errorf("with the stream's latency: joined %v", got)
	}
	got := joined(0)
	if len(got) != frames || got[1] {
		t.Fatalf("the default settle (%v) joined an early frame's late detection: %v", settleDefault, got)
	}
	if slices.Contains(got[frames-lag/2:], false) { // about lag frames go before it learns
		t.Errorf("settle did not grow to the detections' lateness: joined %v", got)
	}
}

// A default entity's fresh is a version near the epoch, not a time: recorded
// after a reset, it does not stretch the history back to 1970, in the open
// file or in a sealed one.
func TestSpanIgnoresDefaultVersions(t *testing.T) {
	before := nowNS()
	dir := t.TempDir()
	w := &world{head: map[string]*pb.Entity{}}
	r, err := New(Options{Dir: dir, Snapshot: w.snapshot, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	w.r = r
	r.Record("admin.actor", &pb.Entity{
		Id:       "admin.actor",
		Lifetime: &pb.Lifetime{Fresh: timestamppb.New(time.Unix(1, 0))},
	}, pb.EntityChange_EntityChangeUpdated)
	w.set(track("real", 1))
	r.Flush()
	check := func(r *Recorder) {
		t.Helper()
		first, last := r.Span(Fresh)
		if first < before || last < first {
			t.Fatalf("span %d..%d, recording began at %d", first, last, before)
		}
	}
	check(r)
	r2, err := New(Options{Dir: dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	<-r2.recovered
	check(r2)
}

// A keyframe never waits for a stalled writer: it is taken under the world
// lock, which every change needs. It is dropped, to be tried again, and
// changes are recorded (or dropped) meanwhile without blocking.
func TestKeyframeNeverBlocksOnStalledWriter(t *testing.T) {
	w := &world{head: map[string]*pb.Entity{}}
	r, err := New(Options{Dir: t.TempDir(), Snapshot: w.snapshot, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	w.r = r
	// the writer stalls (as on a disk that hangs) and the queue fills
	done, resume := make(chan struct{}), make(chan struct{})
	var goOn sync.Once
	defer func() {
		goOn.Do(func() { close(resume) })
		r.q <- item{kind: itemStop}
		<-r.wdone
	}()
	r.q <- item{kind: itemClear, done: done, resume: resume}
	<-done
	for i := 0; len(r.q) < cap(r.q); i++ {
		w.set(track("a", float64(i)))
	}
	within := func(what string, f func()) {
		t.Helper()
		ok := make(chan struct{})
		go func() { f(); close(ok) }()
		select {
		case <-ok:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s still blocked after 2s", what)
		}
	}
	var queued bool
	within("seeded keyframe", func() { queued = r.keyframe(true) })
	if queued {
		t.Error("a seeded keyframe was queued into a full queue")
	}
	within("unseeded keyframe", func() { queued = r.keyframe(false) })
	if queued {
		t.Error("a keyframe was queued into a full queue")
	}
	within("Record under the world lock", func() { w.set(track("a", 1)) })
	// the writer goes on: the keyframe tried again is queued
	goOn.Do(func() { close(resume) })
	deadline := time.Now().Add(5 * time.Second)
	for !r.keyframe(true) {
		if time.Now().After(deadline) {
			t.Fatal("no keyframe queued after the writer went on")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An expiry dropped (the queue full) does not come back as a ghost: the
// keyframe after it is of the head, not of the writer's state that missed
// it.
func TestDroppedExpiryLeavesNoGhost(t *testing.T) {
	w := &world{head: map[string]*pb.Entity{}}
	r, err := New(Options{Dir: t.TempDir(), Snapshot: w.snapshot, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	w.r = r
	var goOn sync.Once
	defer func() {
		goOn.Do(r.mu.Unlock)
		r.q <- item{kind: itemStop}
		<-r.wdone
	}()
	w.set(track("x", 1))
	if !r.keyframe(true) {
		t.Fatal("first keyframe not queued")
	}
	r.Flush()
	// the writer stalls on its next row (r.mu held, its state kept), the
	// queue fills, and the expiry of x is dropped
	r.mu.Lock()
	for i := 0; len(r.q) < cap(r.q); i++ {
		w.set(track("filler", float64(i)))
	}
	before := r.dropped.Load()
	w.expire("x")
	if r.dropped.Load() == before {
		t.Fatal("the expiry was not dropped")
	}
	goOn.Do(r.mu.Unlock)
	r.Flush()
	// the next keyframe, as Run's ticker makes it
	if !r.keyframe(false) {
		t.Fatal("keyframe not queued")
	}
	r.Flush()
	if got := state(t, r, mark()); got["x"] != 0 {
		t.Errorf("x is gone from the head but in history after the keyframe: %v", got)
	}
}
