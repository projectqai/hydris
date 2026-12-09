package history

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/pkg/missionpkg"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// An entity whose lifetime ended is not carried into later keyframes,
// expired or not: a writer that lets its entities lapse would otherwise
// carry every one it ever wrote.
func TestPruneLapsed(t *testing.T) {
	now := time.Now()
	enc := func(e *pb.Entity) []byte {
		b, err := proto.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	s := worldState{}
	s.apply(pb.EntityChange_EntityChangeUpdated, "lapsed", enc(&pb.Entity{Id: "lapsed", Lifetime: &pb.Lifetime{Until: timestamppb.New(now.Add(-time.Second))}}), 1, 1)
	s.apply(pb.EntityChange_EntityChangeUpdated, "later", enc(&pb.Entity{Id: "later", Lifetime: &pb.Lifetime{Until: timestamppb.New(now.Add(time.Hour))}}), 1, 1)
	s.apply(pb.EntityChange_EntityChangeUpdated, "forever", enc(&pb.Entity{Id: "forever"}), 1, 1)
	s.prune(uint64(now.UnixNano())) //nolint:gosec // fits
	if got := strings.Join(s.ids(), ","); got != "forever,later" {
		t.Errorf("after prune: %s", got)
	}
}

// foreignChunked is a file of another device, chunked with compression:
// a world channel of bare entities and a raw channel.
func foreignChunked(t *testing.T, at time.Time, compression mcap.CompressionFormat, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := mcap.NewWriter(&buf, &mcap.WriterOptions{Chunked: true, ChunkSize: 1 << 10, Compression: compression, IncludeCRC: true})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.WriteHeader(&mcap.Header{Library: "other"}))
	must(w.WriteSchema(&mcap.Schema{ID: 1, Name: "world.Entity", Encoding: "protobuf"}))
	must(w.WriteSchema(&mcap.Schema{ID: 2, Name: "acme.Blob", Encoding: "protobuf"}))
	must(w.WriteChannel(&mcap.Channel{ID: 1, Topic: "dev/state", SchemaID: 1, MessageEncoding: "protobuf"}))
	must(w.WriteChannel(&mcap.Channel{ID: 2, Topic: "acme/blob", SchemaID: 2, MessageEncoding: "protobuf"}))
	for i := range n {
		log := uint64(at.Add(time.Duration(i) * time.Second).UnixNano()) //nolint:gosec // fits
		e, _ := proto.Marshal(track("dev", float64(i)))
		must(w.WriteMessage(&mcap.Message{ChannelID: 1, LogTime: log, PublishTime: log, Data: e}))
		must(w.WriteMessage(&mcap.Message{ChannelID: 2, LogTime: log, PublishTime: log, Data: bytes.Repeat([]byte{byte('a' + i%26)}, 300)}))
	}
	must(w.Close())
	return buf.Bytes()
}

// Chunks import and read back whatever their compression: none, LZ4,
// zstd.
func TestImportChunkCompressions(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	for _, c := range []mcap.CompressionFormat{mcap.CompressionNone, mcap.CompressionLZ4, mcap.CompressionZSTD} {
		t.Run(string(c)+"-", func(t *testing.T) {
			file := foreignChunked(t, at, c, 10)
			a := startWorld(t, startNode(t), Options{Node: "a"})
			st := importMCAP(t, a.r, false, file)
			if st.Frames != 10 || st.Messages != 10 {
				t.Errorf("stats %+v", st)
			}
			got := stateOn(t, a.r, uint64(at.Add(20*time.Second).UnixNano()), Fresh) //nolint:gosec // fits
			if got["dev"].GetGeo().GetLatitude() != 9 {
				t.Errorf("dev: %v", got["dev"])
			}
			var bodies []string
			for _, rec := range readJoined(t, a.r, st.Recording+".acme~2Fblob", int32(pb.EntityComponent_EntityComponentMcapMessage), 0, false) {
				bodies = append(bodies, string(rec.Frame.GetMcapMessage().GetData()[:1]))
			}
			if strings.Join(bodies, "") != "abcdefghij" {
				t.Errorf("raw messages %q", bodies)
			}
		})
	}
}

// slowReader hands out a file a little at a time, as an upload arrives.
type slowReader struct {
	b    []byte
	step int
}

