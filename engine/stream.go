package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/engine/behavior"
	"github.com/projectqai/hydris/engine/history"
	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Streams carry every value of a component of an entity to the sessions
// reading it: see proto/stream.proto for the model. The hub runs them in
// memory:
//
//   - a sample (a value of a sampled component) written by Push or a
//     session is accepted here, without the world lock: its fresh stamped
//     when it has none, a duplicate (entity, component, fresh) dropped. It
//     is recorded (engine/history), retained, and handed to every reader of
//     its component, into the reader's queue (sbReader.offer). A few reach
//     head as a preview (sbPreview).
//   - a value of any other component is reconciled under the world lock as
//     on a push; what was accepted is handed to the readers of its
//     component from there, so that the values of an entity reach a reader
//     in the order they were written.
//   - per (entity, component) the hub retains the values since the last
//     keyframe, else the latest one; a new reader gets them first. What
//     all streams retain together is capped (sbMaxRetained): past it, the
//     streams written longest ago lose what they retain first. A stream
//     nobody reads or writes for sbIdle is forgotten, and so are an
//     entity's when it expires, and every stream on a reset.
//
// Locks, in this order: the world lock, the hub's (h.mu: the maps), a
// stream's (st.mu: what it retains, its readers; several only in key
// order), a reader's (r.mu). A sample takes only its stream's and its
// readers': streams are written in parallel, each in order.

const (
	sbDefaultBuffer = 1024      // undelivered values per reader
	sbMaxBuffer     = 65536     //
	sbMaxKeep       = 1024      // retained values per (entity, component), at most
	sbMaxKeepBytes  = 64 << 20  // retained bytes per (entity, component), at most
	sbMaxRetained   = 512 << 20 // retained bytes of all streams together, at most
	sbMaxBatch      = 256       // values per read response
	sbMaxBatchBytes = 1 << 20   // bytes of values per read response, but for a single larger one
	// sbMaxValueBytes bounds one value written (stream.proto); a larger one
	// rejects its request
	sbMaxValueBytes = 16 << 20
	// sbMaxMessageBytes bounds a request or response of the stream service:
	// a write of several values at their largest, and a read response
	sbMaxMessageBytes = 64 << 20
	// freshes remembered per stream, to drop duplicates: at least what a
	// stream retains, so that a peer replaying its retained values on a
	// reconnect (federation) is not taken for late samples
	sbRecent           = sbMaxKeep
	sbSweepInterval    = 30 * time.Second
	sbIdle             = time.Minute // a stream without samples or readers is forgotten after this
	sbDefaultHeartbeat = 30 * time.Second
	sbPreviewInterval  = 5 * time.Second // a preview of a stream in head at most this often
	sbStatusInterval   = time.Second     // StreamComponent.last updated at most this often
	sbLatencyWindow    = 10 * time.Second
	// sbLatencyRecent is how far back the latency a stream reports
	// (StreamComponent latency_ms) looks: its sbLatencyPercentile of the
	// latencies measured that recently
	sbLatencyRecent     = 5 * time.Second
	sbLatencyPercentile = 95
	sbLatencyKept       = 1024 // latencies kept per kind, at most
)

// how long a reader stays listed on its entity after it stopped reading,
// so that one that reconnects, or polls with Read1, does not make the
// producer stop and start
const sbLinger = 5 * time.Second

var (
	entityFields = (&pb.Entity{}).ProtoReflect().Descriptor().Fields()
	fdLifetime   = entityFields.ByName("lifetime")
	fdController = entityFields.ByName("controller")

	videoFrameNum = int32(pb.EntityComponent_EntityComponentVideoFrame)
	imageNum      = int32(pb.EntityComponent_EntityComponentImage)
	streamNum     = int32(pb.EntityComponent_EntityComponentStream)
)

// componentFields lists the components set on e: every field but its id
// and lifetime.
func componentFields(e *pb.Entity) []protoreflect.FieldDescriptor {
	var out []protoreflect.FieldDescriptor
	e.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if fd.Name() != "id" && fd != fdLifetime {
			out = append(out, fd)
		}
		return true
	})
	return out
}

// reconciledFields lists the components of e that are reconciled into
// head: every component but the sampled ones and Controller, which says who
// wrote a value (stamped by the engine) and is not a component of its own.
// A write with none of these takes no world lock.
func reconciledFields(e *pb.Entity) []protoreflect.FieldDescriptor {
	var out []protoreflect.FieldDescriptor
	for _, fd := range componentFields(e) {
		if fd != fdController && !behavior.IsSampled(int32(fd.Number())) {
			out = append(out, fd)
		}
	}
	return out
}

// valueOf is the entity carrying one component of e (a copy), with e's id
// and a copy of its lifetime.
func valueOf(e *pb.Entity, fd protoreflect.FieldDescriptor) *pb.Entity {
	v := &pb.Entity{Id: e.Id}
	if e.Lifetime != nil {
		v.Lifetime = proto.Clone(e.Lifetime).(*pb.Lifetime)
	}
	v.ProtoReflect().Set(fd, protoreflect.ValueOfMessage(proto.Clone(e.ProtoReflect().Get(fd).Message().Interface()).ProtoReflect()))
	return v
}

// sbIsKeyframe: a value a reader can start at. Only video frames depend on
// earlier ones; they say.
func sbIsKeyframe(e *pb.Entity) bool {
	if v := e.GetVideoFrame(); v != nil {
		return v.GetKeyframe()
	}
	return true
}

