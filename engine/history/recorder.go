// Package history is the node's cold storage: every entity change, the
// samples of entities' sampled components, and the node's logs, spans and
// metrics, kept in MCAP files and read back for scrubbing, on either of
// two timelines.
//
// # Recordings
//
// A recording is a directory under Options.Dir/recordings, named after its
// id, holding recording.json (what it is: local, being recorded, or an
// import; the node that recorded it) and its files, each named after the
// time it starts at (accepted, in ns, zero padded). A further import of the
// same recording id adds a run of files of its own (<start>~<run>.mcap).
// Each file is a standard MCAP file (see segment.go) whose channels are:
//
//	hydris/world      world.EntityChangeBatch: one change each; the first
//	                  message a keyframe (keyframe set): every live entity
//	hydris/stream/<entity>/<component>  world.EntityChangeEvent: the
//	                  samples of a component of an entity, metadata
//	                  "entity" and "component"
//	otel/logs, otel/traces, otel/metrics  OTLP
//
// A message's log time is its fresh, its publish time when it was accepted
// (EntityChangeEvent.now). Files and their chunks are written in accepted
// order, rows older than their file's keyframe in chunks of their own. The
// writer keeps the world's state in memory and starts every file with a
// keyframe of it, so that each file stands alone. A sealed file holds its
// own index (world.HistoryIndex, see index.go) as the attachment
// hydris/index.
//
// What is recorded is written by one goroutine, in the order it is given:
// recording never waits for the disk. Every message is written to the file
// when it comes (buffered: in the file at the latest when its chunk is
// completed, see segment.go) and synced every second; a crash loses
// nothing synced but a torn last record, and the file it was writing is
// completed and sealed on the next start.
//
// The recordings share one budget, the oldest files deleted first: imports
// (whole) before the local recording's. A tenth of the disk always stays
// free.
//
// # Imports
//
// A recording travels as MCAP (see mcap.go and import.go). An imported
// file is replayed into a recording of its own id, read only, next to the
// local one. Reads merge every recording, as the engine merges what it is
// sent (Options.Merger).
package history

import (
	"cmp"
	"container/list"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dustin/go-humanize"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

const (
	// DefaultLimit is the budget when none is configured.
	DefaultLimit = 100 << 30
	// BucketWidth is the granularity of the histogram.
	BucketWidth = 10 * time.Second
	// DefaultKeyframeInterval is how often a keyframe is recorded, and so
	// how long a file spans.
	DefaultKeyframeInterval = time.Minute

	trimInterval = 10 * time.Second
	// a chunk is completed after this long or this size
	chunkSpan = uint64(time.Second)
	chunkSize = 8 << 20
	// written data is synced this often
	syncInterval = time.Second
	// queueLen bounds what waits for the writer; more is dropped
	queueLen = 4096
	// keyframeRetry: a keyframe the queue had no room for is tried again
	// this much later
	keyframeRetry = 250 * time.Millisecond
	// fileSlack: a file's messages are within this of its accepted span
	fileSlack = uint64(5 * time.Second)

	recordingsDir = "recordings"
	recordingMeta = "recording.json"
	roleLocal     = "local"
	roleImport    = "import"
)

// Merger combines the versions several recordings have of one entity, the
// way the engine merges what it is sent (see engine.mergeEntityComponents).
type Merger interface {
	Merge(versions []*pb.Entity) *pb.Entity
}

// Options configure a Recorder. Zero values take defaults.
type Options struct {
	// Dir holds the recordings (in Dir/recordings); its filesystem bounds
	// the budget.
	Dir string
	// Limit is the budget: an absolute size ("1GB", "512MiB") or a share
	// of the filesystem holding Dir ("80%"). Default "100GB"
	// (DefaultLimit). SetLimit changes it while running.
	Limit string
	// KeyframeInterval: how often a keyframe is recorded, which starts a
	// new file. Default a minute.
	KeyframeInterval time.Duration
	Node             string
	// Compress compresses what is not media (see segment.go). SetCompression
	// changes it, from the next file on.
	Compress bool
	// Snapshot seeds the recorder's state with the head, when it starts,
	// resumes and is cleared (the changes before were not recorded).
	// Holding the world lock that Record is called under, it must call
	// record with a function that marshals the head as an
	// EntityChangeBatch: the seed lands at its exact place among the
	// changes. Later keyframes are of the recorder's own state.
	Snapshot func(record func(marshal func(now time.Time) ([]byte, error)))
	// Merger folds the states of several recordings; without one the
	// newest recording's version of an entity wins.
	Merger Merger
}

// Event is a timeline marker.
type Event struct {
	T     uint64
	Kind  pb.HistoryEventKind
	ID    string
	Label string
	// its entity's affiliation then; Invalid: none
	Identity pb.ClassificationIdentity
}

// Bucket counts the changes of one stretch of the histogram.
type Bucket struct {
	Start      uint64
	Changes    uint32
	Detections uint32
	Late       uint32
	// the entities that changed, once a 10s, by affiliation (see
	// HistoryBucket.affiliation)
	Affiliation *pb.HistoryAffiliationCounts // nil: none counted
}

// budget is a configured limit and what it allows now.
type budget struct {
	abs, pct uint64
	conf     string
	bytes    uint64 // what the disk allows of it; 0: no room
}

// Recorder records the world's changes and the streams' samples.
type Recorder struct {
	o    Options
	root string

	kick  chan struct{} // ask for a seeded keyframe now
	lost  chan struct{} // a change was lost: a seeded keyframe, paced (see Run)
	done  chan struct{}
	q     chan item
	wdone chan struct{} // the writer stopped
	// recovered is closed once the files a crash left open are completed
	recovered chan struct{}
	// gen counts the changes to what is recorded other than rows added:
	// files deleted or recovered, a Clear (see Layout)
	gen atomic.Uint64

	dropped atomic.Uint64
	paused  atomic.Bool
	// stale: a change was lost on its way to the file, so the writer's
	// state is not the head's; the next keyframe is seeded (see lostRow)
	stale    atomic.Bool
	compress atomic.Bool

	mu     sync.RWMutex
	recs   []*recording // oldest first, the local one last
	local  *recording
	budget budget
	noRoom bool
	// reserved: what imports being uploaded hold of the room for imports
	reserved uint64

	// clockMu orders what is recorded: the time it is given (last, never
	// going back) and its place in the writer's queue
	clockMu sync.Mutex
	last    uint64

	// the writer's: the world as recorded so far
	state worldState

	// indexes of sealed files, the recently read ones kept
	cache indexCache
}

// recording is one run of files of a recording: the local one, or an
// import. Several imports of one recording id are runs in one directory.
type recording struct {
	id, dir string
	run     string // "" the first; else in the files' names
	local   bool
	node    string

	mu    sync.Mutex
	files []*segFile // by start, oldest first
	// stored: an import kept as it came, its files the views of it
	stored *storedFile

	// per timeline, the last state read
	caches [2]snapshotCache

	// last is, when it was opened, the newest message its files hold (at
	// most): where the clock of the local recording goes on from
	last uint64
	// imported: when an import was imported (unix ns; 0 unknown). Imports
	// are held, and pushed out over budget, in this order
	imported int64
}

func (rec *recording) cache(tl Timeline) *snapshotCache {
	if tl == Accepted {
		return &rec.caches[1]
	}
	return &rec.caches[0]
}

func (rec *recording) invalidate() {
	rec.caches[0].invalidate()
	rec.caches[1].invalidate()
}

type recordingInfo struct {
	// ID is the recording's id; unset in directories from before it was
	// kept here, which were named by it
	ID      string `json:"id,omitempty"`
	Role    string `json:"role"`
	Node    string `json:"node,omitempty"`
	Label   string `json:"label,omitempty"`
	Created int64  `json:"created"`
	// Imports: the selection of each stored import, by its file's name
	Imports map[string]storedSelection `json:"imports,omitempty"`
}

// segFile is one file of a recording.
type segFile struct {
	path  string
	start uint64 // from its name: its keyframe's accepted time
	size  atomic.Int64

	mu     sync.Mutex
	w      *segmentWriter   // while it is written
	hindex *pb.HistoryIndex // of a sealed file, once read
	fresh  [2]uint64        // of a sealed file: its first and last log time
	known  bool             // fresh is

	// recovering: left open by a crash and being completed in the
	// background; neither read nor deleted until it is
	recovering atomic.Bool

	// view: a view of a stored import (stored.go), not a file of ours
	view *storedView
}

func (f *segFile) writer() *segmentWriter {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.w
}

// ParseLimit parses "1GB", "512MiB", "2000000" or "80%". GB is 10^9 bytes,
// GiB 2^30.
func ParseLimit(s string, def uint64) (abs uint64, pct uint64, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return def, 0, nil
	}
	if p, ok := strings.CutSuffix(s, "%"); ok {
		v, err := strconv.ParseUint(strings.TrimSpace(p), 10, 64)
		if err != nil || v == 0 || v > 100 {
			return 0, 0, fmt.Errorf("history limit %q: percent must be 1..100", s)
		}
		return 0, v, nil
	}
	v, err := humanize.ParseBytes(s)
	if err != nil {
		return 0, 0, fmt.Errorf("history limit %q: want a size like 1GB or a percent like 80%%", s)
	}
	return v, 0, nil
}