func (r *slowReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	time.Sleep(time.Millisecond)
	n := copy(p[:min(len(p), r.step)], r.b)
	r.b = r.b[n:]
	return n, nil
}

// An upload is scanned as it arrives, and what it makes is what a whole
// file makes.
func TestImportScannedAsItArrives(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	file := foreignChunked(t, at, mcap.CompressionZSTD, 20)
	a := startWorld(t, startNode(t), Options{Node: "a"})
	st, err := a.r.Import(context.Background(), []io.Reader{&slowReader{b: file, step: 333}}, ImportOptions{})
	if err != nil || st.Frames != 20 || st.Messages != 20 {
		t.Fatalf("import: %+v %v", st, err)
	}
	if kept, err := os.ReadFile(storedOf(t, a.r).path); err != nil || !bytes.HasPrefix(kept, dataSection(t, file)) {
		t.Fatalf("the file kept does not start with the data of the file imported (%v)", err)
	}
	b := startWorld(t, startNode(t), Options{Node: "b"})
	whole := importMCAP(t, b.r, false, file)
	if whole.Recording != st.Recording || whole.From != st.From || whole.To != st.To {
		t.Errorf("as it arrived %+v, whole %+v", st, whole)
	}
}

// endless is an upload that never ends.
type endless struct{ n int }

func (r *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	r.n += len(p)
	return len(p), nil
}

