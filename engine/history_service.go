package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin/recorder"
	"github.com/projectqai/hydris/engine/behavior"
	"github.com/projectqai/hydris/engine/history"
	"github.com/projectqai/hydris/engine/meta"
	"github.com/projectqai/hydris/pkg/missionpkg"
	"github.com/projectqai/hydris/pkg/otelrecord"
	"github.com/projectqai/hydris/pkg/version"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// startHistory starts the cold storage recorder: every change on the bus is
// recorded, plus a periodic keyframe of the whole head, the frames of every
// entity's stream, and the node's logs and spans next to them (logs: every
// record of logs; spans: those the sampler keeps, see recorder.service).
// Everything is kept in MCAP files in the history directory (engine/history).
// Recordings are not artifacts and stay out of mission packs; diagnostic
// exports carry them. A limit of "0" or "off" disables it. The
// recorder.service builtin is handed the recorder either way.
func (s *WorldServer) startHistory(limit string, logs *otelrecord.LogHandler) {
	if limit == "0" || limit == "off" {
		slog.Info("history recording disabled")
		recorder.Attach(nil)
		return
	}
	dir := s.historyDir
	if dir == "" {
		var err error
		if dir, err = os.MkdirTemp("", "hydris-history-"); err != nil {
			slog.Warn("history recording disabled", "error", err)
			recorder.Attach(nil)
			return
		}
	}
	dropJetStreamHistory(dir)
	// compressed until recorder.service says otherwise
	if err := s.startRecorder(history.Options{Dir: dir, Limit: limit, Compress: true}, make(chan struct{})); err != nil {
		slog.Warn("history recording disabled", "error", err)
		recorder.Attach(nil)
		return
	}
	st := s.history.Stats()
	slog.Info("history recording", "dir", dir, "budget_bytes", st.Budget, "recordings", st.Segments)
	if logs != nil {
		logs.Attach(otelrecord.Resource("hydris", version.Version, s.nodeID), s.history.RecordLogs)
	}
	if s.spans != nil {
		s.spans.Attach(s.history.RecordSpans)
	}
	recorder.Attach(s.history)
}

// dropJetStreamHistory deletes the history an earlier version kept in
// JetStream: the embedded server's store in the history directory, which
// held nothing else and is read by nothing now.
func dropJetStreamHistory(dir string) {
	old := filepath.Join(dir, "jetstream")
	if _, err := os.Stat(old); err != nil {
		return
	}
	if err := os.RemoveAll(old); err != nil {
		slog.Warn("history: delete the old JetStream history", "dir", old, "error", err)
		return
	}
	slog.Info("history: the old JetStream history deleted", "dir", old)
}

// startRecorder starts the recorder with o and taps it into the bus and
// the stream hub.
func (s *WorldServer) startRecorder(o history.Options, stop <-chan struct{}) error {
	o.Node = s.nodeID
	o.Snapshot = s.historySnapshot
	o.Merger = historyMerger{}
	r, err := history.New(o)
	if err != nil {
		return err
	}
	s.history = r
	s.frameRecorder.Store(r)
	// volatile components (lease, stream state) are never recorded
	s.bus.SetTap(func(id string, e *pb.Entity, change pb.EntityChange) {
		r.Record(id, behavior.WithoutVolatile(e), change)
	})
	go r.Run(stop)
	go s.runRecorderMetrics(stop)
	return nil
}

// historySnapshot records a keyframe of the head. It holds s.l for reading
// while the recorder gives it its time and marshals it: every Dirty runs
// under s.l for writing, so the keyframe is recorded exactly between the
// changes before and after it.
func (s *WorldServer) historySnapshot(record func(marshal func(now time.Time) ([]byte, error))) {
	s.l.RLock()
	defer s.l.RUnlock()
	record(func(now time.Time) ([]byte, error) {
		at := timestamppb.New(now)
		b := &pb.EntityChangeBatch{Events: make([]*pb.EntityChangeEvent, 0, len(s.head))}
		for _, es := range s.head {
			b.Events = append(b.Events, &pb.EntityChangeEvent{Entity: behavior.WithoutVolatile(es.entity), T: pb.EntityChange_EntityChangeUpdated, Now: at})
		}
		data, err := proto.Marshal(b)
		if err != nil {
			slog.Warn("history: keyframe", "error", err)
		}
		return data, err
	})
}

// historyChannels are the world's channels as a pack declares them.
func historyChannels() []missionpkg.Channel {
	var out []missionpkg.Channel
	for _, c := range history.Channels() {
		out = append(out, missionpkg.Channel{Topic: c.Topic, Schema: c.Schema})
	}
	return out
}

