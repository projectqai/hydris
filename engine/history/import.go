package history

// # Imports
//
// An imported MCAP file is kept as it came, in a recording of its own
// (stored.go): the upload goes to disk unchanged, as fast as the disk
// takes it. A file of
// ours (an export, with its own index) is read through that index; any
// other is scanned once, read-only, for a sidecar holding its index and a
// keyframe of the world every keyframe interval (sidecar.go). Its channels
// are mapped to ours when read (landing.go).
//
// The recording id is the file's "hydris" metadata "recording", else
// import.<the first 16 hex digits of the sha256 of its first MiB>. A file
// of a recording held already adds a run to it. Nothing is compared with
// what is recorded: reads merge the recordings by fresh, last writer wins,
// so what is held twice reads once.
//
// An import must fit in the budget less what the local recording takes:
// it may push older imports out, never the local recording. It is
// rejected at once when its size is known, else once the upload passes
// the room there is. An import that does not complete keeps nothing.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dustin/go-humanize"
	"github.com/foxglove/mcap/go/mcap"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// ImportOptions shape an Import.
type ImportOptions struct {
	// Replace makes the files replace the recorded history, the local
	// recording included; a new one starts. Else they join it.
	Replace bool
	// Skip names MCAP channels (by topic) not to read.
	Skip map[string]bool
	// Channels are the routing channels selected ("" the default); nil:
	// every one. An entity's changes and samples are read when one of its
	// routing channels is selected.
	Channels map[string]bool
	// Internal leaves out the entities without Routing when false; nil:
	// they are read. Foreign channels are chosen by Skip only.
	Internal *bool
	// Size is the file's size when known up front (0: not known): a file
	// larger than the room for imports is rejected at once.
	Size int64
}

// ImportStats is what an Import holds.
type ImportStats struct {
	Messages uint64 // of the world (changes, logs, spans, metrics)
	Frames   uint64 // samples
	From, To uint64 // the accepted time the files span
	// Recording is the recording id of the (last) file imported
	Recording string
}

var (
	// ErrNoHistory: a file holds nothing of a recorded history.
	ErrNoHistory = errors.New("history: the file holds no recorded history")
	// ErrOverBudget: a file does not fit in the history's budget.
	ErrOverBudget = errors.New("history: the file is larger than the history's budget")
)

// OverBudgetError is ErrOverBudget, saying how much room there is: the
// budget less what the local recording takes.
type OverBudgetError struct{ Room uint64 }

func (e *OverBudgetError) Error() string {
	return fmt.Sprintf("history: the file does not fit: %s of room for imports (the budget less the local recording)", humanize.Bytes(e.Room))
}

func (e *OverBudgetError) Is(target error) bool { return target == ErrOverBudget }

// hashHead is how much of a file names an import without a recording id
const hashHead = 1 << 20

// staged is a file imported into a directory of its own, not yet in place.
type staged struct {
	id, node, label string
	tmp, path       string
	t               *storedTable
	sel             storedSelection
}

// importRoomFor is how much imports may take of budget b, the local
// recording taking local: the budget less the local recording, which keeps
// at least a tenth of it to go on recording. Imports beyond it are pushed
// out, the earliest imported first; the local recording never is.
func importRoomFor(b, local uint64) uint64 {
	return b - min(b, max(local, b/10))
}

// importRoomLocked is how much an import may take now: the room for imports
// (all of the budget when replacing) less what other imports being uploaded
// hold. Imports held already do not count: a new one pushes them out.
// Called with r.mu held.
func (r *Recorder) importRoomLocked(replace bool) uint64 {
	var used, local uint64
	for _, rec := range r.recs {
		used += rec.bytes()
	}
	r.computeBudget(&r.budget, used)
	b := r.budget.bytes
	if r.local != nil && !replace {
		local = r.local.bytes()
	}
	room := b
	if !replace {
		room = importRoomFor(b, local)
	}
	return room - min(room, r.reserved)
}