// sbPreview says whether a sample also goes to head, given when the last
// preview of its stream did: the latest video keyframe or image every
// sbPreviewInterval; no other samples (manual control frames are read
// through sessions only, by the vehicle's controller and by federation).
func sbPreview(n int32, e *pb.Entity, last, now time.Time) bool {
	switch pb.EntityComponent(n) {
	case pb.EntityComponent_EntityComponentVideoFrame:
		return e.GetVideoFrame().GetKeyframe() && now.Sub(last) >= sbPreviewInterval
	case pb.EntityComponent_EntityComponentImage:
		return now.Sub(last) >= sbPreviewInterval
	}
	return false
}

type sbKey struct {
	entity    string
	component int32
}

func (k sbKey) name() string { return history.ComponentName(k.component) }

// SetStreamLinger sets how long a reader stays listed on its entity after
// it stopped reading (sbLinger by default). For tests.
func (s *WorldServer) SetStreamLinger(d time.Duration) {
	h := s.sb()
	h.mu.Lock()
	h.linger = d
	h.mu.Unlock()
}

// sbValue is one value written, as handed to readers.
type sbValue struct {
	key      sbKey
	e        *pb.Entity // its id, lifetime and the component; not changed after
	at       int64      // when the hub accepted it: unique, increasing, the cursor
	keyframe bool
	size     int
}

func (v *sbValue) expired(now time.Time) bool {
	u := v.e.GetLifetime().GetUntil()
	return u.IsValid() && !u.AsTime().After(now)
}

// sbStream is what the hub knows of one (entity, component). Its fields
// are guarded by mu.
type sbStream struct {
	mu   sync.Mutex
	gone bool // forgotten by the hub: a writer that holds it looks again

	// the readers of it: those in h.readers[key], changed with both h.mu
	// and mu held
	readers []*sbReader

	last    int64 // fresh of the newest sample
	stamped int64 // the last fresh the hub stamped

	recent  map[int64]struct{} // freshes of recent samples
	order   []int64            // the same, oldest first
	kept    []*sbValue         // retained
	bytes   int
	preview time.Time
	written time.Time

	latency, latencyPrev uint32 // ms, this window's maximum and the last one's
	latencyAt            time.Time
	// the latencies of the last sbLatencyRecent, of samples and of the
	// changes citing them apart: their percentiles are what is reported
	sampled, cited latencies
}

// latencies are the latencies measured recently, oldest first.
type latencies struct {
	at []int64  // when measured, ns
	ms []uint32 // the latency
}

func (l *latencies) add(now time.Time, ms uint32) {
	l.trim(now)
	if len(l.ms) >= sbLatencyKept {
		l.at, l.ms = l.at[1:], l.ms[1:]
	}
	l.at = append(l.at, now.UnixNano())
	l.ms = append(l.ms, ms)
}

// trim forgets what is older than sbLatencyRecent.
func (l *latencies) trim(now time.Time) {
	cut := now.Add(-sbLatencyRecent).UnixNano()
	i := 0
	for i < len(l.at) && l.at[i] < cut {
		i++
	}
	if i > 0 {
		l.at = append(l.at[:0], l.at[i:]...)
		l.ms = append(l.ms[:0], l.ms[i:]...)
	}
}

// percentile is the sbLatencyPercentile of the recent latencies; 0 when
// there are none.
func (l *latencies) percentile(now time.Time) uint32 {
	l.trim(now)
	if len(l.ms) == 0 {
		return 0
	}
	v := slices.Clone(l.ms)
	slices.Sort(v)
	return v[(len(v)*sbLatencyPercentile+99)/100-1]
}

func (st *sbStream) seen(fresh int64) bool {
	if _, ok := st.recent[fresh]; ok {
		return true
	}
	if st.recent == nil {
		st.recent = make(map[int64]struct{}, sbRecent)
	}
	st.recent[fresh] = struct{}{}
	st.order = append(st.order, fresh)
	if len(st.order) > sbRecent {
		delete(st.recent, st.order[0])
		st.order = st.order[1:]
	}
	return false
}

// retain keeps v for new readers: a keyframe starts over. What is retained
// always starts with a keyframe, so that a new reader can decode from its
// first value: a frame without one before it is not kept, and a group past
// sbMaxKeep or sbMaxKeepBytes is dropped whole, not trimmed, until the next
// keyframe. It returns by how much the bytes retained changed.
func (st *sbStream) retain(v *sbValue) int {
	before := st.bytes
	switch {
	case v.keyframe:
		st.kept, st.bytes = nil, 0
	case len(st.kept) == 0:
		return 0 // no keyframe to decode it from
	}
	st.kept = append(st.kept, v)
	st.bytes += v.size
	if len(st.kept) > 1 && (len(st.kept) > sbMaxKeep || st.bytes > sbMaxKeepBytes) {
		st.kept, st.bytes = nil, 0
	}
	return st.bytes - before
}

// drop forgets what is retained; it returns how many bytes that was.
func (st *sbStream) drop() int {
	b := st.bytes
	st.kept, st.bytes = nil, 0
	return b
}

// dropExpired drops the retained values past their lifetime; it returns
// how many bytes that was.
func (st *sbStream) dropExpired(now time.Time) int {
	before := st.bytes
	st.kept = slices.DeleteFunc(st.kept, func(v *sbValue) bool {
		if v.expired(now) {
			st.bytes -= v.size
			return true
		}
		return false
	})
	if len(st.kept) == 0 || !st.kept[0].keyframe {
		// the frames left cannot be decoded without the keyframe gone
		st.kept, st.bytes = nil, 0
	}
	return before - st.bytes
}

// observe folds a latency measured now into the window's maximum, and
// keeps it for the recent percentile: of a sample, or of a change citing
// one.
func (st *sbStream) observe(d time.Duration, now time.Time, cited bool) {
	if d < 0 {
		d = 0
	}
	ms := uint32(min(d.Milliseconds(), 1<<31))
	if now.Sub(st.latencyAt) > sbLatencyWindow {
		st.latencyPrev, st.latency, st.latencyAt = st.latency, 0, now
	}
	st.latency = max(st.latency, ms)
	if cited {
		st.cited.add(now, ms)
	} else {
		st.sampled.add(now, ms)
	}
}