// HistoryServer serves the recorded history (read only).
type HistoryServer struct {
	w *WorldServer
	// lanes keeps what Lanes read, per filter (see history_lanes_cache.go)
	lanes lanesCache
}

var errNoHistory = connect.NewError(connect.CodeUnavailable, errors.New("history recording is disabled on this node"))

func ns(t *timestamppb.Timestamp) uint64 {
	if !t.IsValid() {
		return 0
	}
	return uint64(t.AsTime().UnixNano()) //nolint:gosec // after 1970
}

func ts(n uint64) *timestamppb.Timestamp {
	if n == 0 {
		return nil
	}
	return timestamppb.New(time.Unix(0, int64(n))) //nolint:gosec // fits until 2262
}

func (h *HistoryServer) Clear(ctx context.Context, req *connect.Request[pb.HistoryClearRequest]) (*connect.Response[pb.HistoryClearResponse], error) {
	r := h.w.history
	if r == nil {
		return nil, errNoHistory
	}
	slog.Warn("history clear requested", "peer", req.Peer().Addr)
	r.Clear()
	return connect.NewResponse(&pb.HistoryClearResponse{}), nil
}

func (h *HistoryServer) Range(ctx context.Context, req *connect.Request[pb.HistoryRangeRequest]) (*connect.Response[pb.HistoryRangeResponse], error) {
	r := h.w.history
	if r == nil {
		return nil, errNoHistory
	}
	// storage, budget and the like are metrics of recorder.service
	lo, hi := r.Span(timelineOf(req.Msg.GetTimeline()))
	return connect.NewResponse(&pb.HistoryRangeResponse{Min: ts(lo), Max: ts(hi)}), nil
}

// ReadStream streams the recorded samples of a component, each with the
// detections made from it, in batches. The caller needs the right to read
// the component live.
func (h *HistoryServer) ReadStream(ctx context.Context, req *connect.Request[pb.HistoryReadStreamRequest], stream *connect.ServerStream[pb.HistoryReadStreamResponse]) error {
	r := h.w.history
	if r == nil {
		return errNoHistory
	}
	m := req.Msg
	if m.GetEntityId() == "" || !behavior.IsSampled(int32(m.GetComponent())) {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("entity_id and a sampled component are required"))
	}
	if err := h.w.policyEval.CheckStreamRead(ctx, req.Spec().Procedure, req.Peer().Addr, m.GetEntityId(), m.GetComponent()); err != nil {
		return err
	}
	to := ^uint64(0)
	if m.Until != nil {
		to = ns(m.Until)
	}
	const batchFrames, batchBytes = 64, 1 << 20
	var batch []*pb.RecordedSample
	size := 0
	var serr error
	flush := func() bool {
		if len(batch) == 0 {
			return true
		}
		serr = stream.Send(&pb.HistoryReadStreamResponse{Samples: batch})
		batch, size = nil, 0
		return serr == nil
	}
	err := r.ReadFrames(ctx, m.GetEntityId(), int32(m.GetComponent()), ns(m.From), to, m.GetKeyframe(), timelineOf(m.GetTimeline()), h.w.streamSettle(m.GetEntityId(), int32(m.GetComponent())), func(rec *history.Recorded) bool {
		if ctx.Err() != nil {
			return false
		}
		batch = append(batch, &pb.RecordedSample{
			Event:  &pb.EntityChangeEvent{Entity: rec.Frame, T: pb.EntityChange_EntityChangeUpdated, Now: ts(rec.Accepted)},
			Citing: rec.Detections,
		})
		size += proto.Size(rec.Frame)
		if len(batch) >= batchFrames || size >= batchBytes {
			return flush()
		}
		return true
	})
	if err == nil && serr == nil && ctx.Err() == nil {
		flush()
	}
	if serr != nil {
		return serr
	}
	if err != nil && ctx.Err() == nil {
		return connect.NewError(connect.CodeInternal, err)
	}
	return ctx.Err()
}

// timelineOf is the timeline a request asks for: fresh when it names none.
func timelineOf(tl pb.HistoryTimeline) pb.HistoryTimeline {
	if tl == pb.HistoryTimeline_HistoryTimelineAccepted {
		return tl
	}
	return pb.HistoryTimeline_HistoryTimelineFresh
}