// An upload that is not an MCAP file is refused as soon as that is clear,
// not once it is complete.
func TestImportNotMCAPStopsEarly(t *testing.T) {
	a := startWorld(t, startNode(t), Options{Node: "a", Limit: "100GB"})
	up := &endless{}
	done := make(chan error, 1)
	go func() {
		_, err := a.r.Import(context.Background(), []io.Reader{up}, ImportOptions{})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, ErrOverBudget) || !strings.Contains(err.Error(), "not an mcap file") {
			t.Errorf("import: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("an endless upload of no MCAP file was read on")
	}
}

// A stored import cut short (a crash before it was written out: imports
// are not synced) is not read.
func TestStoredCutShortNotRead(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	dir := startNode(t)
	a := startWorld(t, dir, Options{Node: "a"})
	st := importMCAP(t, a.r, false, foreignChunked(t, at, mcap.CompressionZSTD, 10))
	path := storedOf(t, a.r).path
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	r2, err := New(Options{Dir: dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range r2.snapshotRecs() {
		if rec.id == st.Recording && rec.stored != nil {
			t.Errorf("the import cut short is read")
		}
	}
}

// A scanned file's index is a world.HistoryIndex, hydris/index, as an
// export's: it says the views and chunks the scan found, and opening the
// file reads them back as they were.
func TestScannedIndex(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	a := startWorld(t, startNode(t), Options{Node: "a", KeyframeInterval: 3 * time.Second})
	importMCAP(t, a.r, false, foreignChunked(t, at, mcap.CompressionZSTD, 10))
	s := storedOf(t, a.r)
	f, err := os.Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	idx, err := FileIndex(f)
	if err != nil || idx == nil {
		t.Fatalf("no index: %v", err)
	}
	if !idx.GetForeign() || len(idx.GetViews()) != len(s.t.Views) || len(s.t.Views) < 2 || len(idx.GetChunks()) != len(s.t.Chunks) || len(idx.GetChunks()[0].GetChannels()) == 0 {
		t.Errorf("index: foreign %v, %d views (%d), %d chunks (%d)", idx.GetForeign(), len(idx.GetViews()), len(s.t.Views), len(idx.GetChunks()), len(s.t.Chunks))
	}
	back, idxs, err := tableFromIndex(s.path, s.t.Recording, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Views, s.t.Views) || !reflect.DeepEqual(back.Chunks, s.t.Chunks) || len(idxs) != len(s.t.Views) {
		t.Errorf("read back:\n%+v\n%+v\nscanned:\n%+v\n%+v", back.Views, back.Chunks, s.t.Views, s.t.Chunks)
	}
	for k := range s.t.Views {
		if back.Keyframes[k] == 0 {
			t.Errorf("view %d: no keyframe", k)
		}
	}
}

// A read of one channel's samples decompresses only the chunks that hold
// it.
func TestStoredReadSkipsChunks(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	var buf bytes.Buffer
	w, err := mcap.NewWriter(&buf, &mcap.WriterOptions{Chunked: true, ChunkSize: 1 << 10, Compression: mcap.CompressionZSTD})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.WriteHeader(&mcap.Header{Library: "other"}))
	must(w.WriteSchema(&mcap.Schema{ID: 1, Name: "acme.Blob", Encoding: "protobuf"}))
	must(w.WriteChannel(&mcap.Channel{ID: 1, Topic: "a", SchemaID: 1, MessageEncoding: "protobuf"}))
	must(w.WriteChannel(&mcap.Channel{ID: 2, Topic: "b", SchemaID: 1, MessageEncoding: "protobuf"}))
	// a's messages, then b's: chunks of one channel each
	for ch := uint16(1); ch <= 2; ch++ {
		for i := range 20 {
			log := uint64(at.Add(time.Duration(i) * time.Second).UnixNano()) //nolint:gosec // fits
			must(w.WriteMessage(&mcap.Message{ChannelID: ch, LogTime: log, PublishTime: log, Data: bytes.Repeat([]byte{byte('a' + i)}, 600)}))
		}
	}
	must(w.Close())
	a := startWorld(t, startNode(t), Options{Node: "a"})
	st := importMCAP(t, a.r, false, buf.Bytes())
	s := storedOf(t, a.r)
	var ofB int
	for _, c := range s.t.Chunks {
		if slices.Contains(c.Channels, 2) {
			ofB++
		}
		if len(c.Channels) > 1 {
			t.Fatalf("a chunk of both channels: %v", c.Channels)
		}
	}
	if ofB == 0 || ofB == len(s.t.Chunks) {
		t.Fatalf("%d of %d chunks hold b", ofB, len(s.t.Chunks))
	}
	before := storedChunksRead.Load()
	got := readJoined(t, a.r, st.Recording+".b", int32(pb.EntityComponent_EntityComponentMcapMessage), 0, false)
	read := int(storedChunksRead.Load() - before)
	if len(got) != 20 {
		t.Errorf("%d samples of b", len(got))
	}
	if read > ofB {
		t.Errorf("%d chunks read for b, %d hold it", read, ofB)
	}
}

// dataSection is a file's data section: up to its DataEnd, or its last
// whole record.
func dataSection(t *testing.T, file []byte) []byte {
	t.Helper()
	if !bytes.HasPrefix(file, mcapMagic) {
		t.Fatal("not an mcap file")
	}
	end := len(mcapMagic)
	records(file[end:], func(op byte, body []byte, off int) bool {
		if op == opDataEnd || op == opFooter {
			return false
		}
		end = len(mcapMagic) + off + recordHeader + len(body)
		return true
	})
	return file[:end]
}

// A scanned file stays an MCAP file of its own: its data section as it
// came, its summary with the import's attachments added; every message of
// it is read through its summary as before.
func TestStoredForeignIsMCAP(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	for _, cut := range []bool{false, true} {
		file := foreignChunked(t, at, mcap.CompressionZSTD, 30)
		data := dataSection(t, file)
		if cut {
			// cut short in the middle of its last record
			file = data[:len(data)-7]
		}
		a := startWorld(t, startNode(t), Options{Node: "a"})
		st := importMCAP(t, a.r, false, file)
		s := storedOf(t, a.r)
		kept, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		whole := dataSection(t, file)
		if !bytes.HasPrefix(kept, whole) {
			t.Fatalf("cut %v: the data kept is not the file's", cut)
		}
		rd, err := mcap.NewReader(bytes.NewReader(kept))
		if err != nil {
			t.Fatal(err)
		}
		info, err := rd.Info()
		if err != nil {
			t.Fatalf("cut %v: the file kept has no summary: %v", cut, err)
		}
		names := map[string]bool{}
		for _, ai := range info.AttachmentIndexes {
			names[ai.Name] = true
		}
		if !names[IndexAttachment] || !names[storedKeyframeAtt+"0"] {
			t.Errorf("cut %v: attachments %v", cut, names)
		}
		if len(info.Channels) != 2 {
			t.Errorf("cut %v: channels %v", cut, info.Channels)
		}
		if !cut {
			orig, _ := mcap.NewReader(bytes.NewReader(file))
			oi, _ := orig.Info()
			if len(info.ChunkIndexes) != len(oi.ChunkIndexes) || info.Statistics.MessageCount != oi.Statistics.MessageCount ||
				info.Statistics.AttachmentCount != oi.Statistics.AttachmentCount+uint32(len(names)) { //nolint:gosec // few
				t.Errorf("summary %+v, the file's %+v", info.Statistics, oi.Statistics)
			}
			n := 0
			it, err := rd.Messages(mcap.UsingIndex(true))
			if err != nil {
				t.Fatal(err)
			}
			for {
				if _, _, _, err := it.NextInto(nil); err != nil {
					break
				}
				n++
			}
			if n != 60 {
				t.Errorf("%d messages read through the summary", n)
			}
		}
		if got := stateOn(t, a.r, uint64(at.Add(time.Minute).UnixNano()), Fresh)["dev"]; got == nil || (!cut && got.GetGeo().GetLatitude() != 29) { //nolint:gosec // fits
			t.Errorf("cut %v: dev %v (%+v)", cut, got, st)
		}
	}
}

// unchunked is a pack that does not say where its messages go: the export
// writes an index without views, as before they were in it.
type unchunked struct{ p *missionpkg.MCAPPacker }

func (u unchunked) WriteMessageOn(topic string, schema mcap.Schema, encoding string, meta map[string]string, logT, pubT uint64, data []byte) error {
	return u.p.WriteMessageOn(topic, schema, encoding, meta, logT, pubT, data)
}
func (u unchunked) WriteAttachment(name, mediaType string, size int64, r io.Reader) {
	u.p.WriteAttachment(name, mediaType, size, r)
}
func (u unchunked) ChannelID(topic, schema string) uint16 { return u.p.ChannelID(topic, schema) }

// A stored file whose index does not say its views (one from before, or
// cut short) is not read on start. An export of before is indexed when
// imported, and reads as it did.
func TestReindexed(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)

	// an import from before: the file as it came, no tail
	dir := startNode(t)
	a := startWorld(t, dir, Options{Node: "a"})
	file := foreignChunked(t, at, mcap.CompressionZSTD, 10)
	st := importMCAP(t, a.r, false, file)
	path := storedOf(t, a.r).path
	if err := os.WriteFile(path, file, 0o644); err != nil {
		t.Fatal(err)
	}
	r2, err := New(Options{Dir: dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range r2.snapshotRecs() {
		if rec.id == st.Recording && rec.stored != nil {
			t.Errorf("an import without an index of views is read")
		}
	}

	// an export of before: its index says no views
	b := startWorld(t, startNode(t), Options{Node: "b", KeyframeInterval: 20 * time.Millisecond})
	for i := range 4 {
		b.set(track("t1", float64(i)))
		time.Sleep(25 * time.Millisecond)
		b.r.Flush()
	}
	var buf bytes.Buffer
	var chans []missionpkg.Channel
	for _, c := range Channels() {
		chans = append(chans, missionpkg.Channel{Topic: c.Topic, Schema: c.Schema})
	}
	p := missionpkg.NewMCAPPacker(&buf, time.Now(), chans, map[string]string{"node": "test", "recording": b.r.LocalID()})
	if err := b.r.Export(context.Background(), unchunked{p}, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	old := buf.Bytes()
	if idx, err := FileIndex(bytes.NewReader(old)); err != nil || idx == nil || len(idx.GetViews()) != 0 {
		t.Fatalf("not an index of before: %v %v", idx, err)
	}
	c := startWorld(t, startNode(t), Options{Node: "c"})
	ost := importMCAP(t, c.r, false, old)
	if ost.Recording != b.r.LocalID() {
		t.Errorf("recording %q", ost.Recording)
	}
	now := uint64(time.Now().UnixNano()) //nolint:gosec // fits
	if got := stateOn(t, c.r, now, Fresh)["t1"]; got.GetGeo().GetLatitude() != 3 {
		t.Errorf("t1 %v", got)
	}
	s := storedOf(t, c.r)
	idx, err := FileIndex(mustOpen(t, s.path))
	if err != nil || len(idx.GetViews()) == 0 || idx.GetForeign() {
		t.Errorf("index written: %v (%v)", idx, err)
	}
}

func mustOpen(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}
