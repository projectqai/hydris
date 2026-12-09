package history

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/pkg/media/testvideo"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func stateOn(t *testing.T, r *Recorder, at uint64, tl Timeline) map[string]*pb.Entity {
	t.Helper()
	ents, _, err := r.LatestAt(context.Background(), at, tl)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*pb.Entity{}
	for _, e := range ents {
		out[e.Id] = e
	}
	return out
}

func keys(m map[string]*pb.Entity) []string { return sortedKeys2(m) }

// A row accepted long after it happened is late: on the fresh timeline it
// is where it happened, found in a late chunk of a later file; on the
// accepted timeline where it arrived. Both mark it.
func TestTimelinesLateRow(t *testing.T) {
	w := startWorld(t, startNode(t), Options{})
	w.set(track("a", 1))
	w.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	tA := mark()
	w.set(track("a", 2))
	tB := mark()
	w.r.requestKeyframe() // a second file
	time.Sleep(50 * time.Millisecond)
	happened := tA - uint64(10*time.Second)
	late := track("late", 7)
	late.Lifetime = &pb.Lifetime{Fresh: tsOf(happened)}
	w.set(late)
	tC := mark()
	w.r.Flush()

	for _, c := range []struct {
		name string
		at   uint64
		tl   Timeline
		want string
	}{
		{"fresh, before the recording", happened + 1, Fresh, "late"},
		{"fresh, at B", tB, Fresh, "a late"},
		{"accepted, at B", tB, Accepted, "a"},
		{"accepted, at C", tC, Accepted, "a late"},
		{"fresh, at C", tC, Fresh, "a late"},
	} {
		got := stateOn(t, w.r, c.at, c.tl)
		if s := join(keys(got)); s != c.want {
			t.Errorf("%s: %q, want %q", c.name, s, c.want)
		}
	}
	if got := stateOn(t, w.r, tB, Fresh); got["a"].GetGeo().GetLatitude() != 2 {
		t.Errorf("a at B: %v", got["a"])
	}

	// the late row has a chunk of its own, reaching back before its file
	files := w.r.snapshotRecs()[0].snapshotFiles()
	last := files[len(files)-1]
	ix, err := w.r.fileIndex(last)
	if err != nil {
		t.Fatal(err)
	}
	lateChunks := 0
	for _, c := range ix.chunks {
		if c.start < last.start {
			lateChunks++
			if c.start != happened || c.end != happened {
				t.Errorf("late chunk spans %d..%d, want only %d", c.start, c.end, happened)
			}
		}
	}
	if lateChunks != 1 {
		t.Errorf("%d late chunks", lateChunks)
	}

	// changes in the order of each timeline
	var order []string
	w.r.Changes(context.Background(), 0, ^uint64(0), Fresh, func(ev *pb.EntityChangeEvent) bool {
		order = append(order, ev.GetEntity().GetId())
		return true
	})
	if join(order) != "late a a" {
		t.Errorf("fresh order %v", order)
	}
	order = nil
	w.r.Changes(context.Background(), 0, ^uint64(0), Accepted, func(ev *pb.EntityChangeEvent) bool {
		order = append(order, ev.GetEntity().GetId())
		return true
	})
	if join(order) != "a a late" {
		t.Errorf("accepted order %v", order)
	}

	// the late marker and count: where it happened, and where it arrived
	for _, tl := range []Timeline{Fresh, Accepted} {
		buckets, events, _ := w.r.Histogram(happened-uint64(time.Minute), tC+uint64(time.Minute), 0, tl)
		want := happened
		if tl == Accepted {
			want = tC
		}
		var lateAt []uint64
		for _, e := range events {
			if e.Kind == pb.HistoryEventKind_HistoryEventKindLate {
				lateAt = append(lateAt, e.T)
			}
		}
		if len(lateAt) != 1 || lateAt[0] > want || want-lateAt[0] > uint64(time.Second) {
			t.Errorf("%v: late markers %v, want one at %d", tl, lateAt, want)
		}
		var lateN, changes uint32
		for _, b := range buckets {
			lateN += b.Late
			changes += b.Changes
			if b.Late > 0 && (want < b.Start || want >= b.Start+uint64(BucketWidth)*10) {
				t.Errorf("%v: late counted in the bucket at %d", tl, b.Start)
			}
		}
		if lateN != 1 || changes != 3 {
			t.Errorf("%v: %d late of %d changes", tl, lateN, changes)
		}
	}
}