// reservation is what one Import holds of the room while it uploads: it
// grows as the files arrive, fails once they pass the room, and is
// released when they are in place (or not).
type reservation struct {
	r       *Recorder
	replace bool
	held    uint64
}

// grow holds n more bytes, or fails saying how much room there is.
func (v *reservation) grow(n uint64) error {
	v.r.mu.Lock()
	defer v.r.mu.Unlock()
	return v.growLocked(n)
}

func (v *reservation) growLocked(n uint64) error {
	room := v.r.importRoomLocked(v.replace) + v.held // what this import may hold
	if v.held+n > room {
		return &OverBudgetError{Room: room}
	}
	v.held += n
	v.r.reserved += n
	return nil
}

// releaseLocked gives back what it holds. Called with r.mu held.
func (v *reservation) releaseLocked() {
	v.r.reserved -= min(v.r.reserved, v.held)
	v.held = 0
}

func (v *reservation) release() {
	v.r.mu.Lock()
	defer v.r.mu.Unlock()
	v.releaseLocked()
}

// Import keeps MCAP files (see the package doc). A file cut short keeps
// what is whole of it.
func (r *Recorder) Import(ctx context.Context, rds []io.Reader, o ImportOptions) (ImportStats, error) {
	var st ImportStats
	// the room is held as the files arrive, so that imports uploading at
	// once cannot each take it; a size known up front is held at once
	res := &reservation{r: r, replace: o.Replace}
	defer res.release()
	if o.Size > 0 {
		if err := res.grow(uint64(o.Size)); err != nil { //nolint:gosec // a size
			return st, err
		}
	}
	sel := storedSelection{Skip: o.Skip, Channels: o.Channels, AllChannels: o.Channels == nil, Internal: o.Internal == nil || *o.Internal}
	var done []*staged
	var errs []error
	defer func() {
		for _, s := range done {
			_ = os.RemoveAll(s.tmp)
		}
	}()
	for _, rd := range rds {
		s, err := r.importFile(ctx, rd, res, sel)
		if err != nil {
			slog.Warn("history: import", "error", err)
			errs = append(errs, err)
			if errors.Is(err, ErrOverBudget) || ctx.Err() != nil {
				return st, err
			}
			continue
		}
		done = append(done, s)
		st.Messages += s.t.Messages
		st.Frames += s.t.Frames
		st.Recording = s.id
		if n := len(s.t.Views); n > 0 {
			if st.From == 0 || s.t.Views[0].T < st.From {
				st.From = s.t.Views[0].T
			}
			st.To = max(st.To, s.t.Views[n-1].AccLast)
		}
	}
	if len(done) == 0 {
		if len(errs) > 0 {
			return st, errs[0]
		}
		return st, ErrNoHistory
	}

	r.Flush()
	if o.Replace {
		// the local recording goes too, a new one starts; the writer waits
		// until it is in place
		ch, resume := make(chan struct{}), make(chan struct{})
		r.q <- item{kind: itemClear, done: ch, resume: resume}
		<-ch
		defer close(resume) // after r.mu is released: deferred first
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if o.Replace {
		for _, rec := range r.recs {
			if err := os.RemoveAll(rec.dir); err != nil {
				slog.Warn("history: delete recording", "recording", rec.id, "error", err)
			}
		}
		r.recs = nil
		local, err := r.newRecording(newRecID(), roleLocal, r.o.Node, "")
		if err != nil {
			return st, err
		}
		r.local = local
		r.cache.clear()
	}
	// imports go before the local recording, in the order imported: these
	// last, so that over budget the earlier ones go first, never these
	// (they fit: they were held of the room)
	var imports []*recording
	for _, rec := range r.recs {
		if rec != r.local {
			imports = append(imports, rec)
		}
	}
	now := time.Now().UnixNano()
	placed := map[*recording]bool{}
	var placeErr error
	for _, s := range done {
		s.sel.Imported = now
		rec, err := r.place(s)
		if err != nil {
			slog.Warn("history: import", "recording", s.id, "error", err)
			placeErr = cmp.Or(placeErr, err)
			continue
		}
		rec.imported = now
		placed[rec] = true
		imports = append(imports, rec)
	}
	r.recs = append(imports, r.local)
	// in place: counted in the recordings, no longer held
	res.releaseLocked()
	r.trimKeepingLocked(placed)
	if o.Replace {
		r.requestKeyframe()
	}
	if len(placed) == 0 && placeErr != nil {
		// nothing was kept: not a success
		return st, placeErr
	}
	return st, nil
}

// place moves a staged import into the recordings: its own directory, or a
// run of its own in that of the recording of its id. Called with r.mu held.
//
// A crash at any point leaves the recordings whole: recording.json names
// the file with its selection first, then the sidecar and last the file
// itself are moved in. A directory without recording.json, or one naming a
// file that is not there, is what a crash left, and load cleans it up
// (dropPartialImports).
func (r *Recorder) place(s *staged) (*recording, error) {
	dir := r.recordingDir(s.id)
	run := ""
	var info recordingInfo
	created := false
	if b, err := os.ReadFile(filepath.Join(dir, recordingMeta)); err == nil {
		if err := json.Unmarshal(b, &info); err != nil {
			return nil, err
		}
		run = newRecID()
	} else {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		created = true
		info = recordingInfo{ID: s.id, Role: roleImport, Node: s.node, Label: s.label, Created: time.Now().UnixNano()}
	}
	name := storedName(run)
	path := filepath.Join(dir, name)
	if info.Imports == nil {
		info.Imports = map[string]storedSelection{}
	}
	info.Imports[name] = s.sel
	b, _ := json.Marshal(info)
	undo := func(err error) (*recording, error) {
		if created {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		delete(info.Imports, name)
		b, _ := json.Marshal(info)
		_ = writeFileSync(filepath.Join(dir, recordingMeta), b)
		return nil, err
	}
	if err := writeFileSync(filepath.Join(dir, recordingMeta), b); err != nil {
		return undo(err)
	}
	if err := os.Rename(s.path, path); err != nil {
		return undo(err)
	}
	sf, err := openStored(path, s.id, s.node, s.sel)
	if err != nil {
		return nil, err
	}
	rec := &recording{id: s.id, dir: dir, run: run, node: s.node, stored: sf, files: sf.segFiles()}
	for _, f := range rec.files {
		rec.last = max(rec.last, f.start, f.fresh[1])
	}
	return rec, nil
}

// countingReader counts what is read, holding it of the room for imports
// (res) as it arrives, and fails once it does not fit. prepaid: what was
// held already, for a size known up front.
type countingReader struct {
	r       io.Reader
	n       uint64
	res     *reservation
	prepaid uint64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += uint64(n) //nolint:gosec // a size
	if c.n > c.prepaid {
		more := c.n - c.prepaid
		if gerr := c.res.grow(more); gerr != nil {
			return n, gerr
		}
		c.prepaid = c.n
	}
	return n, err
}

// headHash hashes the first hashHead bytes written to it.
type headHash struct {
	h interface {
		io.Writer
		Sum([]byte) []byte
	}
	n int
}

func (h *headHash) Write(p []byte) (int, error) {
	if rest := hashHead - h.n; rest > 0 {
		q := p[:min(len(p), rest)]
		_, _ = h.h.Write(q)
		h.n += len(q)
	}
	return len(p), nil
}

// growing is a file being written (an upload), read as it grows.
type growing struct {
	mu        sync.Mutex
	cond      *sync.Cond
	n         int64  // written so far
	head      string // the import id of its first hashHead bytes, once known
	done      bool
	err       error // the write's, once done
	abandonMe bool  // its reader gave up: the write may stop
}

func newGrowing() *growing {
	g := &growing{}
	g.cond = sync.NewCond(&g.mu)
	return g
}

func importID(hh *headHash) string { return "import." + hex.EncodeToString(hh.h.Sum(nil))[:16] }

// wrote notes n more bytes written, of which hh hashes the head.
func (g *growing) wrote(n int64, hh *headHash) {
	g.mu.Lock()
	g.n += n
	if g.head == "" && hh.n >= hashHead {
		g.head = importID(hh)
	}
	g.cond.Broadcast()
	g.mu.Unlock()
}

// finish notes the write done, with err.
func (g *growing) finish(err error, hh *headHash) {
	g.mu.Lock()
	g.done, g.err = true, err
	if g.head == "" {
		g.head = importID(hh)
	}
	g.cond.Broadcast()
	g.mu.Unlock()
}

func (g *growing) abandon() {
	g.mu.Lock()
	g.abandonMe = true
	g.mu.Unlock()
}

func (g *growing) abandoned() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.abandonMe
}

// headID is the file's import id, once its head is written.
func (g *growing) headID() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for g.head == "" && !g.done {
		g.cond.Wait()
	}
	if g.err != nil {
		return "", g.err
	}
	return g.head, nil
}