// nowNS is the wall clock in nanoseconds.
func nowNS() uint64 { return uint64(time.Now().UnixNano()) } //nolint:gosec // after 1970

func ns(t time.Time) uint64 {
	if t.IsZero() || t.UnixNano() <= 0 {
		return 0
	}
	return uint64(t.UnixNano()) //nolint:gosec // after 1970
}

func newRecID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// New opens the recordings kept in o.Dir, or starts one; it completes a
// file a crash left open. Run starts recording.
func New(o Options) (*Recorder, error) {
	if o.Dir == "" {
		return nil, errors.New("history: no directory")
	}
	if o.KeyframeInterval == 0 {
		o.KeyframeInterval = DefaultKeyframeInterval
	}
	r := &Recorder{
		o: o, root: filepath.Join(o.Dir, recordingsDir),
		kick: make(chan struct{}, 1), lost: make(chan struct{}, 1), done: make(chan struct{}),
		q: make(chan item, queueLen), wdone: make(chan struct{}), recovered: make(chan struct{}),
		state: worldState{},
	}
	r.compress.Store(o.Compress)
	var err error
	if r.budget.abs, r.budget.pct, err = ParseLimit(o.Limit, DefaultLimit); err != nil {
		return nil, err
	}
	r.budget.conf = o.Limit
	if err := os.MkdirAll(r.root, 0o755); err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	pending, err := r.load()
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.trimLocked()
	r.mu.Unlock()
	go r.recoverPending(pending)
	go r.writer()
	return r, nil
}

// LocalID is the id of the local recording.
func (r *Recorder) LocalID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.local == nil {
		return ""
	}
	return r.local.id
}

// load finds the recordings, and the local one, which it creates when there
// is none. It reads only the summaries of the files; those left open by a
// crash are returned, to be completed in the background.
func (r *Recorder) load() ([]pendingFile, error) {
	entries, err := os.ReadDir(r.root)
	if err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	var pending []pendingFile
	type aged struct {
		rec   *recording
		first uint64
	}
	var all []aged
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), ".") {
			// an import that did not complete
			_ = os.RemoveAll(filepath.Join(r.root, e.Name()))
			continue
		}
		if dropPartialImport(filepath.Join(r.root, e.Name())) {
			continue
		}
		runs, err := r.openRecording(e.Name(), &pending)
		if err != nil {
			slog.Warn("history: recording not readable", "recording", e.Name(), "error", err)
			continue
		}
		for _, rec := range runs {
			// imports in the order they were imported; those from before
			// that was kept, and local recordings, by where their data starts
			first := uint64(rec.imported) //nolint:gosec // a time
			if first == 0 && len(rec.files) > 0 {
				first = rec.files[0].start
			}
			all = append(all, aged{rec, first})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].first < all[j].first })
	var local *recording
	for _, a := range all {
		if a.rec.local {
			if local != nil {
				r.demote(local) // one local recording: the newest
			}
			local = a.rec
			continue
		}
		r.recs = append(r.recs, a.rec)
	}
	if local == nil {
		var err error
		if local, err = r.newRecording(newRecID(), roleLocal, r.o.Node, ""); err != nil {
			return nil, err
		}
	}
	r.recs = append(r.recs, local)
	r.local = local
	// what is recorded next comes after what was, whatever the clock did
	r.last = max(r.last, local.last)
	return pending, nil
}

