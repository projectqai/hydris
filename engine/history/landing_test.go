package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/pkg/media/testvideo"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// foreignMCAP is a file of another device: its world under topics of its
// own, as batches and as bare entities, raw bytes of a schema nobody
// knows, and a Foxglove message the import is told to skip; no channel
// says an entity, and no metadata names the recording.
func foreignMCAP(t *testing.T, at time.Time) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := mcap.NewWriter(&buf, &mcap.WriterOptions{Chunked: true, ChunkSize: 1 << 16})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.WriteHeader(&mcap.Header{Library: "other-dev records"}))
	must(w.WriteSchema(&mcap.Schema{ID: 1, Name: batchSchema.Name, Encoding: "protobuf"}))
	must(w.WriteSchema(&mcap.Schema{ID: 2, Name: "google.protobuf.BytesValue", Encoding: "protobuf", Data: []byte{9, 9}}))
	must(w.WriteSchema(&mcap.Schema{ID: 3, Name: "foxglove.RawImage", Encoding: "protobuf"}))
	must(w.WriteSchema(&mcap.Schema{ID: 4, Name: "world.Entity", Encoding: "protobuf"}))
	for id, c := range map[uint16][2]any{1: {"dev/beacon", uint16(1)}, 2: {"dev/samples", uint16(2)}, 3: {"derived/fft", uint16(3)}, 4: {"dev/other", uint16(4)}} {
		must(w.WriteChannel(&mcap.Channel{ID: id, Topic: c[0].(string), SchemaID: c[1].(uint16), MessageEncoding: "protobuf", Metadata: map[string]string{"rate": "48k"}}))
	}
	for i := range 3 {
		ts := uint64(at.Add(time.Duration(i) * time.Second).UnixNano()) //nolint:gosec // fits
		b, _ := proto.Marshal(&pb.EntityChangeBatch{Events: []*pb.EntityChangeEvent{{
			T: pb.EntityChange_EntityChangeUpdated, Entity: track("dev1", float64(i)),
		}}})
		must(w.WriteMessage(&mcap.Message{ChannelID: 1, LogTime: ts, PublishTime: ts, Data: b}))
		must(w.WriteMessage(&mcap.Message{ChannelID: 2, LogTime: ts, PublishTime: ts, Data: []byte{byte('a' + i)}}))
		must(w.WriteMessage(&mcap.Message{ChannelID: 3, LogTime: ts, PublishTime: ts, Data: []byte{byte('x' + i)}}))
		e, _ := proto.Marshal(track("other", float64(10+i)))
		must(w.WriteMessage(&mcap.Message{ChannelID: 4, LogTime: ts, PublishTime: ts, Data: e}))
	}
	must(w.Close())
	return buf.Bytes()
}

func TestEscapeTopic(t *testing.T) {
	for in, want := range map[string]string{
		"/camera/front": "~2Fcamera~2Ffront",
		"a~b c":         "a~7Eb~20c",
		"ok-_.09AZaz":   "ok-_.09AZaz",
		"ü":             "~C3~BC",
	} {
		if got := EscapeTopic(in); got != want {
			t.Errorf("EscapeTopic(%q) = %q, want %q", in, got, want)
		}
	}
	if id, err := ForeignEntity("rec", "/camera/front"); err != nil || id != "rec.~2Fcamera~2Ffront" {
		t.Errorf("ForeignEntity: %q %v", id, err)
	}
	// over 250 bytes: that channel fails, the id is never shortened
	if _, err := ForeignEntity("rec", strings.Repeat("/", 83)); !errors.Is(err, ErrIDTooLong) {
		t.Errorf("a long id: %v", err)
	}
	if got := inRecording("rec", ".~2Fcam"); got != "rec.~2Fcam" {
		t.Errorf("a reference leaving the recording out: %q", got)
	}
}