// latencyMax is the most late any sample, or change citing one, came
// recently (in the last sbLatencyWindow or two): what to wait for to have
// all of them.
func (st *sbStream) latencyMax(now time.Time) uint32 {
	if now.Sub(st.latencyAt) > 2*sbLatencyWindow {
		return 0
	}
	return max(st.latency, st.latencyPrev)
}

// latencyMs is the latency the stream reports (StreamComponent
// latency_ms): the recent percentile of its samples' latencies or of the
// changes citing them, whichever is larger. A rare late one does not
// raise it: what is held for it (a synced view) is not held for the
// exception, only for what is usual.
func (st *sbStream) latencyMs(now time.Time) uint32 {
	return max(st.sampled.percentile(now), st.cited.percentile(now))
}

// streamSettle is how long after a sample of a stream its detections come
// (its measured latency, as in StreamComponent), for reading its recorded
// samples with their detections; 0 when the stream is not live here.
func (s *WorldServer) streamSettle(entity string, component int32) time.Duration {
	h := s.sb()
	h.mu.Lock()
	st := h.streams[sbKey{entity, component}]
	h.mu.Unlock()
	if st == nil {
		return 0
	}
	st.mu.Lock()
	ms := st.latencyMax(time.Now())
	st.mu.Unlock()
	if ms == 0 {
		return 0
	}
	return history.SettleFor(time.Duration(ms) * time.Millisecond)
}

// sbReader is one reader: a session's read scopes.
type sbReader struct {
	id     string
	actor  string
	scopes []sbKey
	buffer int

	mu      sync.Mutex
	queue   []*sbValue
	missed  uint64
	needKey map[sbKey]bool // video waiting for a keyframe

	notify chan struct{}
}

func (r *sbReader) wake() {
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

// offer queues a value. A reader that is full drops its oldest value; after
// losing a video frame it skips that stream until the next keyframe.
// Called with r.mu held.
func (r *sbReader) offer(v *sbValue) {
	if r.needKey[v.key] && !v.keyframe {
		r.missed++
		return
	}
	for len(r.queue) >= r.buffer {
		r.dropOne()
	}
	if r.needKey[v.key] {
		if !v.keyframe {
			r.missed++
			return
		}
		delete(r.needKey, v.key)
	}
	r.queue = append(r.queue, v)
	r.wake()
}

func (r *sbReader) dropOne() {
	dropped := r.queue[0]
	r.queue = r.queue[1:]
	r.missed++
	if dropped.key.component != videoFrameNum {
		return
	}
	// what followed the lost frame cannot be decoded: drop up to the next
	// keyframe of that stream
	kept := r.queue[:0]
	skipping := true
	for _, v := range r.queue {
		if skipping && v.key == dropped.key {
			if !v.keyframe {
				r.missed++
				continue
			}
			skipping = false
		}
		kept = append(kept, v)
	}
	r.queue = kept
	if skipping {
		if r.needKey == nil {
			r.needKey = make(map[sbKey]bool)
		}
		r.needKey[dropped.key] = true
	}
}

// sbSession is an open session: what it was allowed at open, as whom.
type sbSession struct {
	ec     evalCtx
	proc   string
	read   []sbKey
	write  map[sbKey]bool
	reader *sbReader
	end    context.CancelCauseFunc
}

type sbLingering struct {
	actor string
	until time.Time
}

type streamHub struct {
	world *WorldServer

	last     atomic.Int64 // the accept time given to the last value, in nanoseconds
	retained atomic.Int64 // bytes retained by all streams
	evicting atomic.Bool
	// sbMaxRetained, or what a test set
	maxRetained atomic.Int64

	mu       sync.Mutex
	streams  map[sbKey]*sbStream
	readers  map[sbKey]map[*sbReader]struct{}
	sessions map[*sbSession]struct{}

	// sbLinger, or what a test set. Guarded by mu.
	linger time.Duration
	// readers that stopped reading a moment ago
	lingering map[sbKey][]sbLingering
	// entities whose StreamComponent is to be published shortly
	pending map[string]bool

	// publishing StreamComponent into the entity's state
	pubMu     sync.Mutex
	published map[string]*pb.StreamComponent
}

func newStreamHub(w *WorldServer) *streamHub {
	h := &streamHub{
		world:     w,
		streams:   make(map[sbKey]*sbStream),
		readers:   make(map[sbKey]map[*sbReader]struct{}),
		sessions:  make(map[*sbSession]struct{}),
		linger:    sbLinger,
		lingering: make(map[sbKey][]sbLingering),
		pending:   make(map[string]bool),
		published: make(map[string]*pb.StreamComponent),
	}
	h.maxRetained.Store(sbMaxRetained)
	go h.sweepLoop()
	return h
}

func sbStamp(at int64) *timestamppb.Timestamp {
	if at <= 0 {
		return nil
	}
	return timestamppb.New(time.Unix(0, at))
}

func sbInvalid(format string, a ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, a...))
}

// next is a new accept time: unique and increasing across the hub.
func (h *streamHub) next(now time.Time) int64 {
	for {
		last := h.last.Load()
		at := max(now.UnixNano(), last+1)
		if h.last.CompareAndSwap(last, at) {
			return at
		}
	}
}

// stream is the stream of k, made when there is none. Called with h.mu held.
func (h *streamHub) stream(k sbKey) *sbStream {
	st := h.streams[k]
	if st == nil {
		st = &sbStream{}
		for r := range h.readers[k] {
			st.readers = append(st.readers, r)
		}
		h.streams[k] = st
	}
	return st
}