func join(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += " "
		}
		out += v
	}
	return out
}

// A file's index can always be rebuilt from its messages, and the rebuild
// equals what the writer stored.
func TestIndexRebuildEqualsWritten(t *testing.T) {
	w := startWorld(t, startNode(t), Options{Compress: true})
	w.set(&pb.Entity{Id: "cam", Routing: &pb.Routing{Channels: []*pb.Channel{{Name: "ops"}}}})
	w.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	now := time.Now()
	publishFrame(t, w.r, "cam", vf, now, true, "K")
	publishFrame(t, w.r, "cam", vf, now.Add(time.Millisecond), false, "P")
	w.set(&pb.Entity{Id: "d1", Label: proto.String("person"), Detection: &pb.DetectionComponent{Frame: &pb.Reference{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(now)}}})
	old := track("old", 1)
	old.Lifetime = &pb.Lifetime{Fresh: timestamppb.New(now.Add(-time.Hour))}
	w.set(old)
	w.expire("d1")
	w.r.requestKeyframe() // seals the file
	time.Sleep(50 * time.Millisecond)
	w.r.Flush()

	checked := 0
	for _, f := range w.r.snapshotRecs()[0].snapshotFiles() {
		if f.writer() != nil {
			continue
		}
		ix, err := openSegment(f.path)
		if err != nil {
			t.Fatal(err)
		}
		if ix.hindex == nil {
			t.Fatalf("%s: no index attachment", f.path)
		}
		rebuilt, err := rebuildIndex(ix)
		if err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(ix.hindex, rebuilt) {
			t.Errorf("%s: rebuilt index differs:\nwritten %v\nrebuilt %v", f.path, ix.hindex, rebuilt)
		}
		if len(ix.hindex.GetCitations()) > 0 {
			checked++
			idx := ix.hindex
			if len(idx.GetKeyframes()) != 2 ||
				idx.GetCitations()[0].GetEntityId() != "cam" || join(idx.GetRoutingChannels()) != "ops" || !idx.GetInternal() {
				t.Errorf("index %v", idx)
			}
		}
	}
	if checked != 1 {
		t.Fatalf("%d files with what was recorded", checked)
	}
}

func routed(id string, channels ...string) *pb.Entity {
	e := track(id, 1)
	e.Routing = &pb.Routing{}
	for _, c := range channels {
		e.Routing.Channels = append(e.Routing.Channels, &pb.Channel{Name: c})
	}
	return e
}

// Export and import select by routing channel: an entity's changes and
// samples go with the channels it has; internal ones are left out of an
// export by default once anything is routed.
func TestRoutingChannelSelection(t *testing.T) {
	a := startWorld(t, startNode(t), Options{})
	a.set(routed("r1", ""))
	a.set(routed("r2", "ops"))
	a.set(track("i1", 1)) // internal
	a.set(routed("cam", "ops"))
	publishFrame(t, a.r, "cam", vf, time.Now(), true, "K")
	a.r.Flush()
	if chans, internal := a.r.RoutingChannels(); join(chans) != " ops" || !internal {
		t.Fatalf("routing channels %q internal %v", chans, internal)
	}
	check := func(name string, file []byte, o ImportOptions, want, frames string) {
		t.Helper()
		b := startWorld(t, startNode(t), Options{})
		if _, err := b.r.Import(context.Background(), []io.Reader{bytes.NewReader(file)}, o); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := join(keys(stateOn(t, b.r, nowNS(), Fresh))); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
		if got := readFrames(t, b.r, "cam", vf, 0, false); got != frames {
			t.Errorf("%s: frames %q, want %q", name, got, frames)
		}
	}
	check("export by default", exportMCAP(t, a.r), ImportOptions{}, "cam r1 r2", "K")
	check("export of ops", exportWith(t, a.r, ExportOptions{Channels: map[string]bool{"ops": true}}), ImportOptions{}, "cam r2", "K")
	all := true
	every := exportWith(t, a.r, ExportOptions{Internal: &all})
	check("export of all", every, ImportOptions{}, "cam i1 r1 r2", "K")
	no := false
	check("import of the default channel", every, ImportOptions{Channels: map[string]bool{"": true}, Internal: &no}, "r1", "")

	// the export says what it holds, for a preview
	idx, err := FileIndex(bytes.NewReader(every))
	if err != nil || idx == nil || join(idx.GetRoutingChannels()) != " ops" || !idx.GetInternal() {
		t.Errorf("export index %v %v", idx, err)
	}
}