// A file of another kind of device is imported by its schemas, whatever
// its topics: its world (batches, and bare entities), and a channel of a
// schema nobody knows kept raw, on an entity named by its topic, a child
// of the recording, which is named by the file's first MiB.
func TestImportForeignChannels(t *testing.T) {
	if got := LandingOf("dev/beacon", batchSchema.Name, "protobuf", nil, "rec"); got.Kind != LandWorld {
		t.Errorf("an EntityChangeBatch channel lands as %+v", got)
	}
	if got := LandingOf("dev/other", "world.Entity", "protobuf", nil, "rec"); got.Kind != LandWorld {
		t.Errorf("an Entity channel lands as %+v", got)
	}
	if got := LandingOf("dev/samples", "google.protobuf.BytesValue", "protobuf", nil, "rec"); got != (Landing{Kind: LandRaw, Entity: "rec.dev~2Fsamples", Foreign: true}) {
		t.Errorf("an unknown channel lands as %+v", got)
	}
	if got := LandingOf(RawTopic("cam", "video_frame")+"/annotations", "foxglove.ImageAnnotations", "protobuf", map[string]string{"entity": "cam", "annotates": RawTopic("cam", "video_frame")}, "rec"); got.Kind != LandDerived {
		t.Errorf("annotations land as %+v", got)
	}

	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	file := foreignMCAP(t, at)
	sum := sha256.Sum256(file[:min(len(file), 1<<20)])
	recID := "import." + hex.EncodeToString(sum[:])[:16]
	a := startWorld(t, startNode(t), Options{Node: "a"})
	st, err := a.r.Import(context.Background(), []io.Reader{bytes.NewReader(file)},
		ImportOptions{Skip: map[string]bool{"derived/fft": true}})
	if err != nil || st.Messages == 0 || st.Frames != 3 || st.Recording != recID {
		t.Fatalf("import: %+v %v", st, err)
	}
	ents, _, err := a.r.LatestAt(context.Background(), uint64(at.Add(2*time.Second).UnixNano()), Fresh) //nolint:gosec // fits
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*pb.Entity{}
	for _, e := range ents {
		byID[e.Id] = e
	}
	if byID["dev1"].GetGeo().GetLatitude() != 2 || byID["other"].GetGeo().GetLatitude() != 12 {
		t.Errorf("world from channels of their own topics: %v", ents)
	}
	raw := byID[recID+".dev~2Fsamples"]
	if raw.GetLabel() != "dev/samples" || raw.GetDevice().GetParent() != recID ||
		raw.GetMcapChannel().GetSchemaName() != "google.protobuf.BytesValue" || raw.GetMcapChannel().GetMetadata()["rate"] != "48k" {
		t.Errorf("the raw channel's entity: %v", raw)
	}
	if byID[recID].GetLabel() == "" {
		t.Errorf("no recording entity %s: %v", recID, byID[recID])
	}
	var got []string
	for _, rec := range readJoined(t, a.r, recID+".dev~2Fsamples", int32(pb.EntityComponent_EntityComponentMcapMessage), 0, false) {
		got = append(got, string(rec.Frame.GetMcapMessage().GetData()))
	}
	if strings.Join(got, ",") != "a,b,c" {
		t.Errorf("raw messages %q, want a,b,c", got)
	}

	// exported, the raw channel goes back under its topic and schema
	out := exportWith(t, a.r, ExportOptions{})
	rd, err := mcap.NewReader(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	info, err := rd.Info()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range info.Channels {
		if c.Topic == "dev/samples" && info.Schemas[c.SchemaID].Name == "google.protobuf.BytesValue" && c.Metadata["rate"] == "48k" {
			found = true
		}
	}
	if !found {
		t.Errorf("raw channel not written back: %v", info.Channels)
	}
	// and lands where it was, in a fresh history
	b := startWorld(t, startNode(t), Options{Node: "b"})
	importMCAP(t, b.r, false, out)
	got = nil
	for _, rec := range readJoined(t, b.r, recID+".dev~2Fsamples", int32(pb.EntityComponent_EntityComponentMcapMessage), 0, false) {
		got = append(got, string(rec.Frame.GetMcapMessage().GetData()))
	}
	if strings.Join(got, ",") != "a,b,c" {
		t.Errorf("raw messages after a round trip %q, want a,b,c", got)
	}
}

// A Foxglove video channel of a foreign file gets a VideoComponent with
// the size its first keyframe's SPS says, whatever comes before it.
func TestImportForeignVideoSize(t *testing.T) {
	aus, err := testvideo.Levels(64, 48, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := mcap.NewWriter(&buf, &mcap.WriterOptions{Chunked: true, ChunkSize: 1 << 16})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(w.WriteHeader(&mcap.Header{Library: "a camera"}))
	schema := *videoSchema
	schema.ID = 1
	must(w.WriteSchema(&schema))
	must(w.WriteChannel(&mcap.Channel{ID: 1, Topic: "/front", SchemaID: 1, MessageEncoding: "protobuf"}))
	at := time.Now().Add(-time.Hour)
	var ps streamParams
	// a delta frame first, without an SPS
	order := append([]testvideo.AccessUnit{aus[1]}, aus...)
	for i, au := range order {
		fresh := at.Add(time.Duration(i) * 100 * time.Millisecond)
		e := &pb.Entity{Id: "front", VideoFrame: &pb.VideoFrameComponent{Body: au.Data, Keyframe: proto.Bool(au.Keyframe)}}
		_, data := encodeFoxglove(e, fresh, "video/H264", nil, &ps)
		ts := uint64(fresh.UnixNano()) //nolint:gosec // fits
		must(w.WriteMessage(&mcap.Message{ChannelID: 1, LogTime: ts, PublishTime: ts, Data: data}))
	}
	must(w.Close())

	a := startWorld(t, startNode(t), Options{Node: "a"})
	st, err := a.r.Import(context.Background(), []io.Reader{bytes.NewReader(buf.Bytes())}, ImportOptions{})
	if err != nil {
		t.Fatalf("import: %+v %v", st, err)
	}
	ents, _, err := a.r.LatestAt(context.Background(), uint64(at.Add(time.Second).UnixNano()), Fresh) //nolint:gosec // fits
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if v := e.GetVideo(); v != nil {
			if !strings.HasPrefix(v.GetCodec(), "avc1.") || v.GetWidth() != 64 || v.GetHeight() != 48 {
				t.Fatalf("%s: %v, want avc1 of its SPS, 64x48", e.Id, v)
			}
			return
		}
	}
	t.Fatalf("no entity with video: %v", ents)
}