// lockStream is the stream of k, locked: one the hub has not forgotten.
func (h *streamHub) lockStream(k sbKey) *sbStream {
	for {
		h.mu.Lock()
		st := h.stream(k)
		h.mu.Unlock()
		st.mu.Lock()
		if !st.gone {
			return st
		}
		st.mu.Unlock()
	}
}

// forgetLocked forgets a stream and what it retains. Called with h.mu and
// st.mu held.
func (h *streamHub) forgetLocked(k sbKey, st *sbStream) {
	h.retained.Add(-int64(st.drop()))
	st.gone = true
	delete(h.streams, k)
}

// SetStreamRetention sets how many bytes all streams retain together, at
// most (sbMaxRetained by default). For tests.
func (s *WorldServer) SetStreamRetention(bytes int64) {
	s.sb().maxRetained.Store(bytes)
}

// evict drops what the streams written longest ago retain, until all of
// them retain no more than the cap.
func (h *streamHub) evict() {
	if !h.evicting.CompareAndSwap(false, true) {
		return
	}
	defer h.evicting.Store(false)
	limit := h.maxRetained.Load()
	h.mu.Lock()
	defer h.mu.Unlock()
	type cand struct {
		st      *sbStream
		written time.Time
	}
	var cands []cand
	for _, st := range h.streams {
		st.mu.Lock()
		if st.bytes > 0 {
			cands = append(cands, cand{st, st.written})
		}
		st.mu.Unlock()
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].written.Before(cands[j].written) })
	for _, c := range cands {
		if h.retained.Load() <= limit {
			return
		}
		c.st.mu.Lock()
		h.retained.Add(-int64(c.st.drop()))
		c.st.mu.Unlock()
	}
}

// forgetEntity forgets the streams of an entity: it expired.
func (h *streamHub) forgetEntity(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, st := range h.streams {
		if k.entity != id {
			continue
		}
		st.mu.Lock()
		h.forgetLocked(k, st)
		st.mu.Unlock()
	}
}

// reset forgets every stream: the world was reset. Readers stay.
func (h *streamHub) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, st := range h.streams {
		st.mu.Lock()
		h.forgetLocked(k, st)
		st.mu.Unlock()
	}
}

// ---------------------------------------------------------------------------
// writing

// sample accepts a sample: e carries the sampled component n, and nothing
// else but its id, lifetime and controller. It returns the fresh e has,
// whether it was new (not a duplicate), and whether it is to be merged into
// head as a preview.
func (s *WorldServer) sample(e *pb.Entity, n int32) (fresh int64, accepted, preview bool) {
	h := s.sb()
	now := time.Now()
	k := sbKey{e.Id, n}
	// a traced frame: taken in and handed to its readers
	var sampled time.Time // zero: stamped here, no trace to continue
	if f := e.GetLifetime().GetFresh(); f.IsValid() {
		sampled = f.AsTime()
	}
	_, span := tracing.FrameSpan(context.Background(), e.Id, sampled, "engine.sample", trace.WithTimestamp(now))
	defer span.End()
	st := h.lockStream(k)
	if f := e.GetLifetime().GetFresh(); f.IsValid() {
		fresh = f.AsTime().UnixNano()
		// how long after its capture the sample got here: a stream's
		// latency counts from its origin, cited or not
		st.observe(now.Sub(f.AsTime()), now, false)
		span.SetAttributes(attribute.Int64("hydris.stream.age_ms", now.Sub(f.AsTime()).Milliseconds()))
	} else {
		// unique and increasing per stream, a nanosecond ahead where needed
		fresh = max(now.UnixNano(), max(st.stamped, st.last)+1)
		st.stamped = fresh
		if e.Lifetime == nil {
			e.Lifetime = &pb.Lifetime{}
		}
		e.Lifetime.Fresh = timestamppb.New(time.Unix(0, fresh))
	}
	if st.seen(fresh) {
		st.mu.Unlock()
		return fresh, false, false
	}
	at := h.next(now)
	v := &sbValue{key: k, e: e, at: at, keyframe: sbIsKeyframe(e), size: proto.Size(e)}
	if rec := s.frameRecorder.Load(); rec != nil {
		if data, err := history.SampleEvent(e, now); err == nil {
			rec.RecordSample(e, n, now, data)
		}
	}
	// a late sample is delivered and recorded, but retention keeps the
	// current group
	var grew int
	if fresh > st.last {
		st.last = fresh
		grew = st.retain(v)
	}
	st.written = now
	span.SetAttributes(attribute.Int("hydris.stream.readers", len(st.readers)), attribute.Int("hydris.frame.bytes", v.size))
	for _, r := range st.readers {
		r.mu.Lock()
		r.offer(v)
		r.mu.Unlock()
	}
	if sbPreview(n, e, st.preview, now) {
		st.preview, preview = now, true
	}
	st.mu.Unlock()
	if h.retained.Add(int64(grew)) > h.maxRetained.Load() {
		h.evict()
	}
	h.kick(e.Id)
	return fresh, true, preview
}

// reconciled hands the accepted values of components of an entity that are
// not sampled to their readers: merged is the entity in head after the
// change e. Called with the world lock held.
func (h *streamHub) reconciled(e, merged *pb.Entity) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for _, fd := range componentFields(e) {
		n := int32(fd.Number())
		k := sbKey{e.Id, n}
		if behavior.IsSampled(n) || len(h.readers[k]) == 0 || !merged.ProtoReflect().Has(fd) {
			continue
		}
		v := valueOf(merged, fd)
		val := &sbValue{key: k, e: v, at: h.next(now), keyframe: true, size: proto.Size(v)}
		for r := range h.readers[k] {
			r.mu.Lock()
			r.offer(val)
			r.mu.Unlock()
		}
	}
}