// dropPartialImport cleans up after an import whose placing a crash cut
// short (Recorder.place): a directory without recording.json that holds no
// recorded file is deleted; files recording.json names as imports that are
// not there are dropped from it, with their sidecars; and an import left
// without any file is deleted. It says whether dir is gone.
func dropPartialImport(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	has := map[string]bool{}
	recorded := false
	for _, e := range entries {
		has[e.Name()] = true
		if _, _, ok := fileStart(e.Name()); ok {
			recorded = true
		}
		if _, ok := isStoredName(e.Name()); ok {
			recorded = true
		}
	}
	metaPath := filepath.Join(dir, recordingMeta)
	b, err := os.ReadFile(metaPath)
	if errors.Is(err, fs.ErrNotExist) {
		if recorded {
			return false // not ours to judge: openRecording says
		}
		slog.Warn("history: an import cut short deleted", "dir", dir)
		return os.RemoveAll(dir) == nil
	}
	var info recordingInfo
	if err != nil || json.Unmarshal(b, &info) != nil {
		return false
	}
	changed := false
	for name := range info.Imports {
		if !has[name] {
			delete(info.Imports, name)
			changed = true
		}
	}
	if !changed {
		return false
	}
	if info.Role == roleImport && !recorded {
		slog.Warn("history: an import cut short deleted", "dir", dir)
		return os.RemoveAll(dir) == nil
	}
	slog.Warn("history: a run of an import cut short dropped", "dir", dir)
	nb, _ := json.Marshal(info)
	_ = writeFileSync(metaPath, nb)
	return false
}

// mtimeSlack is how much a file's modification time may be behind the
// times of the messages written to it last.
const mtimeSlack = time.Second

// pendingFile is a file a crash left open, in the recording it belongs to.
type pendingFile struct {
	rec *recording
	f   *segFile
}

// recoverPending completes and seals the files a crash left open, one
// after the other; each is read from once it is.
func (r *Recorder) recoverPending(pending []pendingFile) {
	defer close(r.recovered)
	for _, p := range pending {
		if err := r.recoverFile(p.f); err != nil {
			slog.Warn("history: file left open not recovered", "file", p.f.path, "error", err)
			// not read, but deleted over budget like any other
			p.f.recovering.Store(false)
			continue
		}
		st, err := os.Stat(p.f.path)
		if err != nil {
			p.rec.drop(p.f) // removed: nothing whole was in it
			continue
		}
		p.f.size.Store(st.Size())
		r.cache.forget(p.f.path)
		p.f.recovering.Store(false)
		p.rec.invalidate()
		r.gen.Add(1)
	}
}