// reader reads the file from its start through f, waiting for what is not
// written yet; it ends where the write did.
func (g *growing) reader(f *os.File) io.Reader { return &growingReader{g: g, f: f} }

type growingReader struct {
	g   *growing
	f   *os.File
	off int64
}

func (r *growingReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	g := r.g
	g.mu.Lock()
	for g.n <= r.off && !g.done {
		g.cond.Wait()
	}
	n, err := g.n, g.err
	g.mu.Unlock()
	if r.off >= n {
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	k, rerr := r.f.ReadAt(p[:min(int64(len(p)), n-r.off)], r.off)
	r.off += int64(k)
	if errors.Is(rerr, io.EOF) && k > 0 {
		rerr = nil
	}
	return k, rerr
}

// checkRecordingID: a recording id names the recording entity and the
// entities of its foreign channels, so it is held to what an entity id may
// be. It never names a file: the directory is the engine's (recordingDir).
func checkRecordingID(id string) error {
	if len(id) > maxEntityID || !utf8.ValidString(id) {
		return fmt.Errorf("history: recording id %.40q: not a valid entity id (at most %d bytes of UTF-8)", id, maxEntityID)
	}
	return nil
}

// importFile stores one MCAP file as it is in a directory of its own, and
// makes its sidecar.
func (r *Recorder) importFile(ctx context.Context, rd io.Reader, res *reservation, sel storedSelection) (*staged, error) {
	tmp, err := os.MkdirTemp(r.root, ".import-")
	if err != nil {
		return nil, err
	}
	s := &staged{tmp: tmp, path: filepath.Join(tmp, storedName("")), sel: sel}
	failed := func(err error) (*staged, error) {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	f, err := os.Create(s.path)
	if err != nil {
		return failed(err)
	}
	rf, err := os.Open(s.path)
	if err != nil {
		_ = f.Close()
		return failed(err)
	}
	defer func() { _ = rf.Close() }()
	// a foreign file is scanned as it arrives, from what is written of
	// it; one of ours is read through its own index once it is whole
	g := newGrowing()
	type scanned struct {
		t    *storedTable
		tail *tailWriter
		meta scanMeta
		err  error
	}
	done := make(chan scanned, 1)
	go func() {
		var m scanMeta
		t, tail, err := scanFile(s.path, scanInput{
			r: g.reader(rf),
			meta: func(md map[string]string) (scanMeta, error) {
				m = scanMeta{rec: md["recording"], node: md["node"], label: md["label"]}
				if m.rec != "" {
					return m, errScanDeferred
				}
				id, err := g.headID()
				if err != nil {
					return m, err
				}
				m.rec, m.foreign = id, true
				if m.label == "" {
					m.label = m.rec
				}
				return m, nil
			},
		}, sel.Skip, uint64(r.o.KeyframeInterval))
		if err != nil && !errors.Is(err, errScanDeferred) {
			g.abandon() // the upload need not go on
		}
		done <- scanned{t, tail, m, err}
	}()
	hh := &headHash{h: sha256.New()}
	cr := &countingReader{r: rd, res: res, prepaid: res.held}
	// not synced: the file is the upload's copy, and a crash before it is
	// written out loses only the import (one without its footer is not
	// read)
	tee := io.TeeReader(cr, hh)
	buf := make([]byte, 4<<20)
	for !g.abandoned() {
		n, rerr := tee.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				err = werr
				break
			}
			g.wrote(int64(n), hh)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			err = rerr
			break
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		// an upload that stops arriving keeps nothing
		err = ctx.Err()
	}
	g.finish(err, hh)
	sc := <-done
	if err != nil {
		return failed(err)
	}
	var t *storedTable
	switch {
	case sc.err == nil:
		t = sc.t
		s.id, s.node, s.label = sc.meta.rec, sc.meta.node, sc.meta.label
	case errors.Is(sc.err, errScanDeferred):
		s.id, s.node, s.label = sc.meta.rec, sc.meta.node, sc.meta.label
		if err := checkRecordingID(s.id); err != nil {
			return failed(err)
		}
	default:
		return failed(sc.err)
	}
	if s.label == "" {
		s.label = s.id
	}
	if t == nil {
		// one of ours: read through its own index, else scanned
		t, _, err = tableFromIndex(s.path, s.id, s.node)
		if errors.Is(err, errNeedsIndex) {
			t, err = scanStored(s.path, s.id, s.node, s.label, sel.Skip, uint64(r.o.KeyframeInterval))
		}
		if err != nil {
			return failed(err)
		}
	} else {
		if t.Messages+t.Frames == 0 || len(t.Views) == 0 {
			return failed(ErrNoHistory)
		}
		if err := finishStored(s.path, t, sc.tail); err != nil {
			return failed(err)
		}
	}
	if t.Messages+t.Frames == 0 || len(t.Views) == 0 {
		return failed(ErrNoHistory)
	}
	// what the tail adds is held of the room too
	if fi, err := os.Stat(s.path); err == nil && fi.Size() > g.n {
		if err := res.grow(uint64(fi.Size() - g.n)); err != nil { //nolint:gosec // a size
			return failed(err)
		}
	}
	s.t = t
	return s, nil
}

// fillRecording fills the references of an entity to its file's own
// channels that leave the recording out; it says whether it changed one.
func fillRecording(e *pb.Entity, recID string) bool {
	changed := false
	fill := func(r *pb.Reference) {
		if r == nil {
			return
		}
		if id := inRecording(recID, r.GetEntityId()); id != r.GetEntityId() {
			r.EntityId, changed = id, true
		}
	}
	fill(e.GetDetection().GetFrame())
	for _, r := range e.GetDetection().GetReferences() {
		fill(r)
	}
	for _, r := range e.GetTrack().GetReferences() {
		fill(r)
	}
	if d := e.GetDetection(); d != nil {
		for i, id := range d.Evidence {
			if f := inRecording(recID, id); f != id {
				d.Evidence[i], changed = f, true
			}
		}
	}
	return changed
}

// FileIndex reads a file's own index (its hydris/index attachment): what an
// import preview lists, the routing channels in it and whether it holds
// internal entities, without reading its messages. nil when it has none.
func FileIndex(rs io.ReadSeeker) (*pb.HistoryIndex, error) {
	rd, err := mcap.NewReader(rs)
	if err != nil {
		return nil, err
	}
	info, err := rd.Info()
	if err != nil {
		return nil, err
	}
	for _, ai := range info.AttachmentIndexes {
		if ai.Name != IndexAttachment {
			continue
		}
		ar, err := rd.GetAttachmentReader(ai.Offset)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(ar.Data(), maxRecordBytes))
		if err != nil {
			return nil, err
		}
		var idx pb.HistoryIndex
		if err := proto.Unmarshal(data, &idx); err != nil {
			return nil, err
		}
		return &idx, nil
	}
	return nil, nil
}