// cite measures the latency of the stream a change cites: how long after
// the sample (its fresh, when it was captured) the change arrived. sample
// measures how long after it the sample itself arrived; the stream's latency
// is the larger.
func (h *streamHub) cite(ref *pb.Reference, now time.Time) {
	if ref.GetEntityId() == "" || !ref.GetFrom().IsValid() {
		return
	}
	n := videoFrameNum
	if ref.Component != nil {
		n = int32(ref.GetComponent())
	}
	// a change citing a traced frame: detections of it arrive
	_, span := tracing.FrameSpan(context.Background(), ref.GetEntityId(), ref.GetFrom().AsTime(), "engine.cite", trace.WithTimestamp(now),
		trace.WithAttributes(attribute.Int64("hydris.stream.age_ms", now.Sub(ref.GetFrom().AsTime()).Milliseconds())))
	span.End()
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.streams[sbKey{ref.GetEntityId(), n}]
	if st == nil {
		return
	}
	st.mu.Lock()
	st.observe(now.Sub(ref.GetFrom().AsTime()), now, true)
	st.mu.Unlock()
	h.kickLocked(ref.GetEntityId())
}

// sweepLoop forgets streams nobody writes or reads, and drops retained
// values past their lifetime.
func (h *streamHub) sweepLoop() {
	t := time.NewTicker(sbSweepInterval)
	defer t.Stop()
	for range t.C {
		h.sweep(time.Now())
	}
}

// sweep drops retained values past their lifetime, and forgets the
// streams nobody reads that were not written for sbIdle, with what they
// retain: their producer stopped, and starts with a keyframe again.
func (h *streamHub) sweep(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, st := range h.streams {
		st.mu.Lock()
		h.retained.Add(-int64(st.dropExpired(now)))
		if len(h.readers[k]) == 0 && now.Sub(st.written) > sbIdle && now.Sub(st.latencyAt) > sbIdle {
			h.forgetLocked(k, st)
		}
		st.mu.Unlock()
	}
}

// ---------------------------------------------------------------------------
// reading

func sbID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// attach makes a reader of the scopes. Unless skipRetained, it starts with
// what is retained: the samples kept, and for components that are not
// sampled, their value in head.
func (s *WorldServer) attach(scopes []sbKey, actor string, skipRetained bool, buffer uint32) (*sbReader, error) {
	r := &sbReader{
		id:     sbID(),
		actor:  actor,
		scopes: scopes,
		buffer: sbDefaultBuffer,
		notify: make(chan struct{}, 1),
	}
	if buffer > 0 {
		r.buffer = int(min(buffer, sbMaxBuffer))
	}
	h := s.sb()
	// the world lock first: no reconciled value is handed out meanwhile
	s.l.RLock()
	defer s.l.RUnlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	// and the streams read, in key order: no sample is handed out
	// meanwhile, so the reader gets each either retained or offered
	var streams []*sbStream
	for _, k := range sbSorted(scopes) {
		if behavior.IsSampled(k.component) {
			st := h.stream(k)
			st.mu.Lock()
			streams = append(streams, st)
		}
	}
	defer func() {
		for _, st := range streams {
			st.mu.Unlock()
		}
	}()
	now := time.Now()
	if !skipRetained {
		var kept []*sbValue
		for _, k := range scopes {
			if !behavior.IsSampled(k.component) {
				es := s.head[k.entity]
				fd := entityFields.ByNumber(protoreflect.FieldNumber(k.component))
				if es != nil && fd != nil && es.entity.ProtoReflect().Has(fd) {
					v := valueOf(es.entity, fd)
					kept = append(kept, &sbValue{key: k, e: v, keyframe: true, size: proto.Size(v)})
				}
				continue
			}
			if st := h.streams[k]; st != nil {
				for _, v := range st.kept {
					if !v.expired(now) {
						kept = append(kept, v)
					}
				}
			}
		}
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].at < kept[j].at })
		r.queue = kept
		if len(r.queue) > r.buffer {
			r.missed = uint64(len(r.queue) - r.buffer)
			r.queue = r.queue[len(r.queue)-r.buffer:]
		}
	}
	for _, k := range scopes {
		if h.readers[k] == nil {
			h.readers[k] = make(map[*sbReader]struct{})
		}
		h.readers[k][r] = struct{}{}
	}
	for _, st := range streams {
		st.readers = append(st.readers, r)
	}
	r.wake()
	return r, nil
}

// sbSorted is keys in order, a copy.
func sbSorted(keys []sbKey) []sbKey {
	out := slices.Clone(keys)
	slices.SortFunc(out, func(a, b sbKey) int {
		if c := strings.Compare(a.entity, b.entity); c != 0 {
			return c
		}
		return int(a.component - b.component)
	})
	return slices.Compact(out)
}

// detach ends a read. The reader stays listed for a moment.
func (s *WorldServer) detach(r *sbReader) {
	h := s.sb()
	h.mu.Lock()
	until := time.Now().Add(h.linger)
	for _, k := range sbSorted(r.scopes) {
		delete(h.readers[k], r)
		if len(h.readers[k]) == 0 {
			delete(h.readers, k)
		}
		if st := h.streams[k]; st != nil {
			st.mu.Lock()
			st.readers = slices.DeleteFunc(slices.Clone(st.readers), func(o *sbReader) bool { return o == r })
			st.mu.Unlock()
		}
		if h.linger > 0 {
			// one entry per actor, however often it comes and goes
			l := slices.DeleteFunc(h.lingering[k], func(o sbLingering) bool { return o.actor == r.actor })
			h.lingering[k] = append(l, sbLingering{actor: r.actor, until: until})
		}
	}
	h.mu.Unlock()
	for _, e := range sbEntities(r.scopes) {
		s.publishStream(e)
	}
}