// openRecording reads what a recording holds from the summaries of its
// files, a recording per run. Those a crash left open are added to
// pending, unread.
func (r *Recorder) openRecording(name string, pending *[]pendingFile) ([]*recording, error) {
	dir := filepath.Join(r.root, name)
	var info recordingInfo
	b, err := os.ReadFile(filepath.Join(dir, recordingMeta))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, err
	}
	id := cmp.Or(info.ID, name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	runs := map[string]*recording{}
	get := func(run string) *recording {
		rec := runs[run]
		if rec == nil {
			rec = &recording{id: id, dir: dir, run: run, local: info.Role == roleLocal && run == "", node: info.Node}
			runs[run] = rec
		}
		return rec
	}
	get("")
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(dir, name))
			continue
		}
		if run, ok := isStoredName(name); ok {
			sel, ok := info.Imports[name]
			if !ok {
				sel = storedSelection{AllChannels: true, Internal: true}
			}
			s, err := openStored(filepath.Join(dir, name), id, info.Node, sel)
			if err != nil {
				slog.Warn("history: stored import not readable", "file", name, "error", err)
				continue
			}
			rec := get(run)
			rec.stored, rec.files = s, s.segFiles()
			rec.imported = sel.Imported
			for _, f := range rec.files {
				rec.last = max(rec.last, f.start, f.fresh[1])
			}
			continue
		}
		start, run, ok := fileStart(name)
		if !ok {
			continue
		}
		rec := get(run)
		f := &segFile{path: filepath.Join(dir, name), start: start}
		st, err := os.Stat(f.path)
		if err != nil {
			continue
		}
		f.size.Store(st.Size())
		ix, err := readSegment(f.path, false)
		switch {
		case errors.Is(err, errNotSealed):
			// left open by a crash: completed and sealed in the
			// background. What it holds was written by when it was
			// changed last, give or take the coarse clock of the
			// file system.
			f.recovering.Store(true)
			*pending = append(*pending, pendingFile{rec, f})
			rec.last = max(rec.last, start, ns(st.ModTime().Add(mtimeSlack)))
		case err == nil:
			f.hindex = ix.hindex
			f.fresh, f.known = [2]uint64{ix.first, ix.last}, true
			rec.last = max(rec.last, start, ix.last)
		}
		rec.files = append(rec.files, f)
	}
	var out []*recording
	for _, run := range sortedKeys2(runs) {
		rec := runs[run]
		sort.Slice(rec.files, func(i, j int) bool { return rec.files[i].start < rec.files[j].start })
		if run != "" && len(rec.files) == 0 {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// fileName is the name of a file of a run starting at start.
func fileName(start uint64, run string) string {
	if run != "" {
		return fmt.Sprintf("%020d~%s.mcap", start, run)
	}
	return fmt.Sprintf("%020d.mcap", start)
}

func fileStart(name string) (start uint64, run string, ok bool) {
	s, ok := strings.CutSuffix(name, ".mcap")
	if !ok {
		return 0, "", false
	}
	s, run, _ = strings.Cut(s, "~")
	if len(s) != 20 {
		return 0, "", false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, run, err == nil
}

// recoverFile completes and seals a file a crash left open, its index
// rebuilt from what it holds.
func (r *Recorder) recoverFile(f *segFile) error {
	w, err := recoverSegment(f.path)
	if err != nil || w == nil {
		return err
	}
	idx, err := rebuildIndex(w.ix)
	if err != nil {
		slog.Warn("history: index of a recovered file", "file", f.path, "error", err)
	}
	if err := w.seal(idx); err != nil {
		return err
	}
	f.mu.Lock()
	f.hindex, f.fresh, f.known = idx, [2]uint64{w.ix.first, w.ix.last}, true
	f.mu.Unlock()
	slog.Info("history: file left open by a crash completed", "file", f.path, "messages_until", w.ix.last)
	return nil
}

// recordingDir is the directory of the recording of an id: that of a
// recording already held, else one named by the engine. An id is chosen by
// whoever made the file, so it never names a path itself.
func (r *Recorder) recordingDir(id string) string {
	for _, rec := range r.recs {
		if rec.id == id {
			return rec.dir
		}
	}
	h := sha256.Sum256([]byte(id))
	return filepath.Join(r.root, hex.EncodeToString(h[:16]))
}

func (r *Recorder) newRecording(id, role, node, label string) (*recording, error) {
	dir := r.recordingDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	b, _ := json.Marshal(recordingInfo{ID: id, Role: role, Node: node, Label: label, Created: time.Now().UnixNano()})
	if err := writeFileSync(filepath.Join(dir, recordingMeta), b); err != nil {
		return nil, fmt.Errorf("history: %w", err)
	}
	return &recording{id: id, dir: dir, local: role == roleLocal, node: node}, nil
}

func writeFileSync(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// demote makes a recording recorded earlier read only: an import of the
// node's own past.
func (r *Recorder) demote(rec *recording) {
	rec.local = false
	info := recordingInfo{Node: rec.node, Created: time.Now().UnixNano()}
	if b, err := os.ReadFile(filepath.Join(rec.dir, recordingMeta)); err == nil {
		_ = json.Unmarshal(b, &info)
	}
	info.Role = roleImport
	b, _ := json.Marshal(info)
	if err := writeFileSync(filepath.Join(rec.dir, recordingMeta), b); err != nil {
		slog.Warn("history: demote recording", "recording", rec.id, "error", err)
	}
}

// computeBudget is the storage the budget may use: the configured limit,
// but never so much that less than a tenth of the disk stays free.
func (r *Recorder) computeBudget(b *budget, used uint64) {
	b.bytes = b.abs
	total, free, err := fsSpace(r.o.Dir)
	if err != nil {
		if b.pct > 0 {
			slog.Warn("history: statfs", "dir", r.o.Dir, "error", err)
			b.bytes = DefaultLimit
		}
		return
	}
	if b.pct > 0 {
		b.bytes = total / 100 * b.pct
	}
	floor := total / 10
	if room := used + free; room > floor {
		b.bytes = min(b.bytes, room-floor)
	} else {
		b.bytes = 0
	}
}

// Budget is the storage the recordings may use now.
func (r *Recorder) Budget() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var used uint64
	for _, rec := range r.recs {
		used += rec.bytes()
	}
	r.computeBudget(&r.budget, used)
	return r.budget.bytes
}

// ---------------------------------------------------------------------------
// recording

// next is the time the next record is given: want, or a nanosecond after
// the last one when that is later. Called with clockMu held.
func (r *Recorder) next(want uint64) uint64 {
	t := max(want, r.last+1)
	r.last = t
	return t
}

// enqueue hands an item to the writer; when it is behind by queueLen, the
// item is dropped. Never blocks.
func (r *Recorder) enqueue(it item) bool {
	select {
	case r.q <- it:
		return true
	default:
		r.dropped.Add(1)
		return false
	}
}

// lostRow notes that a change of the world was lost (the queue full, or
// not written): the writer's state misses it, an expiry say, and a keyframe
// of that state would bring back what is gone. The next keyframe is of the
// head instead, and one is asked for: Run takes it at most once each
// keyframeRetry, however many changes are lost. Never blocks.
func (r *Recorder) lostRow() {
	r.stale.Store(true)
	select {
	case r.lost <- struct{}{}:
	default:
	}
}

// Record records one change. It marshals now, so the record is the entity as
// it is at this instant even if it is changed in place later. Called under
// the world lock: it never waits for the store.
func (r *Recorder) Record(id string, e *pb.Entity, change pb.EntityChange) {
	if r == nil || change == pb.EntityChange_EntityChangeHeartbeat || change == pb.EntityChange_EntityChangeUnobserved || r.paused.Load() {
		return
	}
	if e == nil {
		e = &pb.Entity{Id: id}
	}
	r.clockMu.Lock()
	t := r.next(nowNS())
	b, err := encodeRow(e, change, t)
	if err != nil {
		r.clockMu.Unlock()
		r.dropped.Add(1)
		return
	}
	if !r.enqueue(item{kind: itemMessage, msg: worldRow(b, rowFresh(change, e, t), t)}) {
		r.lostRow()
	}
	r.clockMu.Unlock()

}

// otelMessage is a message of logs, spans or metrics recorded at t.
func otelMessage(topic string, data []byte, t uint64) pendingMessage {
	schema := logsSchema
	switch topic {
	case TopicTraces:
		schema = tracesSchema
	case TopicMetrics:
		schema = metricsSchema
	}
	return pendingMessage{topic: topic, schema: schema, encoding: "protobuf", compressed: true, logT: t, pubT: t, data: data}
}

// sampleMessage is a recorded sample of a component of an entity: the
// marshalled EntityChangeEvent, at its fresh and accepted time.
func sampleMessage(e *pb.Entity, component string, fresh, acc uint64, data []byte) pendingMessage {
	return pendingMessage{
		topic: RawTopic(e.GetId(), component), schema: rawSchema, encoding: "protobuf",
		meta:       map[string]string{"entity": e.GetId(), "component": component},
		compressed: !isMedia(e), logT: fresh, pubT: acc, data: data,
	}
}

// RecordSample records one sample: e, the entity carrying the value of a
// sampled component (and nothing else of the entity but its id and
// lifetime), as the engine accepted it at now. data is the marshalled
// world.EntityChangeEvent of it. Called under the stream hub's lock: it
// never waits for the store.
func (r *Recorder) RecordSample(e *pb.Entity, component int32, now time.Time, data []byte) {
	if r == nil || r.paused.Load() {
		return
	}
	t := ns(now)
	fresh := t
	if f := e.GetLifetime().GetFresh(); f.IsValid() {
		fresh = ns(f.AsTime())
	}
	r.enqueue(item{kind: itemMessage, msg: sampleMessage(e, ComponentName(component), fresh, t, data)})
}

// SampleEvent is what RecordSample records of a sample.
func SampleEvent(e *pb.Entity, now time.Time) ([]byte, error) {
	return proto.Marshal(&pb.EntityChangeEvent{Entity: e, T: pb.EntityChange_EntityChangeUpdated, Now: tsOf(ns(now))})
}

// isMedia: a sample of video or images, compressed already.
func isMedia(e *pb.Entity) bool {
	return e.GetVideoFrame() != nil || e.GetImage() != nil
}

// RecordLogs records one marshalled OTLP LogsData message (see
// pkg/otelrecord). It is placed at the time it is recorded; the records
// carry their own. Never blocks.
func (r *Recorder) RecordLogs(_ uint64, data []byte) {
	r.recordOTel(TopicLogs, data)
}

// RecordSpans records one marshalled OTLP TracesData message, as
// RecordLogs. Never blocks.
func (r *Recorder) RecordSpans(_ uint64, data []byte) {
	r.recordOTel(TopicTraces, data)
}

// RecordMetrics records one marshalled OTLP MetricsData message, as
// RecordLogs. Never blocks.
func (r *Recorder) RecordMetrics(_ uint64, data []byte) {
	r.recordOTel(TopicMetrics, data)
}

func (r *Recorder) recordOTel(topic string, data []byte) {
	if r == nil || r.paused.Load() {
		return
	}
	r.clockMu.Lock()
	r.enqueue(item{kind: itemMessage, msg: otelMessage(topic, data, r.next(nowNS()))})
	r.clockMu.Unlock()
}

// keyframe starts the next file with a keyframe of the recorder's state;
// seeded, the state is the head's first (see Options.Snapshot), as it always
// is after a change was lost (lostRow). It never
// waits for the writer: it is called under clockMu, and seeded under the
// world lock, which Record and every Push need. It returns false when the
// queue had no room for it, to be tried again (Run), and true when it was
// queued or recording is paused.
func (r *Recorder) keyframe(seed bool) bool {
	if r.paused.Load() {
		return true
	}
	if len(r.q) == cap(r.q) {
		// no room: not worth a snapshot of the head under the world lock
		r.dropped.Add(1)
		return false
	}
	if r.stale.Load() {
		seed = true // the writer's state missed a change: the head's
	}
	if !seed || r.o.Snapshot == nil {
		r.clockMu.Lock()
		defer r.clockMu.Unlock()
		t := r.next(nowNS())
		return r.enqueue(item{kind: itemKeyframe, msg: pendingMessage{logT: t, pubT: t}})
	}
	queued := true
	// the world lock is taken first, then clockMu, as for Record
	r.o.Snapshot(func(marshal func(now time.Time) ([]byte, error)) {
		r.clockMu.Lock()
		defer r.clockMu.Unlock()
		t := r.next(nowNS())
		data, err := marshal(time.Unix(0, int64(t))) //nolint:gosec // fits until 2262
		if err != nil {
			r.dropped.Add(1)
			return
		}
		queued = r.enqueue(item{kind: itemKeyframe, seed: data, msg: pendingMessage{logT: t, pubT: t}})
		if queued {
			// a change lost before was made under the world lock, held
			// here, so the head has it; one lost after is noted after
			r.stale.Store(false)
		}
	})
	return queued
}

// Run records keyframes and keeps the budget until stop is closed; Done is
// closed when it returns, the open file sealed. The engine never closes
// stop: it is crash-only; tests do.
func (r *Recorder) Run(stop <-chan struct{}) {
	defer close(r.done)
	// a keyframe the queue had no room for is owed, and tried again until
	// it is queued: seeded if any of those owed was
	var retry <-chan time.Time
	owedSeed := false
	// seededAt: when a seeded keyframe was last tried. While the
	// writer stalls or fails, changes are lost one after another, and a
	// snapshot of the head for each would hold the world lock most of the
	// time: one is taken at most each keyframeRetry, and the losses in
	// between are owed to the next.
	var seededAt time.Time
	keyframe := func(seed bool) {
		seed = seed || owedSeed || r.stale.Load()
		if seed {
			seededAt = time.Now()
		}
		if r.keyframe(seed) {
			retry, owedSeed = nil, false
			return
		}
		owedSeed = seed
		if retry == nil {
			retry = time.After(keyframeRetry)
		}
	}
	keyframe(true)
	kf := time.NewTicker(r.o.KeyframeInterval)
	defer kf.Stop()
	trim := time.NewTicker(trimInterval)
	defer trim.Stop()
	for {
		select {
		case <-stop:
			r.q <- item{kind: itemStop}
			<-r.wdone
			return
		case <-kf.C:
			keyframe(false)
		case <-retry:
			retry = nil
			keyframe(false)
		case <-r.kick:
			keyframe(true)
			kf.Reset(r.o.KeyframeInterval)
		case <-r.lost:
			if retry != nil {
				owedSeed = true // the keyframe owed is taken soon enough
				break
			}
			if wait := keyframeRetry - time.Since(seededAt); wait > 0 {
				owedSeed, retry = true, time.After(wait)
				break
			}
			keyframe(true)
		case <-trim.C:
			r.trim()
		}
	}
}

// requestKeyframe asks for a keyframe of the head now.
func (r *Recorder) requestKeyframe() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Flush waits until what was recorded so far is written and synced.
func (r *Recorder) Flush() {
	done := make(chan struct{})
	select {
	case r.q <- item{kind: itemSync, done: done}:
	case <-r.wdone:
		return
	case <-time.After(10 * time.Second):
		return
	}
	select {
	case <-done:
	case <-r.wdone:
	case <-time.After(10 * time.Second):
	}
}

// Done is closed once Run returned.
func (r *Recorder) Done() <-chan struct{} { return r.done }

// ---------------------------------------------------------------------------
// the writer

const (
	itemMessage = iota
	itemKeyframe
	itemSync
	itemClear
	itemStop
)

type item struct {
	kind int
	msg  pendingMessage
	seed []byte // of a keyframe: the head, to seed the state with
	done chan struct{}
	// of a clear: the writer writes nothing more until it is closed, so
	// that it does not start a file in a recording about to be deleted
	resume <-chan struct{}
}

// writer writes what is recorded, in the order given, to the local
// recording's open file, starting a new one with every keyframe: one of
// the state it keeps by applying what it writes.
func (r *Recorder) writer() {
	defer close(r.wdone)
	var cur *segFile
	var lastSync time.Time
	dirty := false
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()

	seal := func() {
		if cur == nil {
			return
		}
		w := cur.writer()
		if err := w.seal(nil); err != nil {
			slog.Warn("history: seal", "file", cur.path, "error", err)
		}
		cur.mu.Lock()
		cur.w, cur.hindex = nil, w.ix.hindex
		cur.fresh, cur.known = [2]uint64{w.ix.first, w.ix.last}, true
		cur.mu.Unlock()
		cur.size.Store(w.off)
		cur = nil
	}
	// rotate starts a file at t with a keyframe of the state
	rotate := func(t uint64) bool {
		seal()
		r.state.prune(t)
		kf := worldRow(r.state.keyframe(nil), t, t)
		r.mu.RLock()
		rec := r.local
		r.mu.RUnlock()
		meta := segmentMeta{Recording: rec.id, Node: r.o.Node}
		if r.compress.Load() {
			meta.Compression = "zstd"
		}
		path := filepath.Join(rec.dir, fileName(t, ""))
		w, err := createSegment(path, meta, &kf)
		if errors.Is(err, os.ErrExist) {
			// the same instant as one already: a nanosecond on
			path = filepath.Join(rec.dir, fileName(t+1, ""))
			w, err = createSegment(path, meta, &kf)
		}
		if err != nil {
			slog.Warn("history: start file", "file", path, "error", err)
			return false
		}
		f := &segFile{path: path, start: t, w: w}
		f.size.Store(w.off)
		rec.mu.Lock()
		rec.files = append(rec.files, f)
		rec.mu.Unlock()
		rec.invalidate()
		cur = f
		dirty = true
		return true
	}
	write := func(it item) {
		m := &it.msg
		if cur == nil || (r.o.Snapshot == nil && m.pubT >= cur.start+uint64(r.o.KeyframeInterval)) {
			if !rotate(m.pubT) {
				r.dropped.Add(1)
				if m.topic == TopicWorld {
					r.lostRow()
				}
				return
			}
		}
		w := cur.writer()
		if err := w.add(m); err != nil {
			r.dropped.Add(1)
			if m.topic == TopicWorld {
				r.lostRow()
			}
			slog.Warn("history: write", "file", cur.path, "error", err)
			return
		}
		if m.topic == TopicWorld {
			r.state.applyRow(m.data, m.logT, m.pubT)
			// a late row lies where the fresh state in hand has moved past
			r.mu.RLock()
			rec := r.local
			r.mu.RUnlock()
			if rec != nil {
				rec.cache(Fresh).lateAt(m.logT)
			}
		}
		cur.size.Store(w.off)
		if span, size, ok := w.chunkOpenFor(); ok && (span >= chunkSpan || size >= chunkSize) {
			if err := w.closeChunk(); err != nil {
				slog.Warn("history: write", "file", cur.path, "error", err)
			}
		}
		dirty = true
	}
	sync := func() {
		if cur != nil && dirty {
			if err := cur.writer().sync(); err != nil {
				slog.Warn("history: sync", "file", cur.path, "error", err)
			}
		}
		dirty, lastSync = false, time.Now()
	}

	for {
		select {
		case it := <-r.q:
			switch it.kind {
			case itemMessage:
				write(it)
			case itemKeyframe:
				if it.seed != nil {
					r.state = worldState{}
					r.state.applyKeyframe(it.seed, it.msg.logT)
				}
				rotate(it.msg.logT)
			case itemSync:
				sync()
				close(it.done)
			case itemClear:
				if cur != nil {
					_ = cur.writer().f.Close()
					cur = nil
				}
				r.state = worldState{}
				close(it.done)
				if it.resume != nil {
					<-it.resume
				}
			case itemStop:
				seal()
				return
			}
		case <-tick.C:
			if cur != nil {
				w := cur.writer()
				if span, _, ok := w.chunkOpenFor(); ok && (nowNS() > w.open.start+chunkSpan || span >= chunkSpan) {
					if err := w.closeChunk(); err != nil {
						slog.Warn("history: write", "file", cur.path, "error", err)
					}
					dirty = true
				}
			}
			if dirty && time.Since(lastSync) >= syncInterval {
				sync()
			}
		}
	}
}

// ---------------------------------------------------------------------------
// budgets

func (r *Recorder) trim() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trimLocked()
}

// trimLocked deletes the oldest files while the recordings are over the
// budget: imports first, whole, the earliest imported first, while they
// take more than the room for imports (importRoomLocked), then the local
// recording's oldest sealed files, while it alone is over the budget.
func (r *Recorder) trimLocked() { r.trimKeepingLocked(nil) }

// trimKeepingLocked is trimLocked, never deleting the imports in keep: those
// just placed, which were held of the room (their sidecars may take a little
// more than was held).
func (r *Recorder) trimKeepingLocked(keep map[*recording]bool) {
	var used, imports uint64
	for _, rec := range r.recs {
		s := rec.bytes()
		used += s
		if !rec.local {
			imports += s
		}
	}
	r.computeBudget(&r.budget, used)
	b := r.budget.bytes
	var local uint64
	if r.local != nil {
		local = r.local.bytes()
	}
	for len(r.recs) > 1 && !r.recs[0].local && !keep[r.recs[0]] && imports > 0 && imports > importRoomFor(b, local) {
		old := r.recs[0]
		s := old.bytes()
		if err := r.removeRun(old); err != nil {
			slog.Warn("history: delete import over budget", "recording", old.id, "error", err)
			break
		}
		slog.Info("history: import deleted, over budget", "recording", old.id)
		imports -= min(imports, s)
		used -= min(used, s)
		r.recs = r.recs[1:]
		r.gen.Add(1)
	}
	for used > b {
		f := r.local.oldestSealed()
		if f == nil {
			break
		}
		s := uint64(f.size.Load()) //nolint:gosec // a size
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("history: delete file over budget", "file", f.path, "error", err)
			break
		}
		r.local.drop(f)
		r.cache.forget(f.path)
		r.gen.Add(1)
		used -= min(used, s)
	}
	if noRoom := b == 0; noRoom != r.noRoom {
		r.noRoom = noRoom
		if noRoom {
			slog.Warn("history: no room left on the disk, keeping the least", "dir", r.o.Dir)
		} else {
			slog.Info("history: room on the disk again", "budget_bytes", b)
		}
	}
}

// removeRun deletes a run's files, and its directory once no run is left
// in it.
func (r *Recorder) removeRun(rec *recording) error {
	if s := rec.stored; s != nil {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, f := range rec.snapshotFiles() {
		if f.view != nil {
			continue
		}
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		r.cache.forget(f.path)
	}
	rec.mu.Lock()
	rec.files = nil
	rec.mu.Unlock()
	entries, err := os.ReadDir(rec.dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if _, _, ok := fileStart(e.Name()); ok {
			return nil
		}
		if _, ok := isStoredName(e.Name()); ok {
			return nil
		}
	}
	if r.local != nil && r.local.dir == rec.dir {
		return nil
	}
	return os.RemoveAll(rec.dir)
}

func (rec *recording) bytes() uint64 {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var s uint64
	for _, f := range rec.files {
		s += uint64(f.size.Load()) //nolint:gosec // a size
	}
	return s
}

func (rec *recording) oldestSealed() *segFile {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	// never the open file, nor the last: what a keyframe is read from;
	// nor one being recovered
	if len(rec.files) < 2 || rec.files[0].writer() != nil || rec.files[0].recovering.Load() {
		return nil
	}
	return rec.files[0]
}

func (rec *recording) drop(f *segFile) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for i, g := range rec.files {
		if g == f {
			rec.files = append(rec.files[:i:i], rec.files[i+1:]...)
			break
		}
	}
	rec.invalidate()
}

// snapshotFiles are the recording's files as they are now, but for those
// still being recovered.
func (rec *recording) snapshotFiles() []*segFile {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make([]*segFile, 0, len(rec.files))
	for _, f := range rec.files {
		if !f.recovering.Load() {
			out = append(out, f)
		}
	}
	return out
}

// SetLimit changes the budget (see Options.Limit) and applies it at once;
// "" goes back to the limit the recorder was started with.
func (r *Recorder) SetLimit(limit string) error {
	if limit == "" {
		limit = r.o.Limit
	}
	abs, pct, err := ParseLimit(limit, DefaultLimit)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.budget.abs, r.budget.pct, r.budget.conf = abs, pct, limit
	r.trimLocked()
	slog.Info("history: storage limit", "limit", limit, "budget_bytes", r.budget.bytes)
	return nil
}

// SetCompression turns compressing what is not media on or off, from the
// next file on.
func (r *Recorder) SetCompression(on bool) { r.compress.Store(on) }

// ---------------------------------------------------------------------------
// control

// SetPaused stops recording (on): changes, logs, spans and frames are not
// recorded. Resuming (off) records a keyframe of the head first, as the
// changes missed in between can't be applied. The state is not kept across
// a restart: a node always starts recording.
func (r *Recorder) SetPaused(on bool) {
	if r.paused.Swap(on) == on {
		return
	}
	if on {
		slog.Info("history: recording stopped")
		return
	}
	slog.Info("history: recording resumed")
	r.requestKeyframe()
}

// Paused reports whether recording is stopped by SetPaused.
func (r *Recorder) Paused() bool { return r.paused.Load() }

// Clear deletes the recorded history, imports included, and starts a new
// recording with the next keyframe.
func (r *Recorder) Clear() {
	done, resume := make(chan struct{}), make(chan struct{})
	r.q <- item{kind: itemClear, done: done, resume: resume}
	<-done
	// the writer waits until the new local recording is in place
	defer close(resume)
	r.mu.Lock()
	for _, rec := range r.recs {
		if err := os.RemoveAll(rec.dir); err != nil {
			slog.Warn("history: delete recording", "recording", rec.id, "error", err)
		}
	}
	r.recs = nil
	r.gen.Add(1)
	rec, err := r.newRecording(newRecID(), roleLocal, r.o.Node, "")
	if err != nil {
		slog.Error("history: start recording", "error", err)
	} else {
		r.recs, r.local = []*recording{rec}, rec
	}
	r.cache.clear()
	r.trimLocked()
	r.mu.Unlock()
	r.requestKeyframe()
}

// Stats is the recorder's state for HistoryService.Range.
type Stats struct {
	// Min and Max: the span recorded, fresh (see Span)
	Min, Max uint64
	Bytes    uint64
	Budget   uint64
	// Segments counts the recordings: the local one and the imports.
	Segments int
	Dropped  uint64
	Paused   bool
}

func (r *Recorder) Stats() Stats {
	r.mu.RLock()
	recs := append([]*recording(nil), r.recs...)
	st := Stats{Budget: r.budget.bytes, Dropped: r.dropped.Load(), Paused: r.paused.Load()}
	r.mu.RUnlock()
	st.Min, st.Max = r.span(recs, Fresh)
	ids := map[string]bool{}
	for _, rec := range recs {
		st.Bytes += rec.bytes()
		ids[rec.id] = true
	}
	st.Segments = len(ids)
	return st
}

// Span is the time the recordings span on a timeline: their first and last
// messages', 0 when nothing is recorded.
func (r *Recorder) Span(tl Timeline) (first, last uint64) {
	return r.span(r.snapshotRecs(), tl)
}

// freshSpan is the first and last log time of a file.
func (r *Recorder) freshSpan(f *segFile) (first, last uint64, ok bool) {
	if w := f.writer(); w != nil {
		w.ix.mu.RLock()
		defer w.ix.mu.RUnlock()
		return w.ix.first, w.ix.last, w.ix.first > 0
	}
	f.mu.Lock()
	known, fr := f.known, f.fresh
	f.mu.Unlock()
	if known {
		return fr[0], fr[1], fr[0] > 0
	}
	ix, err := r.fileIndex(f)
	if err != nil {
		return 0, 0, false
	}
	f.mu.Lock()
	f.fresh, f.known = [2]uint64{ix.first, ix.last}, true
	f.mu.Unlock()
	return ix.first, ix.last, ix.first > 0
}

// span is the time the recordings span: their first and last messages', 0
// when nothing is recorded.
// On the fresh timeline, values before realTimeFloor do not count.
func (r *Recorder) span(recs []*recording, tl Timeline) (first, last uint64) {
	for _, rec := range recs {
		files := rec.snapshotFiles()
		if len(files) == 0 {
			continue
		}
		if tl == Accepted {
			if first == 0 || files[0].start < first {
				first = files[0].start
			}
			lf := files[len(files)-1]
			if w := lf.writer(); w != nil {
				w.ix.mu.RLock()
				last = max(last, w.ix.lastPub, lf.start)
				w.ix.mu.RUnlock()
			} else if ix, err := r.fileIndex(lf); err == nil {
				last = max(last, ix.lastAccepted(), lf.start)
			}
			continue
		}
		for _, f := range files {
			if a, b, ok := r.freshSpan(f); ok {
				// default versions are no start of the history: the file's
				// is (it begins when its first change was accepted)
				if a < realTimeFloor && f.start >= realTimeFloor {
					a, b = f.start, max(b, f.start)
				}
				if first == 0 || a < first {
					first = a
				}
				last = max(last, b)
			}
		}
	}
	return first, last
}

// ---------------------------------------------------------------------------
// indexes of sealed files

// indexCache keeps the indexes of the files read last, the least
// recently used let go first, up to cachedIndexBytes. A file's message
// index is ~16 bytes a message: a minute of a camera sending many small
// frames is a megabyte, and scrubbing an hour reads sixty of them.
type indexCache struct {
	mu     sync.Mutex
	lru    list.List // of *cachedIndex, the most recently used first
	byPath map[string]*list.Element
	bytes  int
}

type cachedIndex struct {
	path  string
	ix    *fileIndex
	bytes int
}

const (
	cachedIndexBytes = 128 << 20
	cachedIndexes    = 256
)

// memSize is about what an index takes in memory.
func (ix *fileIndex) memSize() int {
	n := 1 << 10
	for _, c := range ix.chunks {
		n += 256
		for _, es := range c.index {
			n += 16*cap(es) + 32
		}
	}
	for _, sc := range ix.schemas {
		n += len(sc.Data) + 64
	}
	return n
}

func (c *indexCache) get(path string) *fileIndex {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.byPath[path]
	if el == nil {
		return nil
	}
	c.lru.MoveToFront(el)
	return el.Value.(*cachedIndex).ix
}

func (c *indexCache) put(path string, ix *fileIndex) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byPath == nil {
		c.byPath = map[string]*list.Element{}
	}
	c.remove(path)
	ci := &cachedIndex{path: path, ix: ix, bytes: ix.memSize()}
	c.byPath[path] = c.lru.PushFront(ci)
	c.bytes += ci.bytes
	// the one just read stays, however large
	for c.lru.Len() > 1 && (c.bytes > cachedIndexBytes || c.lru.Len() > cachedIndexes) {
		c.remove(c.lru.Back().Value.(*cachedIndex).path)
	}
}