// A file larger than the budget is rejected: at once when its size is
// known, else once the import passes the budget; nothing is kept.
func TestImportOverBudget(t *testing.T) {
	a := startWorld(t, startNode(t), Options{})
	for i := range 200 {
		a.set(track("t"+string(rune('a'+i%26))+string(rune('a'+i/26)), float64(i)))
	}
	a.r.Flush()
	file := exportMCAP(t, a.r)

	b := startWorld(t, startNode(t), Options{Limit: "2000"})
	if _, err := b.r.Import(context.Background(), []io.Reader{bytes.NewReader(file)}, ImportOptions{Size: int64(len(file))}); !errors.Is(err, ErrOverBudget) {
		t.Errorf("size known: %v", err)
	}
	if _, err := b.r.Import(context.Background(), []io.Reader{bytes.NewReader(file)}, ImportOptions{}); !errors.Is(err, ErrOverBudget) {
		t.Errorf("size not known: %v", err)
	}
	if st := b.r.Stats(); st.Segments != 1 {
		t.Errorf("%d recordings after rejected imports", st.Segments)
	}
}

// On the accepted timeline a keyframe read starts at the keyframe, not at
// the samples accepted up to acceptSlack before it.
func TestFramesAcceptedKeyframe(t *testing.T) {
	w := startWorld(t, startNode(t), Options{})
	var at []time.Time
	for i := range 15 {
		at = append(at, time.Now())
		publishFrame(t, w.r, "cam.1", vf, at[i], true, string(rune('a'+i)))
		time.Sleep(5 * time.Millisecond)
	}
	w.r.Flush()
	time.Sleep(2 * settleDefault)
	from := uint64(at[10].UnixNano()) //nolint:gosec // fits
	to := uint64(at[12].UnixNano())   //nolint:gosec // fits
	for _, tl := range []Timeline{Fresh, Accepted} {
		var got []string
		if err := w.r.ReadFrames(context.Background(), "cam.1", vf, from, to, true, tl, 0, func(rec *Recorded) bool {
			got = append(got, bodyOf(rec.Frame))
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if join(got) != "k l m" {
			t.Errorf("%v: %v, want k l m", tl, got)
		}
	}
}

// One entity's flood of markers does not thin away another's only one.
func TestThinEventsKeepsRareMarkers(t *testing.T) {
	var evs []Event
	for i := range 5000 {
		evs = append(evs, Event{T: uint64(i), Kind: pb.HistoryEventKind_HistoryEventKindLate, ID: "flood"}) //nolint:gosec // small
		if i == 2501 {
			evs = append(evs, Event{T: uint64(i), Kind: pb.HistoryEventKind_HistoryEventKindLate, ID: "once"}) //nolint:gosec // small
		}
	}
	thin := thinEvents(evs, maxEvents)
	if len(thin) > maxEvents+2 {
		t.Errorf("%d markers", len(thin))
	}
	found := false
	for _, e := range thin {
		found = found || e.ID == "once"
	}
	if !found {
		t.Error("the single marker was thinned away")
	}
}

// A Foxglove export plays in Foxglove, and imports back like our own: the
// video as video_frame and video, images, audio as audio_frame and
// audio; annotations are skipped.
func TestFoxgloveExportRoundTrip(t *testing.T) {
	a := startWorld(t, startNode(t), Options{})
	a.set(&pb.Entity{Id: "cam", Video: &pb.VideoComponent{Codec: "avc1.64001F"}})
	a.set(&pb.Entity{Id: "mic", Audio: &pb.AudioComponent{Encoding: &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{Format: pb.SampleFormat_SampleFormatS16}}, SampleRate: 8000, Channels: 1}})
	a.r.requestKeyframe()
	time.Sleep(50 * time.Millisecond)
	aus, err := testvideo.Levels(64, 48, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	var at []time.Time
	for _, au := range aus {
		now := time.Now()
		at = append(at, now)
		e := &pb.Entity{Id: "cam", Lifetime: &pb.Lifetime{Fresh: timestamppb.New(now)}, VideoFrame: &pb.VideoFrameComponent{Body: au.Data, Keyframe: proto.Bool(au.Keyframe)}}
		data, _ := SampleEvent(e, now)
		a.r.RecordSample(e, vf, now, data)
		img := &pb.Entity{Id: "snap", Lifetime: &pb.Lifetime{Fresh: timestamppb.New(now)}, Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}, Data: []byte("jpeg")}}
		data, _ = SampleEvent(img, now)
		a.r.RecordSample(img, int32(pb.EntityComponent_EntityComponentImage), now, data)
		pcm := &pb.Entity{Id: "mic", Lifetime: &pb.Lifetime{Fresh: timestamppb.New(now)}, AudioFrame: &pb.AudioFrameComponent{Data: []byte{1, 2, 3, 4}}}
		data, _ = SampleEvent(pcm, now)
		a.r.RecordSample(pcm, wf, now, data)
		time.Sleep(2 * time.Millisecond)
	}
	a.set(&pb.Entity{Id: "d1", Detection: &pb.DetectionComponent{Frame: &pb.Reference{EntityId: "cam", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(at[1])},
		ImageBbox: &pb.ImageBoundingBox{X: 1, Y: 1, Width: 4, Height: 4}}})
	a.r.Flush()
	file := exportWith(t, a.r, ExportOptions{Foxglove: true})

	rd, err := mcap.NewReader(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	info, err := rd.Info()
	if err != nil {
		t.Fatal(err)
	}
	schemas := map[string]string{}
	for _, c := range info.Channels {
		schemas[c.Topic] = info.Schemas[c.SchemaID].Name
	}
	for topic, want := range map[string]string{
		RawTopic("cam", "video_frame"):                     "foxglove.CompressedVideo",
		RawTopic("snap", "image"):                          "foxglove.CompressedImage",
		RawTopic("mic", "audio_frame"):                     "foxglove.RawAudio",
		RawTopic("cam", "video_frame") + AnnotationsSuffix: "foxglove.ImageAnnotations",
	} {
		if schemas[topic] != want {
			t.Errorf("%s: %q, want %q", topic, schemas[topic], want)
		}
	}

	b := startWorld(t, startNode(t), Options{})
	importMCAP(t, b.r, false, file)
	frames := readJoined(t, b.r, "cam", vf, 0, false)
	if len(frames) != len(aus) {
		t.Fatalf("%d video frames, want %d", len(frames), len(aus))
	}
	for i, f := range frames {
		if f.Frame.GetVideoFrame().GetKeyframe() != aus[i].Keyframe || !f.Frame.GetLifetime().GetFresh().AsTime().Equal(at[i]) {
			t.Errorf("frame %d: keyframe %v at %v, want %v at %v", i, f.Frame.GetVideoFrame().GetKeyframe(), f.Frame.GetLifetime().GetFresh().AsTime(), aus[i].Keyframe, at[i])
		}
	}
	if len(frames[1].Detections) != 1 {
		t.Errorf("frame 1's detections: %v", frames[1].Detections)
	}
	imgs := readJoined(t, b.r, "snap", int32(pb.EntityComponent_EntityComponentImage), 0, false)
	if len(imgs) != len(aus) || string(imgs[0].Frame.GetImage().GetData()) != "jpeg" || imgs[0].Frame.GetImage().GetCodec().GetType() != "image/jpeg" {
		t.Errorf("images %v", imgs)
	}
	if got := readFrames(t, b.r, "mic", wf, 0, false); len(got) == 0 {
		t.Error("no audio")
	}
	st := stateOn(t, b.r, nowNS(), Fresh)
	if st["cam"].GetVideo().GetCodec() != "avc1.64001F" || st["mic"].GetAudio().GetSampleRate() != 8000 {
		t.Errorf("cam %v mic %v", st["cam"], st["mic"])
	}
}