func sbEntities(keys []sbKey) []string {
	var out []string
	for _, k := range keys {
		if !slices.Contains(out, k.entity) {
			out = append(out, k.entity)
		}
	}
	return out
}

// pop hands out up to limit values. It also returns how many were missed
// since the last call.
func (r *sbReader) pop(limit int) (values []*pb.Entity, missed uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, size := 0, 0
	for _, v := range r.queue {
		// a response stays well within a client's message limit: whatever
		// a reader has fallen behind by comes in several, never one too
		// large to take; a single value larger than the cap goes alone
		if n == limit || (n > 0 && size+v.size > sbMaxBatchBytes) {
			break
		}
		values = append(values, v.e)
		n++
		size += v.size
	}
	r.queue = r.queue[n:]
	missed, r.missed = r.missed, 0
	return values, missed
}

// ---------------------------------------------------------------------------
// StreamComponent

// kick publishes the StreamComponent of an entity shortly (kickLocked).
func (h *streamHub) kick(entity string) {
	h.mu.Lock()
	h.kickLocked(entity)
	h.mu.Unlock()
}

// kickLocked publishes the StreamComponent of an entity shortly, at most
// every sbStatusInterval. Called with h.mu held.
func (h *streamHub) kickLocked(entity string) {
	if h.pending[entity] {
		return
	}
	h.pending[entity] = true
	time.AfterFunc(sbStatusInterval, func() {
		h.mu.Lock()
		delete(h.pending, entity)
		h.mu.Unlock()
		h.world.publishStream(entity)
	})
}

// status is the StreamComponent of an entity: its components read through
// sessions (and those whose readers left a moment ago), and those with
// samples. It also returns when the next lingering reader runs out.
func (h *streamHub) status(entity string) (*pb.StreamComponent, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	byComp := map[int32]*pb.StreamComponent_Stream{}
	get := func(n int32) *pb.StreamComponent_Stream {
		st := byComp[n]
		if st == nil {
			st = &pb.StreamComponent_Stream{Component: pb.EntityComponent(n)}
			byComp[n] = st
		}
		return st
	}
	var next time.Time
	for k, rs := range h.readers {
		if k.entity != entity {
			continue
		}
		st := get(k.component)
		for r := range rs {
			st.Readers = append(st.Readers, r.actor)
		}
	}
	for k, ls := range h.lingering {
		if k.entity != entity {
			continue
		}
		ls = slices.DeleteFunc(ls, func(l sbLingering) bool { return !l.until.After(now) })
		if len(ls) == 0 {
			delete(h.lingering, k)
			continue
		}
		h.lingering[k] = ls
		st := get(k.component)
		for _, l := range ls {
			st.Readers = append(st.Readers, l.actor)
			if next.IsZero() || l.until.Before(next) {
				next = l.until
			}
		}
	}
	for k, s := range h.streams {
		if k.entity != entity {
			continue
		}
		s.mu.Lock()
		last, latency := s.last, s.latencyMs(now)
		s.mu.Unlock()
		if last == 0 && latency == 0 {
			continue
		}
		st := get(k.component)
		if last > 0 {
			st.Last = sbStamp(last)
		}
		if latency > 0 {
			st.LatencyMs = &latency
		}
	}
	if len(byComp) == 0 {
		return nil, next
	}
	out := &pb.StreamComponent{}
	for _, st := range byComp {
		sort.Strings(st.Readers)
		st.Readers = slices.Compact(st.Readers)
		out.Streams = append(out.Streams, st)
	}
	sort.Slice(out.Streams, func(i, j int) bool { return out.Streams[i].Component < out.Streams[j].Component })
	return out, next
}

// publishStream writes an entity's StreamComponent into its state, when it
// changed. This is how a producer knows it is wanted.
func (s *WorldServer) publishStream(entity string) {
	s.publishStreamAs(entity, false)
}

// publishStreamAs is publishStream; force writes it even when it is what was
// published last: the entity was (re)created in head without it, after it did
// not exist, expired or the world was reset.
func (s *WorldServer) publishStreamAs(entity string, force bool) {
	h := s.sb()
	h.pubMu.Lock()
	defer h.pubMu.Unlock()
	comp, next := h.status(entity)
	if !next.IsZero() {
		time.AfterFunc(time.Until(next)+10*time.Millisecond, func() { s.publishStream(entity) })
	}
	if !force && proto.Equal(comp, h.published[entity]) {
		return
	}
	// remembered only once it is in head: an entity that does not exist yet
	// gets it when it is created (setEntity)
	if s.setStream(entity, comp) && comp != nil {
		h.published[entity] = comp
	} else {
		delete(h.published, entity)
	}
}

