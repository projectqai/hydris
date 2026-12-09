package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// storedOf is the stored import of a recorder (the last one).
func storedOf(t *testing.T, r *Recorder) *storedFile {
	t.Helper()
	var s *storedFile
	for _, rec := range r.snapshotRecs() {
		if rec.stored != nil {
			s = rec.stored
		}
	}
	if s == nil {
		t.Fatal("no stored import")
	}
	return s
}

func readFramesOn(t *testing.T, r *Recorder, entity string, component int32, tl Timeline) string {
	t.Helper()
	time.Sleep(2 * settleDefault)
	var got []string
	if err := r.ReadFrames(context.Background(), entity, component, 0, ^uint64(0), false, tl, 0, func(rec *Recorded) bool {
		got = append(got, bodyOf(rec.Frame))
		return true
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(got, ",")
}

// An export of ours is kept byte for byte and read through its own index:
// nothing of it is decoded to import it. It reads back on both timelines.
func TestImportOursAsIs(t *testing.T) {
	a := startWorld(t, startNode(t), Options{Node: "a", KeyframeInterval: 20 * time.Millisecond})
	var marks []uint64
	for i := range 6 {
		a.set(track("t1", float64(i)))
		a.set(track("t"+string(rune('2'+i)), 1))
		publishFrame(t, a.r, "cam", vf, time.Now(), i%2 == 0, string(rune('a'+i)))
		time.Sleep(25 * time.Millisecond)
		a.r.Flush()
		marks = append(marks, mark())
	}
	file := exportMCAP(t, a.r)

	b := startWorld(t, startNode(t), Options{Node: "b"})
	before := storedChunksRead.Load()
	st := importMCAP(t, b.r, false, file)
	if n := storedChunksRead.Load() - before; n != 0 {
		t.Errorf("%d chunks read to import a file of ours", n)
	}
	if st.Messages == 0 || st.Frames != 6 || st.Recording != a.r.LocalID() {
		t.Errorf("stats %+v", st)
	}
	s := storedOf(t, b.r)
	kept, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(kept, file) {
		t.Fatalf("the file kept is not the file imported (%v)", err)
	}
	if len(s.t.Views) < 2 || !s.t.Views[0].InFile {
		t.Errorf("views %+v: not read through the file's own keyframes", s.t.Views)
	}
	if len(s.t.Keyframes) != 0 || s.t.Entities != 0 {
		t.Errorf("a file of ours has a tail of the import's: %v %v", s.t.Keyframes, s.t.Entities)
	}
	// its index says the chunk of every world keyframe
	idx, err := FileIndex(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	offs := map[uint64]bool{}
	for _, c := range s.t.Chunks {
		offs[uint64(c.Off)] = true //nolint:gosec // an offset
	}
	for _, k := range idx.GetKeyframes() {
		for _, e := range k.GetEntries() {
			if !offs[e.GetChunk()] {
				t.Errorf("keyframe of channel %d at %v: in no chunk (%d)", k.GetChannel(), e.GetTime().AsTime(), e.GetChunk())
			}
		}
	}
	for _, tl := range []Timeline{Fresh, Accepted} {
		for i, at := range marks {
			want, got := stateOn(t, a.r, at, tl), stateOn(t, b.r, at, tl)
			if len(want) != len(got) {
				t.Errorf("%v at %d: %v, want %v", tl, i, keys(got), keys(want))
				continue
			}
			for id, e := range want {
				if got[id].GetGeo().GetLatitude() != e.GetGeo().GetLatitude() {
					t.Errorf("%v at %d: %s %v, want %v", tl, i, id, got[id], e)
				}
			}
		}
		if got := readFramesOn(t, b.r, "cam", vf, tl); got != "a,b,c,d,e,f" {
			t.Errorf("%v: frames %q", tl, got)
		}
	}
	// the same read again from where it is kept
	b.r.Flush()
	r2, err := New(Options{Dir: b.r.o.Dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if got := readFramesOn(t, r2, "cam", vf, Fresh); got != "a,b,c,d,e,f" {
		t.Errorf("frames after reopening %q", got)
	}
}

// foxgloveImage is a foxglove.CompressedImage message.
func foxgloveImage(t *testing.T, at time.Time, body string) (*mcap.Schema, []byte) {
	t.Helper()
	e := &pb.Entity{Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}, Data: []byte(body)}}
	schema, data := encodeFoxglove(e, at, "", nil, &streamParams{})
	if schema == nil || schema.Name != schemaImage {
		t.Fatalf("not an image: %v", schema)
	}
	return schema, data
}

// A foreign file reads through the mapping: a bare Entity channel as the
// world, an unknown schema kept raw, a Foxglove CompressedImage as image
// samples at its own timestamps, on an entity named by the topic.
func TestImportForeignAsIs(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	var buf bytes.Buffer
	w, err := mcap.NewWriter(&buf, &mcap.WriterOptions{Chunked: true, ChunkSize: 1 << 10, Compression: mcap.CompressionZSTD})
	if err != nil {
		t.Fatal(err)
	}
	imgSchema, _ := foxgloveImage(t, at, "")
	imgSchema.ID = 3
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.WriteHeader(&mcap.Header{Library: "other"}))
	must(w.WriteSchema(&mcap.Schema{ID: 1, Name: "world.Entity", Encoding: "protobuf"}))
	must(w.WriteSchema(&mcap.Schema{ID: 2, Name: "acme.Blob", Encoding: "protobuf"}))
	must(w.WriteSchema(imgSchema))
	must(w.WriteChannel(&mcap.Channel{ID: 1, Topic: "dev/state", SchemaID: 1, MessageEncoding: "protobuf"}))
	must(w.WriteChannel(&mcap.Channel{ID: 2, Topic: "acme/blob", SchemaID: 2, MessageEncoding: "protobuf"}))
	must(w.WriteChannel(&mcap.Channel{ID: 3, Topic: "/cam", SchemaID: 3, MessageEncoding: "protobuf"}))
	for i := range 4 {
		ts := at.Add(time.Duration(i) * time.Second)
		log := uint64(ts.UnixNano()) //nolint:gosec // fits
		e, _ := proto.Marshal(track("dev", float64(i)))
		must(w.WriteMessage(&mcap.Message{ChannelID: 1, LogTime: log, PublishTime: log, Data: e}))
		must(w.WriteMessage(&mcap.Message{ChannelID: 2, LogTime: log, PublishTime: log, Data: []byte{byte('a' + i)}}))
		// the image's own time is earlier than its log time
		_, img := foxgloveImage(t, ts.Add(-100*time.Millisecond), string(rune('p'+i)))
		must(w.WriteMessage(&mcap.Message{ChannelID: 3, LogTime: log, PublishTime: log, Data: img}))
	}
	must(w.Close())
	file := buf.Bytes()
	sum := sha256.Sum256(file[:min(len(file), 1<<20)])
	recID := "import." + hex.EncodeToString(sum[:])[:16]

	a := startWorld(t, startNode(t), Options{Node: "a"})
	st := importMCAP(t, a.r, false, file)
	if st.Recording != recID || st.Frames != 8 || st.Messages != 4 {
		t.Errorf("stats %+v", st)
	}
	if kept, err := os.ReadFile(storedOf(t, a.r).path); err != nil || !bytes.HasPrefix(kept, dataSection(t, file)) {
		t.Fatalf("the file kept does not start with the data of the file imported (%v)", err)
	}
	end := uint64(at.Add(10 * time.Second).UnixNano()) //nolint:gosec // fits
	for _, tl := range []Timeline{Fresh, Accepted} {
		got := stateOn(t, a.r, end, tl)
		cam := got[recID+".~2Fcam"]
		if got["dev"].GetGeo().GetLatitude() != 3 || cam.GetLabel() != "/cam" || cam.GetDevice().GetParent() != recID ||
			got[recID+".acme~2Fblob"].GetMcapChannel().GetSchemaName() != "acme.Blob" || got[recID].GetLabel() == "" {
			t.Errorf("%v: %v", tl, keys(got))
		}
	}
	mid := stateOn(t, a.r, uint64(at.Add(1500*time.Millisecond).UnixNano()), Fresh) //nolint:gosec // fits
	if mid["dev"].GetGeo().GetLatitude() != 1 {
		t.Errorf("dev at 1.5s: %v", mid["dev"])
	}
	imgs := readJoined(t, a.r, recID+".~2Fcam", int32(pb.EntityComponent_EntityComponentImage), 0, false)
	if len(imgs) != 4 {
		t.Fatalf("%d images", len(imgs))
	}
	for i, rec := range imgs {
		want := at.Add(time.Duration(i)*time.Second - 100*time.Millisecond)
		if string(rec.Frame.GetImage().GetData()) != string(rune('p'+i)) || !rec.Frame.GetLifetime().GetFresh().AsTime().Equal(want) {
			t.Errorf("image %d: %v", i, rec.Frame)
		}
	}
	var raw []string
	for _, rec := range readJoined(t, a.r, recID+".acme~2Fblob", int32(pb.EntityComponent_EntityComponentMcapMessage), 0, false) {
		raw = append(raw, string(rec.Frame.GetMcapMessage().GetData()))
	}
	if strings.Join(raw, "") != "abcd" {
		t.Errorf("raw %q", raw)
	}
}

// longForeign is a foreign file of n seconds, a bare entity a second, in
// small chunks.
func longForeign(t *testing.T, at time.Time, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := mcap.NewWriter(&buf, &mcap.WriterOptions{Chunked: true, ChunkSize: 512, Compression: mcap.CompressionLZ4})
	if err != nil {
		t.Fatal(err)
	}
	_ = w.WriteHeader(&mcap.Header{})
	_ = w.WriteSchema(&mcap.Schema{ID: 1, Name: "world.Entity", Encoding: "protobuf"})
	_ = w.WriteChannel(&mcap.Channel{ID: 1, Topic: "dev", SchemaID: 1, MessageEncoding: "protobuf"})
	for i := range n {
		ts := uint64(at.Add(time.Duration(i) * time.Second).UnixNano()) //nolint:gosec // fits
		e := track("e"+string(rune('a'+i%20)), float64(i))
		e.Lifetime = &pb.Lifetime{Fresh: timestamppb.New(time.Unix(0, int64(ts)))} //nolint:gosec // fits
		data, _ := proto.Marshal(e)
		if err := w.WriteMessage(&mcap.Message{ChannelID: 1, LogTime: ts, PublishTime: ts, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The sidecar's keyframes let a seek late in a long foreign file start
// near it, not replay the file from its start.
func TestSidecarKeyframesSeek(t *testing.T) {
	at := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	const n = 1200 // 20 minutes
	file := longForeign(t, at, n)
	a := startWorld(t, startNode(t), Options{Node: "a", KeyframeInterval: time.Minute})
	importMCAP(t, a.r, false, file)
	s := storedOf(t, a.r)
	if len(s.t.Views) < 15 || len(s.t.Chunks) < 100 {
		t.Fatalf("%d views of %d chunks", len(s.t.Views), len(s.t.Chunks))
	}
	for _, tl := range []Timeline{Fresh, Accepted} {
		for _, k := range []int{n - 30, n / 2, 5} {
			for _, rec := range a.r.snapshotRecs() {
				rec.invalidate()
			}
			before := storedChunksRead.Load()
			got := state(t, a.r, uint64(at.Add(time.Duration(k)*time.Second).UnixNano())) //nolint:gosec // fits
			if tl == Accepted {
				ents := stateOn(t, a.r, uint64(at.Add(time.Duration(k)*time.Second).UnixNano()), Accepted) //nolint:gosec // fits
				got = map[string]float64{}
				for id, e := range ents {
					got[id] = e.GetGeo().GetLatitude()
				}
			}
			read := storedChunksRead.Load() - before
			if read > int64(len(s.t.Chunks))/5 {
				t.Errorf("%v at %ds: %d of %d chunks read", tl, k, read, len(s.t.Chunks))
			}
			if want := float64(k); got["e"+string(rune('a'+k%20))] != want || len(got) < min(k+1, 20) {
				t.Errorf("%v at %ds: %v", tl, k, got)
			}
		}
	}
}

// A selection is kept with the import and applied when it is read, after a
// restart too.
func TestImportSelectionKept(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	file := foreignMCAP(t, at)
	dir := startNode(t)
	a := startWorld(t, dir, Options{Node: "a"})
	if _, err := a.r.Import(context.Background(), []io.Reader{bytes.NewReader(file)},
		ImportOptions{Skip: map[string]bool{"dev/samples": true, "dev/other": true}}); err != nil {
		t.Fatal(err)
	}
	check := func(r *Recorder) {
		t.Helper()
		got := stateOn(t, r, uint64(at.Add(5*time.Second).UnixNano()), Fresh) //nolint:gosec // fits
		if got["dev1"] == nil || got["other"] != nil {
			t.Errorf("state %v", keys(got))
		}
		for id := range got {
			if strings.HasSuffix(id, "samples") {
				t.Errorf("a channel left out: %s", id)
			}
		}
	}
	check(a.r)
	r2, err := New(Options{Dir: dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	check(r2)
}

// An import that would push out the local recording is refused, saying
// how much room there is; older imports it may push out.
func TestImportWouldTrimLocal(t *testing.T) {
	a := startWorld(t, startNode(t), Options{})
	for i := range 100 {
		a.set(track("t"+string(rune('a'+i%26))+string(rune('a'+i/26)), float64(i)))
	}
	a.r.Flush()
	file := exportMCAP(t, a.r)

	b := startWorld(t, startNode(t), Options{})
	for i := range 300 {
		b.set(track("l"+string(rune('a'+i%26))+string(rune('a'+i/26)), float64(i)))
	}
	b.r.Flush()
	local := b.r.local.bytes()
	// the file fits in the budget, but not beside the local recording
	limit := local + uint64(len(file))/2 //nolint:gosec // a size
	if err := b.r.SetLimit(strconv.FormatUint(limit, 10)); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{int64(len(file)), 0} {
		_, err := b.r.Import(context.Background(), []io.Reader{bytes.NewReader(file)}, ImportOptions{Size: size})
		var ob *OverBudgetError
		if !errors.Is(err, ErrOverBudget) || !errors.As(err, &ob) || ob.Room > uint64(len(file)) || !strings.Contains(err.Error(), "room") { //nolint:gosec // a size
			t.Errorf("size %d: %v", size, err)
		}
	}
	if got := b.r.local.bytes(); got < local {
		t.Errorf("local recording trimmed: %d < %d", got, local)
	}
	if st := b.r.Stats(); st.Segments != 1 {
		t.Errorf("%d recordings after refused imports", st.Segments)
	}
	// with room beside it, it is imported
	if err := b.r.SetLimit(strconv.FormatUint(local+4*uint64(len(file)), 10)); err != nil { //nolint:gosec // a size
		t.Fatal(err)
	}
	importMCAP(t, b.r, false, file)
}

// Only 16-bit PCM audio goes as foxglove.RawAudio, which holds no other:
// 24-bit audio, planar, and a codec's stay ours, so that nothing of
// them is lost. A short frame goes without its padding.
func TestFoxgloveAudioOnlyWhenNothingLost(t *testing.T) {
	pcm := func(f pb.SampleFormat, valid *uint32) *pb.AudioComponent {
		return &pb.AudioComponent{Encoding: &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{Format: f, ValidBits: valid}}, SampleRate: 8000, Channels: 1}
	}
	audio := pcm(pb.SampleFormat_SampleFormatS16, nil)
	frame := &pb.Entity{Id: "mic", AudioFrame: &pb.AudioFrameComponent{Data: []byte{1, 2, 3, 4}}}
	for name, c := range map[string]struct {
		e    *pb.Entity
		a    *pb.AudioComponent
		want bool
	}{
		"audio":        {frame, audio, true},
		"24 bits":      {frame, pcm(pb.SampleFormat_SampleFormatS32, proto.Uint32(24)), false},
		"planar":       {frame, pcm(pb.SampleFormat_SampleFormatS16Planar, nil), false},
		"a codec":      {frame, &pb.AudioComponent{Encoding: &pb.AudioComponent_Codec{Codec: &pb.AudioCodec{Codec: "opus"}}, SampleRate: 48000, Channels: 1}, false},
		"no audio yet": {frame, nil, false},
	} {
		schema, _ := encodeFoxglove(c.e, time.Now(), "", c.a, &streamParams{})
		if got := schema != nil && schema.Name == schemaAudio; got != c.want {
			t.Errorf("%s: RawAudio %v, want %v", name, got, c.want)
		}
	}
	short := &pb.Entity{Id: "mic", AudioFrame: &pb.AudioFrameComponent{Data: []byte{1, 2, 3, 4}, Samples: proto.Uint32(1)}}
	_, data := encodeFoxglove(short, time.Now(), "", audio, &streamParams{})
	if fx, ok := decodeFoxglove(schemaAudio, data); !ok || string(fx.wave.GetData()) != string([]byte{1, 2}) {
		t.Errorf("a short frame: %v", fx.wave)
	}
}
