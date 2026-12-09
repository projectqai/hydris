package missionpkg

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foxglove/mcap/go/mcap"
)

func buildMCAPPack(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	now := time.Unix(1700000000, 0)
	schema := mcap.Schema{Name: "world.EntityChangeBatch", Encoding: "protobuf", Data: []byte{}}
	p := NewMCAPPacker(&buf, now, []Channel{{"hydris/keyframes", schema}, {"hydris/changes", schema}}, map[string]string{"node": "n1"})
	for i := range 100 {
		topic := "hydris/changes"
		if i%10 == 0 {
			topic = "hydris/keyframes"
		}
		if err := p.WriteMessage(topic, uint64(1000+i), uint64(1000+i), bytes.Repeat([]byte{byte(i)}, 300)); err != nil {
			t.Fatal(err)
		}
	}
	p.WriteWorld([]byte("id: a\n"))
	p.WriteIndex(Index{Diagnostic: &Diagnostic{NodeID: "n1", Version: "v1"}})
	p.WriteLogs(bytes.NewBufferString("log line\n"))
	p.WriteArtifact("buffered", "", strings.NewReader("blob one"))
	f := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(f, []byte("blob two from a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	fh, err := os.Open(f)
	if err != nil {
		t.Fatal(err)
	}
	p.WriteArtifact("file", "", fh)
	_ = fh.Close()
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMCAPPackRoundTrip(t *testing.T) {
	data := buildMCAPPack(t)
	if !IsMCAP(bytes.NewReader(data)) {
		t.Fatal("not detected as mcap")
	}
	out, err := Unpack(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if string(out.World) != "id: a\n" || string(out.Logs) != "log line\n" {
		t.Fatalf("world %q logs %q", out.World, out.Logs)
	}
	if out.Index.Diagnostic == nil || out.Index.Diagnostic.NodeID != "n1" {
		t.Fatalf("index: %+v", out.Index)
	}
	got := map[string]string{}
	for _, a := range out.Artifacts {
		got[a.ID] = string(a.Data)
	}
	if got["buffered"] != "blob one" || got["file"] != "blob two from a file" {
		t.Fatalf("artifacts: %v", got)
	}
	if out.History == nil || out.History.Messages != 100 || out.History.Start.UnixNano() != 1000 || out.History.End.UnixNano() != 1099 {
		t.Fatalf("history: %+v", out.History)
	}
}

// A download cut short still yields its attachments; MCAP readers recover
// whole chunks the same way.
func TestMCAPPackTruncated(t *testing.T) {
	data := buildMCAPPack(t)
	cut := data[:len(data)-200] // into the summary
	out, err := Unpack(context.Background(), bytes.NewReader(cut), int64(len(cut)))
	if err != nil {
		t.Fatal(err)
	}
	if out.World == nil || len(out.Artifacts) != 2 {
		t.Fatalf("lost data on a cut file: world=%v artifacts=%d", out.World != nil, len(out.Artifacts))
	}
}

func TestMCAPWithoutHydris(t *testing.T) {
	var buf bytes.Buffer
	w, err := mcap.NewWriter(&buf, &mcap.WriterOptions{Chunked: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = w.WriteHeader(&mcap.Header{Library: "other"})
	_ = w.WriteSchema(&mcap.Schema{ID: 1, Name: "sensor_msgs/Image", Encoding: "ros2msg"})
	_ = w.WriteChannel(&mcap.Channel{ID: 1, SchemaID: 1, Topic: "/camera", MessageEncoding: "cdr"})
	_ = w.WriteMessage(&mcap.Message{ChannelID: 1, LogTime: 1, Data: []byte{1}})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Unpack(context.Background(), bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if !errors.Is(err, ErrNoHydris) {
		t.Fatalf("want ErrNoHydris, got %v", err)
	}
}

// Channels made as messages come get ids of their own, also for a topic
// declared up front.
func TestMCAPChannelIDsDistinct(t *testing.T) {
	var buf bytes.Buffer
	sc := mcap.Schema{Name: "s", Encoding: "protobuf"}
	p := NewMCAPPacker(&buf, time.Now(), []Channel{{Topic: "a", Schema: sc}, {Topic: "b", Schema: sc}}, nil)
	for i, topic := range []string{"a", "b", "c", "d"} {
		if err := p.WriteMessageOn(topic, sc, "", nil, uint64(i+1), uint64(i+1), []byte(topic)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	rd, err := mcap.NewReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	it, err := rd.Messages(mcap.UsingIndex(false))
	if err != nil {
		t.Fatal(err)
	}
	for {
		_, ch, m, err := it.NextInto(nil)
		if err != nil {
			break
		}
		if ch.Topic != string(m.Data) {
			t.Errorf("message %q on channel %q", m.Data, ch.Topic)
		}
	}
}

// A message on a channel declared up front goes on that channel, not on
// another of the same topic.
func TestMCAPPackerDeclaredChannelReused(t *testing.T) {
	var buf bytes.Buffer
	schema := mcap.Schema{Name: "world.EntityChangeBatch", Encoding: "protobuf", Data: []byte{1}}
	p := NewMCAPPacker(&buf, time.Unix(1, 0), []Channel{{Topic: "hydris/changes", Schema: schema}}, nil)
	if err := p.WriteMessageOn("hydris/changes", schema, "", nil, 5, 5, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := mcap.NewReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	info, err := r.Info()
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Channels) != 1 || info.Statistics.MessageCount != 1 {
		t.Fatalf("%d channels, %d messages: want the declared one only", len(info.Channels), info.Statistics.MessageCount)
	}
}

// The packer says which chunk each message went into, and where the
// chunks are once written: a reader finds each message in that chunk.
func TestMCAPPackerChunks(t *testing.T) {
	var buf bytes.Buffer
	schema := mcap.Schema{Name: "acme.Blob", Encoding: "protobuf"}
	p := NewMCAPPacker(&buf, time.Unix(1700000000, 0), []Channel{{"a", schema}, {"b", schema}}, nil)
	chunkOf := map[uint64]int{} // by log time
	for i := range 400 {
		topic := "a"
		if i%3 == 0 {
			topic = "b"
		}
		if err := p.WriteMessage(topic, uint64(1000+i), uint64(1000+i), bytes.Repeat([]byte{byte(i)}, 9000)); err != nil {
			t.Fatal(err)
		}
		chunkOf[uint64(1000+i)] = p.Chunk()
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	offs := p.ChunkOffsets()
	if len(offs) < 3 {
		t.Fatalf("%d chunks", len(offs))
	}
	p.WriteAttachment("x", "text/plain", 1, strings.NewReader("x"))
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	rd, err := mcap.NewReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	info, err := rd.Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.Statistics.MessageCount != 400 || len(info.ChunkIndexes) != len(offs) || len(info.AttachmentIndexes) != 1 {
		t.Fatalf("summary: %d messages, %d chunks (%d said), %d attachments", info.Statistics.MessageCount, len(info.ChunkIndexes), len(offs), len(info.AttachmentIndexes))
	}
	for n, ci := range info.ChunkIndexes {
		if ci.ChunkStartOffset != offs[n] {
			t.Fatalf("chunk %d at %d, said %d", n, ci.ChunkStartOffset, offs[n])
		}
		// every message whose chunk was said to be n is within n's times
		for logT, c := range chunkOf {
			if c == n && (logT < ci.MessageStartTime || logT > ci.MessageEndTime) {
				t.Fatalf("message %d said in chunk %d [%d, %d]", logT, n, ci.MessageStartTime, ci.MessageEndTime)
			}
		}
	}
	it, err := rd.Messages(mcap.UsingIndex(true))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for {
		_, _, m, err := it.NextInto(nil)
		if err != nil {
			break
		}
		if len(m.Data) != 9000 || m.Data[0] != byte(m.LogTime-1000) {
			t.Fatalf("message %d: %d bytes", m.LogTime, len(m.Data))
		}
		n++
	}
	if n != 400 {
		t.Errorf("%d messages read by the index", n)
	}
}
