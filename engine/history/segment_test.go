package history

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/foxglove/mcap/go/mcap"
	pb "github.com/projectqai/proto/go"
)

var testSchema = &mcap.Schema{Name: "test.Payload", Encoding: "protobuf", Data: []byte{1, 2, 3}}

func payload(i int) []byte {
	return []byte(fmt.Sprintf("entity-%03d lat=%d lon=%d label=thing-%d", i%20, i, 2*i, i%7))
}

// writeSegment writes a file of n messages on two channels, one compressed
// (world-like), one not (media-like), in chunks of ten, starting with a
// keyframe; it returns the writer before sealing.
func writeSegment(t *testing.T, path string, compress bool, n int) *segmentWriter {
	t.Helper()
	meta := segmentMeta{Recording: "r", Compression: map[bool]string{true: "zstd"}[compress]}
	kf := &pendingMessage{topic: TopicWorld, schema: testSchema, encoding: "protobuf", compressed: true, logT: 1000, pubT: 1000, data: bytes.Repeat(payload(0), 50)}
	w, err := createSegment(path, meta, kf)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		m := &pendingMessage{topic: TopicWorld, schema: testSchema, encoding: "protobuf", compressed: true, logT: uint64(1000 + i), pubT: uint64(1000 + i), data: payload(i)}
		if i%3 == 0 {
			m = &pendingMessage{topic: "stream/cam/v", schema: testSchema, encoding: "protobuf", meta: map[string]string{"entity": "cam"}, logT: uint64(1000 + i), pubT: uint64(1000 + i), data: bytes.Repeat([]byte{byte(i)}, 300)}
		}
		if err := w.add(m); err != nil {
			t.Fatal(err)
		}
		if i%10 == 0 {
			if err := w.closeChunk(); err != nil {
				t.Fatal(err)
			}
		}
	}
	return w
}

func want(i int) []byte {
	if i == 0 {
		return bytes.Repeat(payload(0), 50)
	}
	if i%3 == 0 {
		return bytes.Repeat([]byte{byte(i)}, 300)
	}
	return payload(i)
}

func readAll(t *testing.T, ix *fileIndex) map[uint64][]byte {
	t.Helper()
	got := map[uint64][]byte{}
	if err := ix.scan(0, ^uint64(0), nil, func(_ *chanInfo, m message) bool {
		got[m.logT] = m.data
		return true
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSegmentRoundTrip(t *testing.T) {
	for _, compress := range []bool{false, true} {
		t.Run(fmt.Sprint("compress=", compress), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.mcap")
			w := writeSegment(t, path, compress, 95)

			// readable while open, from the writer's index
			if got := readAll(t, w.ix.snapshot()); len(got) != 96 || !bytes.Equal(got[1095], want(95)) {
				t.Fatalf("open: %d messages", len(got))
			}
			if err := w.seal(&pb.HistoryIndex{RoutingChannels: []string{"ops"}}); err != nil {
				t.Fatal(err)
			}
			ix, err := openSegment(path)
			if err != nil {
				t.Fatal(err)
			}
			got := readAll(t, ix)
			for i := 0; i <= 95; i++ {
				if !bytes.Equal(got[uint64(1000+i)], want(i)) {
					t.Fatalf("message %d: %q", i, got[uint64(1000+i)])
				}
			}
			if len(ix.hindex.GetRoutingChannels()) != 1 {
				t.Fatalf("index %+v", ix.hindex)
			}

			// a standard file to the mcap library, read through its index
			f, _ := os.Open(path)
			defer f.Close()
			r, err := mcap.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			info, err := r.Info()
			if err != nil {
				t.Fatal(err)
			}
			// with a dictionary, the keyframe has the first chunk to itself
			chunks := map[bool]int{false: 10, true: 11}[compress]
			if len(info.MetadataIndexes) != 1 || len(info.AttachmentIndexes) != 1 || info.AttachmentIndexes[0].Name != IndexAttachment {
				t.Fatalf("%d metadata and %d attachments indexed, want what the file is and its index", len(info.MetadataIndexes), len(info.AttachmentIndexes))
			}
			if info.Statistics.MessageCount != 96 || len(info.ChunkIndexes) != chunks {
				t.Fatalf("info: %d messages, %d chunks", info.Statistics.MessageCount, len(info.ChunkIndexes))
			}
			it, err := r.Messages(mcap.UsingIndex(true))
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for {
				_, _, m, err := it.NextInto(nil)
				if err != nil {
					break
				}
				if i := int(m.LogTime - 1000); i%3 == 0 && i != 0 && !bytes.Equal(m.Data, want(i)) {
					t.Fatalf("media message %d through the library: %q", m.LogTime, m.Data)
				}
				n++
			}
			if n != 96 {
				t.Fatalf("the library read %d messages through the index", n)
			}
		})
	}
}

// Cut anywhere, a file keeps every message written whole before the cut,
// and is sealed again as a standard file.
func TestSegmentRecover(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.mcap")
	w := writeSegment(t, path, true, 35)
	_ = w.flush() // what a crash finds: what was written to the file
	_ = w.f.Close()
	full, _ := os.ReadFile(path)

	for cut := len(mcapMagic); cut <= len(full); cut++ {
		p := filepath.Join(dir, fmt.Sprintf("c%d.mcap", cut))
		if err := os.WriteFile(p, full[:cut], 0o644); err != nil {
			t.Fatal(err)
		}
		rw, err := recoverSegment(p)
		if err != nil {
			t.Fatalf("cut %d: %v", cut, err)
		}
		if err := rw.seal(&pb.HistoryIndex{}); err != nil {
			t.Fatalf("cut %d: seal: %v", cut, err)
		}
		ix, err := openSegment(p)
		if err != nil {
			t.Fatalf("cut %d: open: %v", cut, err)
		}
		got := readAll(t, ix)
		// every message read is right, and they are a prefix
		for i := 0; i < len(got); i++ {
			if !bytes.Equal(got[uint64(1000+i)], want(i)) {
				t.Fatalf("cut %d: message %d of %d: %q", cut, i, len(got), got[uint64(1000+i)])
			}
		}
		if cut == len(full) && len(got) != 36 {
			t.Fatalf("uncut: %d messages", len(got))
		}
		f, _ := os.Open(p)
		r, err := mcap.NewReader(f)
		if err == nil {
			_, err = r.Info()
		}
		_ = f.Close()
		if err != nil {
			t.Fatalf("cut %d: the library: %v", cut, err)
		}
		_ = os.Remove(p)
	}
}