// changeTime is when a recorded change is placed on a timeline: as
// happened at its entity's fresh, as known at the event's now; each falls
// back to the other. A change other than an update (an expiry) happened
// when it was accepted: its entity's fresh is that of its last version. This
// is where the recorder stores it (history rowFresh).
func changeTime(ev *pb.EntityChangeEvent, tl pb.HistoryTimeline) uint64 {
	fresh, accepted := ns(ev.GetEntity().GetLifetime().GetFresh()), ns(ev.Now)
	if ev.T != pb.EntityChange_EntityChangeUpdated && accepted != 0 {
		return accepted
	}
	if tl == pb.HistoryTimeline_HistoryTimelineAccepted {
		if accepted != 0 {
			return accepted
		}
		return fresh
	}
	if fresh != 0 {
		return fresh
	}
	return accepted
}

func (h *HistoryServer) Histogram(ctx context.Context, req *connect.Request[pb.HistoryHistogramRequest]) (*connect.Response[pb.HistoryHistogramResponse], error) {
	r := h.w.history
	if r == nil {
		return nil, errNoHistory
	}
	from, to := ns(req.Msg.From), ns(req.Msg.Until)
	if to == 0 || to <= from {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("until must be after from"))
	}
	width := uint64(req.Msg.BucketMs) * uint64(time.Millisecond)
	if width == 0 {
		width = (to - from) / 120
	}
	buckets, events, width := r.Histogram(from, to, width, timelineOf(req.Msg.GetTimeline()))
	out := &pb.HistoryHistogramResponse{BucketMs: uint32(min(width/uint64(time.Millisecond), math.MaxUint32))} //nolint:gosec // bounded
	for _, b := range buckets {
		out.Buckets = append(out.Buckets, &pb.HistoryBucket{From: ts(b.Start), Changes: b.Changes, Detections: b.Detections, Late: b.Late, Affiliation: b.Affiliation})
	}
	for _, e := range events {
		out.Events = append(out.Events, &pb.HistoryEvent{At: ts(e.T), Kind: e.Kind, EntityId: e.ID, Label: e.Label, Identity: e.Identity})
	}
	return connect.NewResponse(out), nil
}

// historyMerger combines what several recordings have of one entity the
// way the engine merges what it is sent: per component, fresher wins.
type historyMerger struct{}

func (historyMerger) Merge(vs []*pb.Entity) *pb.Entity {
	st := &entityState{entity: vs[0], lifetimes: componentMeta(vs[0], meta.Component{}, vs[0].Lifetime == nil)}
	for _, e := range vs[1:] {
		if merged, ok, _ := mergeEntityComponents(e.Id, st, e, meta.Component{}); ok {
			st.entity = merged
		}
	}
	// one version won outright: that version as recorded, not a copy with
	// a recomputed lifetime.from, so the result does not change form (and
	// get written again) as other sources come and go. Fresh, until and
	// stale must match: a staler copy the merge rejected is not the winner.
	sansFrom := func(e *pb.Entity) *pb.Entity {
		c := proto.Clone(e).(*pb.Entity)
		if c.Lifetime != nil {
			c.Lifetime.From = nil
		}
		return c
	}
	folded := sansFrom(st.entity)
	for i := len(vs) - 1; i >= 0; i-- {
		if proto.Equal(folded, sansFrom(vs[i])) {
			return vs[i]
		}
	}
	return st.entity
}

const (
	historyImportPath = "/history/import"
)

