package history

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/projectqai/hydris/pkg/missionpkg"
)

// What a crash while placing an import leaves is cleaned up on the next
// start, and counts toward nothing: a directory without recording.json, an
// import whose file never arrived, and a run named in recording.json whose
// file is not there.
func TestPartialImportsCleanedUp(t *testing.T) {
	dir := startNode(t)
	a := startWorld(t, dir, Options{})
	a.set(track("t1", 1))
	a.r.Flush()
	file := exportMCAP(t, a.r)

	b := startWorld(t, startNode(t), Options{})
	importMCAP(t, b.r, false, file)
	b.r.Flush()
	root := filepath.Join(b.r.o.Dir, recordingsDir)
	var imported string
	b.r.mu.RLock()
	for _, rec := range b.r.recs {
		if !rec.local {
			imported = rec.dir
		}
	}
	b.r.mu.RUnlock()
	if imported == "" {
		t.Fatal("no import")
	}
	before := b.r.Stats()

	write := func(path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	meta := func(imports ...string) []byte {
		info := recordingInfo{Role: roleImport, Created: time.Now().UnixNano(), Imports: map[string]storedSelection{}}
		for _, n := range imports {
			info.Imports[n] = storedSelection{AllChannels: true}
		}
		b, _ := json.Marshal(info)
		return b
	}
	// 1. cut short before recording.json: its directory made, nothing in it
	if err := os.MkdirAll(filepath.Join(root, "import.aaaa"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 2. recording.json written, the file never moved in
	write(filepath.Join(root, "import.bbbb", recordingMeta), meta("stored.mcap"))
	// 3. a further run of the existing import, cut short the same way
	var info recordingInfo
	raw, err := os.ReadFile(filepath.Join(imported, recordingMeta))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	info.Imports["stored~run2.mcap"] = storedSelection{AllChannels: true}
	raw, _ = json.Marshal(info)
	write(filepath.Join(imported, recordingMeta), raw)

	r2, err := New(Options{Dir: b.r.o.Dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"import.aaaa", "import.bbbb"} {
		if _, err := os.Stat(filepath.Join(root, d)); !os.IsNotExist(err) {
			t.Errorf("%s not deleted: %v", d, err)
		}
	}
	raw, _ = os.ReadFile(filepath.Join(imported, recordingMeta))
	info = recordingInfo{}
	_ = json.Unmarshal(raw, &info)
	if _, ok := info.Imports["stored~run2.mcap"]; ok || len(info.Imports) != 1 {
		t.Errorf("recording.json imports %v", info.Imports)
	}
	if st := r2.Stats(); st.Segments != before.Segments {
		t.Errorf("%d recordings, want %d", st.Segments, before.Segments)
	}
	got := stateOn(t, r2, ^uint64(0)>>1, Fresh)
	if got["t1"] == nil {
		t.Errorf("the import is not read after the cleanup: %v", keys(got))
	}
}

// exportAs exports r's history under a recording id of the caller's choice,
// as a file from elsewhere could carry any.
func exportAs(t *testing.T, r *Recorder, id string) []byte {
	t.Helper()
	var buf bytes.Buffer
	var chans []missionpkg.Channel
	for _, c := range Channels() {
		chans = append(chans, missionpkg.Channel{Topic: c.Topic, Schema: c.Schema})
	}
	p := missionpkg.NewMCAPPacker(&buf, time.Now(), chans, map[string]string{"node": "test", "recording": id})
	if err := r.Export(context.Background(), p, ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A recording id comes from the file, so it never names a path: an id
// such as ".." lands in a directory of the engine's under the recordings,
// a second file of it adds a run there, and the id survives a restart.
func TestImportRecordingIDIsNoPath(t *testing.T) {
	a := startWorld(t, startNode(t), Options{})
	a.set(track("t1", 1))
	a.r.Flush()

	b := startWorld(t, startNode(t), Options{})
	root := filepath.Join(b.r.o.Dir, recordingsDir)
	for _, id := range []string{"..", ".", "a/../../b"} {
		importMCAP(t, b.r, false, exportAs(t, a.r, id))
		importMCAP(t, b.r, false, exportAs(t, a.r, id))
	}
	byID := map[string][]string{}
	b.r.mu.RLock()
	for _, rec := range b.r.recs {
		if !rec.local {
			byID[rec.id] = append(byID[rec.id], rec.dir)
		}
	}
	b.r.mu.RUnlock()
	for _, id := range []string{"..", ".", "a/../../b"} {
		dirs := byID[id]
		if len(dirs) != 2 || dirs[0] != dirs[1] {
			t.Fatalf("recording %q: dirs %v, want two runs in one", id, dirs)
		}
		if filepath.Dir(dirs[0]) != root {
			t.Errorf("recording %q placed at %s, outside %s", id, dirs[0], root)
		}
	}

	r2, err := New(Options{Dir: b.r.o.Dir, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, rec := range r2.recs {
		ids[rec.id] = true
	}
	for _, id := range []string{"..", ".", "a/../../b"} {
		if !ids[id] {
			t.Errorf("recording %q not loaded after a restart: %v", id, ids)
		}
	}

	// an id that is no entity id fails the import, and keeps nothing
	if _, err := b.r.Import(context.Background(), []io.Reader{bytes.NewReader(exportAs(t, a.r, strings.Repeat("x", maxEntityID+1)))}, ImportOptions{}); err == nil {
		t.Error("an import with a recording id over the limit succeeded")
	}
}