// wants reports whether an entity's streams have readers, or readers
// lingering: its StreamComponent is to be published.
func (h *streamHub) wants(entity string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k := range h.readers {
		if k.entity == entity {
			return true
		}
	}
	for k := range h.lingering {
		if k.entity == entity {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// sessions

// sbScopes checks scopes and makes keys of them.
func sbScopes(scopes []*pb.StreamScope) ([]sbKey, error) {
	var out []sbKey
	for _, sc := range scopes {
		if sc.GetEntityId() == "" {
			return nil, sbInvalid("scope without entity_id")
		}
		n := int32(sc.GetComponent())
		if fd := entityFields.ByNumber(protoreflect.FieldNumber(n)); fd == nil || fd == fdLifetime || fd.Name() == "id" {
			return nil, sbInvalid("entity %s: unknown component %d", sc.GetEntityId(), n)
		}
		if behavior.IsManaged(n) {
			return nil, sbInvalid("entity %s: component %s is the engine's", sc.GetEntityId(), history.ComponentName(n))
		}
		k := sbKey{sc.GetEntityId(), n}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// streamEvalCtx is who calls, for stream policy.
func (s *WorldServer) streamEvalCtx(ctx context.Context, peerAddr string) evalCtx {
	if s.policyEval == nil {
		return evalCtx{}
	}
	return s.policyEval.streamCtx(ctx, peerAddr)
}

// checkScopes checks every scope, read or write, as ec.
func (s *WorldServer) checkScopes(ec evalCtx, proc string, keys []sbKey, write bool) error {
	if s.policyEval == nil {
		return nil
	}
	for _, k := range keys {
		if err := s.policyEval.checkStreamAs(ec, proc, k.entity, k.name(), write); err != nil {
			return err
		}
	}
	return nil
}

// openSession checks every scope of an open and starts reading the read
// scopes. end ends the session, with the error the call fails with.
func (s *WorldServer) openSession(ctx context.Context, proc, peerAddr string, o *pb.OpenStream, end context.CancelCauseFunc) (*sbSession, error) {
	read, err := sbScopes(o.GetRead())
	if err != nil {
		return nil, err
	}
	write, err := sbScopes(o.GetWrite())
	if err != nil {
		return nil, err
	}
	if len(read) == 0 && len(write) == 0 {
		return nil, sbInvalid("a session without scopes")
	}
	sess := &sbSession{ec: s.streamEvalCtx(ctx, peerAddr), proc: proc, read: read, write: map[sbKey]bool{}, end: end}
	for _, k := range write {
		sess.write[k] = true
	}
	// registered before it is checked: a policy change from here on is
	// checked against it (recheckStreams), so it cannot pass on rules that
	// were replaced while it opened
	h := s.sb()
	h.mu.Lock()
	h.sessions[sess] = struct{}{}
	h.mu.Unlock()
	unregister := func() {
		h.mu.Lock()
		delete(h.sessions, sess)
		h.mu.Unlock()
	}
	if err := s.checkScopes(sess.ec, proc, read, false); err != nil {
		unregister()
		return nil, err
	}
	if err := s.checkScopes(sess.ec, proc, write, true); err != nil {
		unregister()
		return nil, err
	}
	if len(read) > 0 {
		sess.reader, err = s.attach(read, actorFromContext(ctx), o.GetSkipRetained(), o.GetBuffer())
		if err != nil {
			unregister()
			return nil, err
		}
	}
	for _, e := range sbEntities(read) {
		s.publishStream(e)
	}
	return sess, nil
}

func (s *WorldServer) closeSession(sess *sbSession) {
	h := s.sb()
	h.mu.Lock()
	delete(h.sessions, sess)
	h.mu.Unlock()
	if sess.reader != nil {
		s.detach(sess.reader)
	}
}

// recheckStreams checks the open sessions again, after the policy changed,
// and ends those that lost a right.
func (s *WorldServer) recheckStreams() {
	h := s.streamsUp.Load()
	if h == nil || s.policyEval == nil {
		return
	}
	h.mu.Lock()
	sessions := make([]*sbSession, 0, len(h.sessions))
	for sess := range h.sessions {
		sessions = append(sessions, sess)
	}
	h.mu.Unlock()
	for _, sess := range sessions {
		err := s.checkScopes(sess.ec, sess.proc, sess.read, false)
		if err == nil {
			err = s.checkScopes(sess.ec, sess.proc, slices.Collect(mapKeys(sess.write)), true)
		}
		if err != nil {
			sess.end(err)
		}
	}
}

func mapKeys(m map[sbKey]bool) func(func(sbKey) bool) {
	return func(yield func(sbKey) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// valueKeys are the (entity, component) a written value writes.
func valueKeys(e *pb.Entity) []sbKey {
	var out []sbKey
	for _, fd := range componentFields(e) {
		if fd == fdController {
			continue // stamped by the engine
		}
		out = append(out, sbKey{e.GetId(), int32(fd.Number())})
	}
	return out
}

// writtenKeys are the (entity, component) a value written through a stream
// writes, which its scopes are checked against. A value that makes no
// sense as one write is rejected: one without a component (Controller and
// Lifetime only travel with one, and it would otherwise reach the
// reconciler unchecked), one carrying a component only the engine
// produces, one carrying a sample with anything else (a sample and a
// reconciled change are accepted on their own, and the value gets one
// fresh back), and one larger than sbMaxValueBytes.
func writtenKeys(e *pb.Entity) ([]sbKey, error) {
	if e.GetId() == "" {
		return nil, sbInvalid("value without id")
	}
	keys := valueKeys(e)
	if len(keys) == 0 {
		return nil, sbInvalid("value of %s without component", e.GetId())
	}
	if n := proto.Size(e); n > sbMaxValueBytes {
		return nil, sbInvalid("value of %s: %d bytes, over %d", e.GetId(), n, sbMaxValueBytes)
	}
	for _, k := range keys {
		switch {
		case behavior.IsManaged(k.component):
			return nil, sbInvalid("value of %s: component %s is the engine's", e.GetId(), k.name())
		case behavior.IsSampled(k.component) && len(keys) > 1:
			return nil, sbInvalid("value of %s: sample %s with other components; write it on its own", e.GetId(), k.name())
		}
	}
	return keys, nil
}

// sessionWrite writes values of a session: each within its write scopes.
func (s *WorldServer) sessionWrite(ctx context.Context, peerAddr string, sess *sbSession, w *pb.StreamWriteRequest) (*pb.StreamWriteResponse, error) {
	for _, e := range w.GetValues() {
		keys, err := writtenKeys(e)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			if !sess.write[k] {
				return nil, connect.NewError(connect.CodePermissionDenied,
					fmt.Errorf("entity %s component %s is not a write scope of the session", k.entity, k.name()))
			}
		}
	}
	// values that change head are checked as pushes of them, each time
	if err := s.policyEval.checkStreamValues(sess.ec, sess.proc, w.GetValues()); err != nil {
		return nil, err
	}
	fresh, err := s.write(ctx, peerAddr, w.GetValues(), nil)
	if err != nil {
		return nil, err
	}
	return &pb.StreamWriteResponse{Fresh: fresh}, nil
}

// serveReads sends what the session reads until ctx ends, then the error
// it ended with: none when the caller went.
func (s *WorldServer) serveReads(ctx context.Context, sess *sbSession, heartbeatMs *uint32, send func(*pb.StreamResponse) error) error {
	ended := func() error {
		if err := context.Cause(ctx); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return nil
	}
	r := sess.reader
	if r == nil {
		<-ctx.Done()
		return ended()
	}
	heartbeat := sbDefaultHeartbeat
	if heartbeatMs != nil {
		heartbeat = time.Duration(*heartbeatMs) * time.Millisecond
		if heartbeat > 0 && heartbeat < time.Second {
			heartbeat = time.Second
		}
	}
	var beat <-chan time.Time
	if heartbeat > 0 {
		t := time.NewTicker(heartbeat)
		defer t.Stop()
		beat = t.C
	}
	sent := false
	for {
		if ctx.Err() != nil {
			return ended()
		}
		values, missed := r.pop(sbMaxBatch)
		if len(values) > 0 || missed > 0 {
			resp := &pb.StreamReadResponse{Values: values}
			if missed > 0 {
				resp.Missed = &missed
			}
			if err := send(&pb.StreamResponse{Msg: &pb.StreamResponse_Values{Values: resp}}); err != nil {
				return err
			}
			sent = true
			continue
		}
		select {
		case <-ctx.Done():
			return ended()
		case <-r.notify:
		case <-beat:
			if !sent {
				if err := send(&pb.StreamResponse{Msg: &pb.StreamResponse_Values{Values: &pb.StreamReadResponse{}}}); err != nil {
					return err
				}
			}
			sent = false
		}
	}
}

var sbOpened = &pb.StreamResponse{Msg: &pb.StreamResponse_Opened{Opened: &pb.StreamOpened{}}}

// ---------------------------------------------------------------------------
// RPCs

func (s *WorldServer) Open(ctx context.Context, stream *connect.BidiStream[pb.StreamRequest, pb.StreamResponse]) error {
	first, err := stream.Receive()
	if err != nil {
		return err
	}
	o := first.GetOpen()
	if o == nil {
		return sbInvalid("a session starts with open")
	}
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	peerAddr := stream.Peer().Addr
	sess, err := s.openSession(ctx, stream.Spec().Procedure, peerAddr, o, end)
	if err != nil {
		return err
	}
	defer s.closeSession(sess)

	// the writes are answered from their own goroutine, which may still be
	// at it when the handler returns: nothing is sent after that
	var sendMu sync.Mutex
	returned := false
	send := func(m *pb.StreamResponse) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		if returned {
			return context.Canceled
		}
		return stream.Send(m)
	}
	defer func() {
		sendMu.Lock()
		returned = true
		sendMu.Unlock()
	}()
	if err := send(sbOpened); err != nil {
		return err
	}
	go func() {
		for {
			req, err := stream.Receive()
			if err != nil {
				if errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "EOF") {
					if sess.reader == nil {
						end(nil) // a writer that is done
					}
					return
				}
				end(err)
				return
			}
			w := req.GetWrite()
			if w == nil {
				end(sbInvalid("open is sent once, first"))
				return
			}
			resp, err := s.sessionWrite(ctx, peerAddr, sess, w)
			if err != nil {
				end(err)
				return
			}
			if err := send(&pb.StreamResponse{Msg: &pb.StreamResponse_Ack{Ack: resp}}); err != nil {
				end(err)
				return
			}
		}
	}()
	return s.serveReads(ctx, sess, o.HeartbeatIntervalMs, send)
}

func (s *WorldServer) OpenRead(ctx context.Context, req *connect.Request[pb.OpenStream], stream *connect.ServerStream[pb.StreamResponse]) error {
	o := req.Msg
	if len(o.GetWrite()) > 0 {
		return sbInvalid("OpenRead does not write")
	}
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	sess, err := s.openSession(ctx, req.Spec().Procedure, req.Peer().Addr, o, end)
	if err != nil {
		return err
	}
	defer s.closeSession(sess)
	if err := stream.Send(sbOpened); err != nil {
		return err
	}
	return s.serveReads(ctx, sess, o.HeartbeatIntervalMs, stream.Send)
}

func (s *WorldServer) Write(ctx context.Context, req *connect.Request[pb.StreamWriteRequest]) (*connect.Response[pb.StreamWriteResponse], error) {
	ec := s.streamEvalCtx(ctx, req.Peer().Addr)
	var keys []sbKey
	for _, e := range req.Msg.GetValues() {
		vk, err := writtenKeys(e)
		if err != nil {
			return nil, err
		}
		for _, k := range vk {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	if err := s.checkScopes(ec, req.Spec().Procedure, keys, true); err != nil {
		return nil, err
	}
	if err := s.policyEval.checkStreamValues(ec, req.Spec().Procedure, req.Msg.GetValues()); err != nil {
		return nil, err
	}
	fresh, err := s.write(ctx, req.Peer().Addr, req.Msg.GetValues(), nil)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&pb.StreamWriteResponse{Fresh: fresh}), nil
}