// handleHistoryImport adds an uploaded MCAP recording (a history download,
// a diagnostic dump, or a device's own recording) to the recorded history,
// beside what is there: reads merge them the way the engine merges what it
// is sent. The live world is untouched. Policy: is.changehistory (and is.reset, as
// for LoadMission).
//
// ?skip=<channel topic> (repeated) leaves MCAP channels out;
// ?channel=<routing channel> (repeated, "" the default) selects routing
// channels, all when none is given; ?internal=0 leaves out the entities
// without Routing (see history.ImportOptions); the selection is applied
// when the import is read. A file that does not fit in the budget less the
// local recording is refused (413, saying how much room there is): at once
// by its Content-Length, else once the upload passes it.
//
// The upload is stored as it is, as it arrives; a file not of ours is then
// scanned once for its index. An upload that stops arriving keeps nothing.
// The response is JSON once it is all in:
// {"messages","from","to","recording","imported_from","imported_to"}
// (messages and frames the file holds; the span of the whole history after
// it; the recording the file was added to; and the span of the file
// itself, on the accepted timeline: where it landed. Times RFC 3339), or
// an error status with the reason.
func handleHistoryImport(s *WorldServer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r := s.history
		if r == nil {
			http.Error(w, errNoHistory.Error(), http.StatusNotFound)
			return
		}
		slog.Warn("history import requested", "peer", req.RemoteAddr)
		// the body failing (the upload abandoned, or too large) ends the
		// import: what it read is not a file that ended there
		ctx, abandon := context.WithCancelCause(req.Context())
		defer abandon(nil)
		body := bufio.NewReaderSize(&uploadReader{r: req.Body, abandon: abandon}, 1<<20)
		if magic, err := body.Peek(len(missionpkg.MCAPMagic)); err != nil || !bytes.Equal(magic, missionpkg.MCAPMagic) {
			http.Error(w, "not an mcap file", http.StatusBadRequest)
			return
		}
		q := req.URL.Query()
		opts := history.ImportOptions{Size: max(req.ContentLength, 0)}
		opts.Channels, opts.Internal = routingQuery(q)
		if skip := q["skip"]; len(skip) > 0 {
			opts.Skip = map[string]bool{}
			for _, topic := range skip {
				opts.Skip[topic] = true
			}
		}
		st, err := r.Import(ctx, []io.Reader{body}, opts)
		if cause := context.Cause(ctx); cause != nil && err != nil {
			err = cause
		}
		switch {
		case errors.Is(err, history.ErrOverBudget):
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		case errors.Is(err, history.ErrNoHistory):
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		case err != nil:
			slog.Warn("history import", "error", err)
			http.Error(w, "import: "+err.Error(), http.StatusBadRequest)
			return
		}
		slog.Info("history import", "recording", st.Recording, "messages", st.Messages, "frames", st.Frames, "from", st.From, "to", st.To)
		stats := r.Stats()
		result := map[string]any{"messages": st.Messages + st.Frames, "recording": st.Recording}
		rfc := func(t uint64) string { return time.Unix(0, int64(t)).UTC().Format(time.RFC3339Nano) } //nolint:gosec // fits until 2262
		if stats.Min > 0 && stats.Max > 0 {
			result["from"], result["to"] = rfc(stats.Min), rfc(stats.Max)
		}
		if st.From > 0 && st.To > 0 {
			result["imported_from"], result["imported_to"] = rfc(st.From), rfc(st.To)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
}

// routingQuery reads the routing channels selected (?channel=, repeated;
// nil when none is given) and whether internal entities are (?internal=;
// nil when not given).
func routingQuery(q url.Values) (map[string]bool, *bool) {
	var chans map[string]bool
	if cs, ok := q["channel"]; ok {
		chans = map[string]bool{}
		for _, c := range cs {
			chans[c] = true
		}
	}
	var internal *bool
	if v, ok := q["internal"]; ok && len(v) > 0 {
		b := queryBool(v[0])
		internal = &b
	}
	return chans, internal
}

func queryBool(v string) bool {
	switch v {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// uploadReader reads an upload, and abandons what reads it when the upload
// fails before its end.
type uploadReader struct {
	r       io.Reader
	abandon context.CancelCauseFunc
}

func (u *uploadReader) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		u.abandon(fmt.Errorf("upload: %w", err))
	}
	return n, err
}

const historyExportPath = "/history/export"

// handleHistoryExport downloads the recorded history as one MCAP (see
// engine/history, mcap.go): one recording, the world as merged from every
// recording held under the local recording's id, and its samples. It can
// be added to a history again (POST
// /history/import). Policy: a listing read, as the HistoryService reads.
//
// ?foxglove=1 writes samples as Foxglove types where there is one, and
// detections as image annotations, so that Foxglove plays it;
// ?channel=<routing channel> (repeated, "" the default) selects routing
// channels, all when none is given; ?internal=1 adds the entities without
// Routing, which are left out unless nothing is routed.
func handleHistoryExport(s *WorldServer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r := s.history
		if r == nil {
			http.Error(w, errNoHistory.Error(), http.StatusNotFound)
			return
		}
		now := time.Now().UTC()
		w.Header().Set("Content-Type", "application/x-mcap")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s_history_%s.mcap"`,
			nodeIDShort(s.nodeID), now.Format("20060102T150405Z")))
		q := req.URL.Query()
		opts := history.ExportOptions{Foxglove: queryBool(q.Get("foxglove"))}
		opts.Channels, opts.Internal = routingQuery(q)
		mp := missionpkg.NewMCAPPacker(w, now, historyChannels(), map[string]string{
			"node": s.nodeID, "hydris_version": version.Version, "recording": r.LocalID(),
		})
		err := r.Export(req.Context(), mp, opts)
		if err == nil {
			err = mp.Close()
		}
		switch {
		case req.Context().Err() != nil:
			slog.Info("history export cancelled by the client")
		case err != nil:
			slog.Warn("history export", "error", err)
		}
	})
}