func (c *indexCache) remove(path string) {
	if el := c.byPath[path]; el != nil {
		c.bytes -= el.Value.(*cachedIndex).bytes
		c.lru.Remove(el)
		delete(c.byPath, path)
	}
}

func (c *indexCache) forget(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(path)
}

func (c *indexCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lru.Init()
	c.byPath, c.bytes = nil, 0
}

// fileIndex is a file's MCAP index: the writer's as it is now for the open
// file, a sealed file's as read.
func (r *Recorder) fileIndex(f *segFile) (*fileIndex, error) {
	if f.view != nil {
		return f.view.s.fileIndex(f.view.k), nil
	}
	if w := f.writer(); w != nil {
		return w.ix.snapshot(), nil
	}
	if ix := r.cache.get(f.path); ix != nil {
		return ix, nil
	}
	ix, err := openSegment(f.path)
	if err != nil {
		return nil, err
	}
	r.cache.put(f.path, ix)
	return ix, nil
}

// indexOf is a file's own index (world.HistoryIndex): the writer's so far
// for the open file; a sealed file's attachment, or, without one, rebuilt
// from its messages and kept.
func (r *Recorder) indexOf(f *segFile) (*pb.HistoryIndex, error) {
	if f.view != nil {
		return f.view.s.index(f.view.k), nil
	}
	if w := f.writer(); w != nil {
		return w.liveIndex(), nil
	}
	f.mu.Lock()
	idx := f.hindex
	f.mu.Unlock()
	if idx != nil {
		return idx, nil
	}
	ix, err := r.fileIndex(f)
	if err != nil {
		return nil, err
	}
	idx = ix.hindex
	if idx == nil {
		if idx, err = rebuildIndex(ix); err != nil {
			return nil, err
		}
		slog.Info("history: index rebuilt", "file", f.path)
	}
	f.mu.Lock()
	f.hindex = idx
	f.mu.Unlock()
	return idx, nil
}
