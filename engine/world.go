package engine

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/fatih/color"
	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/artifacts"
	builtinmaps "github.com/projectqai/hydris/builtin/maps"
	"github.com/projectqai/hydris/builtin/tileserver"
	"github.com/projectqai/hydris/engine/behavior"
	"github.com/projectqai/hydris/engine/history"
	"github.com/projectqai/hydris/engine/meta"
	"github.com/projectqai/hydris/engine/transform"
	"github.com/projectqai/hydris/pkg/mediaserver"
	"github.com/projectqai/hydris/pkg/metrics"
	"github.com/projectqai/hydris/pkg/missionpkg"
	"github.com/projectqai/hydris/pkg/muxlistener"
	"github.com/projectqai/hydris/pkg/otelrecord"
	"github.com/projectqai/hydris/pkg/plugin"
	"github.com/projectqai/hydris/pkg/timesync"
	"github.com/projectqai/hydris/pkg/tracing"
	"github.com/projectqai/hydris/pkg/version"
	"github.com/projectqai/hydris/view"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"github.com/rs/cors"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// entityState colocates an entity with its per-component lifetime metadata.
type entityState struct {
	entity     *pb.Entity
	lifetimes  map[int32]meta.Component // proto field number → meta
	hardExpire bool                     // set by ExpireEntity; GC removes unconditionally
}

// version returns the trace of the entity's current version, derived from
// its id and Lifetime.fresh (see tracing.Derive). Nothing is stored for
// this: anyone who sees the entity derives the same.
func (es *entityState) version() trace.SpanContext {
	return tracing.Version(es.entity)
}

func (es *entityState) isInfinite(protoNum int32) bool {
	m, ok := es.lifetimes[protoNum]
	if !ok || m.NoLifetime {
		lt := es.entity.GetLifetime()
		return lt == nil || !lt.GetUntil().IsValid()
	}
	return m.Until.IsZero()
}

// protoNumToFieldIdx maps proto field numbers to Go struct field indices for Entity.
var protoNumToFieldIdx map[int32]int

// manualFrameProtoNum is the proto field number of Entity.TargetManualControl.
const manualFrameProtoNum int32 = int32(pb.EntityComponent_EntityComponentTargetManualControl)

// lifetimeProtoNum is the proto field number of Entity.Lifetime.
const lifetimeProtoNum int32 = int32(pb.EntityComponent_EntityComponentLifetime)

// entityWrite is the span of one entity change through a Push: merge,
// transformers and notification. Ended once the push completes.
type entityWrite struct {
	ctx  context.Context
	span trace.Span
}

// startChange opens the span of one entity change once the merge has fixed
// the version it produced: fresh is what the write stamped on the components
// it touched (the sender's fresh, or now), which is also what
// last-write-wins compares. The trace is derived from the entity id and that
// fresh (tracing.Derive), so it is the same trace any other system computes
// for this version. The span is named after the entity.
//
// If the sender named the version (set fresh on the wire) it owns the root
// span of the trace and the engine's span is its child; otherwise the engine
// stamped the version and its span is the root, carrying the derived ids.
// The previous version is linked as "replaces", derived the same way, so an
// entity's history can be walked in the collector; the RPC the change
// arrived on is linked as "carrier", which is how a write made inside another
// version's trace (a consumer enriching what it received) points back to it.
//
// ok is false when the write re-stamped the entity's current version (a
// keepalive extending until): by definition not a change, so not a trace.
// Caller holds s.l.
func (s *WorldServer) startChange(ctx context.Context, wire, stored *pb.Entity, fresh, before *timestamppb.Timestamp, external bool, started time.Time, prov meta.Component) (entityWrite, bool) {
	version := tracing.Derive(stored.GetId(), fresh)
	if !version.IsValid() || (before.IsValid() && before.AsTime().Equal(fresh.AsTime())) {
		return entityWrite{}, false
	}
	// The sampler decides on kind and builtin, so those are known at start;
	// everything else is only computed when the span is actually recorded.
	attrs := []attribute.KeyValue{
		tracing.AttrEntityID.String(stored.Id),
		tracing.AttrChangeKind.String(tracing.ChangeKind(wire)),
	}
	if prov.Builtin != "" {
		attrs = append(attrs, tracing.AttrBuiltin.String(prov.Builtin))
	}
	opts := []trace.SpanStartOption{trace.WithTimestamp(started), trace.WithAttributes(attrs...)}
	if before.IsValid() {
		opts = append(opts, trace.WithLinks(tracing.Link(tracing.Derive(stored.Id, before), "replaces")))
	}
	ectx, span := tracing.StartChange(ctx, version, external, stored.Id, opts...)
	if span.IsRecording() {
		attrs = []attribute.KeyValue{
			attribute.String("hydris.entity.fresh", fresh.AsTime().UTC().Format(time.RFC3339Nano)),
			attribute.Bool("hydris.entity.new", !before.IsValid()),
			attribute.Bool("hydris.entity.external", external),
			attribute.StringSlice("hydris.entity.components", componentNames(wire)),
			attribute.Int64("hydris.merge_us", time.Since(started).Microseconds()),
		}
		if prov.Actor != "" {
			attrs = append(attrs, tracing.AttrActor.String(prov.Actor))
		}
		if prov.OriginNode != "" {
			attrs = append(attrs, tracing.AttrNode.String(prov.OriginNode))
		}
		span.SetAttributes(attrs...)
	}
	return entityWrite{ctx: ectx, span: span}, true
}

// componentNames lists the populated component fields of an entity, for span
// attributes.
func componentNames(e *pb.Entity) []string {
	var names []string
	e.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if n := int32(fd.Number()); n != lifetimeProtoNum && fd.Number() != 1 {
			names = append(names, string(fd.Name()))
		}
		return true
	})
	return names
}

func init() {
	t := reflect.TypeOf(pb.Entity{})
	protoNumToFieldIdx = make(map[int32]int)
	for i := 0; i < t.NumField(); i++ {
		if tag := t.Field(i).Tag.Get("protobuf"); tag != "" {
			for _, part := range strings.Split(tag, ",") {
				if n, err := strconv.Atoi(part); err == nil {
					protoNumToFieldIdx[int32(n)] = i
					break
				}
			}
		}
	}
}

type WorldServer struct {
	l sync.RWMutex

	bus *Bus

	manual manualHolders

	// head maps entity IDs to their state (entity + per-component lifetimes).
	head map[string]*entityState

	// headView mirrors head's entities for the transform API (map[string]*pb.Entity).
	// Always kept in sync with head.
	headView map[string]*pb.Entity

	// worldFile is the path to persist world state (if set)
	worldFile string

	// persistNotify is signalled when a config change requires a debounced flush
	persistNotify chan struct{}

	// nodeID is the stable unique identifier for this node
	nodeID     string
	nodeEntity *pb.Entity

	// transformers manage derived entities (e.g. sensor coverage from sensor range)
	transformers     []transform.Transformer
	mediaTransformer *transform.MediaTransformer
	chatTransformer  *transform.ChatTransformer

	// startTime is reset on HardReset so the diagnostic uptime tracks
	// the lifetime of the current world, not the process.
	startTime time.Time

	policyEval *PolicyEvaluator

	// history is the cold storage recorder; nil when disabled.
	history *history.Recorder
	// spans hands the ended spans to the recorder (otel/traces)
	spans *otelrecord.SpanProcessor
	// frames decodes streams once for everyone: detectors (GrabFrame) and
	// synced media sessions, which draw detections into the pictures
	frames      *mediaserver.FrameServer
	connTracker *connTracker

	// the streams of entities: frames outside of the world's state. Use sb()
	// to reach it.
	streams    *streamHub
	streamOnce sync.Once
	// the hub once sb() started it, for those that need none otherwise
	streamsUp atomic.Pointer[streamHub]
	// the recorder the stream hub hands every frame to, once there is one
	frameRecorder atomic.Pointer[history.Recorder]

	// historyDir is where the history recorder keeps its recordings
	historyDir string
}

func (s *WorldServer) sb() *streamHub {
	s.streamOnce.Do(func() {
		s.streams = newStreamHub(s)
		s.streamsUp.Store(s.streams)
	})
	return s.streams
}

func NewWorldServer() *WorldServer {
	mediaTransformer := transform.NewMediaTransformer()
	server := &WorldServer{
		bus:              NewBus(),
		head:             make(map[string]*entityState),
		headView:         make(map[string]*pb.Entity),
		mediaTransformer: mediaTransformer,
		chatTransformer:  transform.NewChatTransformer(),
		startTime:        time.Now(),
		transformers: []transform.Transformer{
			transform.NewFixedPointTransformer(),
			transform.NewImageBboxTransformer(),
			transform.NewPolarNormalizeTransformer(),
			transform.NewPoseTransformer(),
			transform.NewCameraTransformer(),
			transform.NewAOUTransformer(),
			transform.NewShapeTransformer(),
			transform.NewClassificationTransformer(),
			mediaTransformer,
		},
	}
	server.transformers = append(server.transformers, server.chatTransformer)
	server.policyEval = NewPolicyEvaluator(server)

	// Start garbage collection ticker
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for range ticker.C {
			server.GC()
		}
	}()

	return server
}

// Node identity (hardware ID, node device entity) and the node's TLS keypair
// live in identity.go.

func isURLSafeID(s string) bool {
	if len(s) == 0 || len(s) > 250 {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			continue
		}
		switch r {
		case '-', '_', '.', '~', '@', ':':
			continue
		}
		return false
	}
	return true
}

// SetWorldFile sets the path for world state persistence
func (s *WorldServer) SetWorldFile(path string) {
	s.worldFile = path
}

// SetStreamEpoch records the epoch for a stream and notifies subscribers.
func (s *WorldServer) SetStreamEpoch(entityID string, streamIndex int, epoch time.Time) {
	s.mediaTransformer.SetEpoch(entityID, streamIndex, epoch)
	s.l.Lock()
	defer s.l.Unlock()
	if e := s.headView[entityID]; e != nil && e.Camera != nil && streamIndex < len(e.Camera.Streams) {
		e.Camera.Streams[streamIndex].Epoch = timestamppb.New(epoch)
	}
	if es, ok := s.head[entityID]; ok {
		s.bus.Dirty(context.Background(), entityID, es.entity, pb.EntityChange_EntityChangeUpdated)
	}
}

func (s *WorldServer) GetHead(id string) *pb.Entity {
	s.l.RLock()
	defer s.l.RUnlock()
	if es := s.head[id]; es != nil {
		return es.entity
	}
	return nil
}

// HeadLabel is the label of the entity id in the world now, empty when it
// has none or is not there.
func (s *WorldServer) HeadLabel(id string) string {
	s.l.RLock()
	defer s.l.RUnlock()
	if es := s.head[id]; es != nil {
		return es.entity.GetLabel()
	}
	return ""
}

func (s *WorldServer) ListEntities(ctx context.Context, req *connect.Request[pb.ListEntitiesRequest]) (*connect.Response[pb.ListEntitiesResponse], error) {
	s.l.RLock()
	defer s.l.RUnlock()

	el := make([]*pb.Entity, 0, len(s.head))
	for _, es := range s.head {
		if !s.matchesListEntitiesRequest(es.entity, req.Msg) {
			continue
		}
		el = append(el, es.entity)
	}
	sortEntities(el, req.Msg.Sort)

	response := &pb.ListEntitiesResponse{
		Entities: el,
	}
	if req.Msg.DumpInternal {
		internal := make([]*structpb.Struct, len(el))
		for i, e := range el {
			if es := s.head[e.Id]; es != nil {
				internal[i] = s.entityInternal(es)
			}
		}
		response.Internal = internal
	}
	return connect.NewResponse(response), nil
}

func (s *WorldServer) entityInternal(es *entityState) *structpb.Struct {
	components := map[string]interface{}{}
	for protoNum, cm := range es.lifetimes {
		c := map[string]interface{}{}
		if !cm.Fresh.IsZero() {
			c["fresh"] = cm.Fresh.Format(time.RFC3339Nano)
		}
		if !cm.Until.IsZero() {
			c["until"] = cm.Until.Format(time.RFC3339Nano)
		}
		if cm.NoLifetime {
			c["no_lifetime"] = true
		}
		if cm.Generated {
			c["generated"] = true
		}
		if cm.Transformer != "" {
			c["transformer"] = cm.Transformer
		}
		if cm.Reloaded {
			c["reloaded"] = true
		}
		if cm.Builtin != "" {
			c["builtin"] = cm.Builtin
		}
		if cm.Actor != "" {
			c["actor"] = cm.Actor
		}
		if cm.OriginNode != "" {
			c["origin_node"] = cm.OriginNode
		}
		if !cm.WrittenAt.IsZero() {
			c["written_at"] = cm.WrittenAt.Format(time.RFC3339Nano)
		}
		if !cm.Fresh.IsZero() {
			// The trace of this component version, derived like everyone
			// else derives it.
			v := tracing.Derive(es.entity.GetId(), timestamppb.New(cm.Fresh))
			c["trace_id"] = v.TraceID().String()
			c["span_id"] = v.SpanID().String()
		}
		c["infinite"] = es.isInfinite(protoNum)
		components[strconv.FormatInt(int64(protoNum), 10)] = c
	}
	lt := es.entity.GetLifetime()
	infinite := lt == nil || !lt.GetUntil().IsValid()
	m := map[string]interface{}{
		"components":  components,
		"infinite":    infinite,
		"hard_expire": es.hardExpire,
		"local":       s.isLocal(es.entity),
		"persisted":   s.isPersisted(es),
	}
	st, _ := structpb.NewStruct(m)
	return st
}

func (s *WorldServer) GetEntity(ctx context.Context, req *connect.Request[pb.GetEntityRequest]) (*connect.Response[pb.GetEntityResponse], error) {
	s.l.RLock()
	defer s.l.RUnlock()

	es, exists := s.head[req.Msg.Id]
	if !exists {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("entity with id %s not found", req.Msg.Id))
	}

	entity := es.entity

	response := &pb.GetEntityResponse{
		Entity: entity,
	}
	if req.Msg.DumpInternal {
		response.Internal = s.entityInternal(es)
	}
	return connect.NewResponse(response), nil
}

func (s *WorldServer) getLocalNode(ctx context.Context) (*pb.Entity, error) {
	if s.nodeID == "" {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no local node entity"))
	}
	s.l.RLock()
	defer s.l.RUnlock()
	es, ok := s.head["node."+s.nodeID]
	if !ok || es.entity == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no local node entity"))
	}

	return es.entity, nil
}

func (s *WorldServer) GetLocalNode(ctx context.Context, req *connect.Request[pb.GetLocalNodeRequest]) (*connect.Response[pb.GetLocalNodeResponse], error) {
	ln, err := s.getLocalNode(ctx)
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(&pb.GetLocalNodeResponse{Entity: ln, NodeId: s.nodeID}), nil
}

// GetSelf reports the identity the caller is authenticated as, along with that
// identity's entity (carrying its policy) when present.
func (s *WorldServer) GetSelf(ctx context.Context, req *connect.Request[pb.GetSelfRequest]) (*connect.Response[pb.GetSelfResponse], error) {
	actor := actorFromContext(ctx)
	resp := &pb.GetSelfResponse{EntityId: actor}
	s.l.RLock()
	if es, ok := s.head[actor]; ok {
		resp.Entity = es.entity
	}
	s.l.RUnlock()
	return connect.NewResponse(resp), nil
}

func (s *WorldServer) TimeSync(ctx context.Context, req *connect.Request[pb.TimeSyncRequest]) (*connect.Response[pb.TimeSyncResponse], error) {
	now := time.Now()
	if pc, ok := ctx.Value(peerEntityKey).(*peerConn); ok && req.Msg.T1.IsValid() {
		if req.Msg.T4 != nil && req.Msg.T4.IsValid() {
			prevT1 := time.UnixMicro(pc.prevT1Us.Load())
			prevT2 := time.UnixMicro(pc.prevT2Us.Load())
			prevT3 := time.UnixMicro(pc.prevT3Us.Load())
			offset, rtt := timesync.NTPSample(prevT1, prevT2, prevT3, req.Msg.T4.AsTime())
			pc.ts.Add(offset, rtt)
		}
		pc.prevT1Us.Store(req.Msg.T1.AsTime().UnixMicro())
		pc.prevT2Us.Store(now.UnixMicro())
		pc.prevT3Us.Store(now.UnixMicro())
	}
	ts := timestamppb.New(now)
	return connect.NewResponse(&pb.TimeSyncResponse{
		T1: req.Msg.T1,
		T2: ts,
		T3: ts,
	}), nil
}

func (s *WorldServer) Push(ctx context.Context, req *connect.Request[pb.EntityChangeRequest]) (*connect.Response[pb.EntityChangeResponse], error) {
	if _, err := s.write(ctx, req.Peer().Addr, req.Msg.Changes, req.Msg.Replacements); err != nil {
		return nil, err
	}
	return connect.NewResponse(&pb.EntityChangeResponse{Accepted: true}), nil
}

// write is the one write path, of Push and of stream sessions: managed
// components are dropped, samples split off and accepted by the stream hub
// without the world lock, and everything else reconciled under it, first,
// so that a reader sees a change before the samples written with it. A
// sample the hub merges into head as a preview is reconciled after. It
// returns the fresh of each change, in order: its samples', else what the
// reconciler stamped.
func (s *WorldServer) write(ctx context.Context, peerAddr string, changes, replacements []*pb.Entity) ([]*timestamppb.Timestamp, error) {
	now := time.Now()
	for _, list := range [][]*pb.Entity{changes, replacements} {
		for _, e := range list {
			dropManaged(e)
			keepEvidence(e)
		}
	}
	for _, list := range [][]*pb.Entity{changes, replacements} {
		for _, ref := range s.citedSamples(list) {
			s.sb().cite(ref, now)
		}
	}
	samples, err := s.splitSamples(ctx, changes)
	if err != nil {
		return nil, err
	}
	rsamples, err := s.splitSamples(ctx, replacements)
	if err != nil {
		return nil, err
	}

	fresh := make([]*timestamppb.Timestamp, len(changes))
	var rc, rr []*pb.Entity
	var idx []int
	// a write of samples alone takes no world lock: what is left of it
	// besides them (its id, lifetime, Controller) is no change of head
	for i, e := range changes {
		if samples[i] == nil || len(reconciledFields(e)) > 0 {
			rc = append(rc, e)
			idx = append(idx, i)
		}
	}
	for i, e := range replacements {
		if rsamples[i] == nil || len(reconciledFields(e)) > 0 {
			rr = append(rr, e)
		}
	}
	if len(rc) > 0 || len(rr) > 0 {
		f, err := s.reconcile(ctx, peerAddr, rc, rr)
		if err != nil {
			return nil, err
		}
		for j, i := range idx {
			fresh[i] = f[j]
		}
	}

	var previews []*pb.Entity
	accept := func(list []sbSample, i int) {
		for _, sm := range list {
			f, ok, preview := s.sample(sm.e, sm.n)
			if i >= 0 {
				fresh[i] = sbStamp(f)
			}
			if ok && preview {
				previews = append(previews, proto.Clone(sm.e).(*pb.Entity))
			}
		}
	}
	for i, list := range samples {
		accept(list, i)
	}
	for _, list := range rsamples {
		accept(list, -1)
	}
	if len(previews) > 0 {
		if _, err := s.reconcile(ctx, peerAddr, previews, nil); err != nil {
			return nil, err
		}
	}
	return fresh, nil
}

// dropManaged drops the components only the engine produces.
func dropManaged(e *pb.Entity) {
	m := e.ProtoReflect()
	for _, fd := range componentFields(e) {
		if behavior.IsManaged(int32(fd.Number())) {
			m.Clear(fd)
		}
	}
}

// citeDepth bounds how many hops citedSamples follows from a change through
// the entities it cites: a track cites detections, which cite a frame.
const citeDepth = 3

// citedSamples is what the changes cite, for measuring stream latency: a
// detection's frame, and transitively the frames cited by the current
// version in head of an entity a detection or track references (its
// evidence or references), so that a tracker's tracks, built from
// detections, count against the frames those were made from, with their
// fresh. A reference with a from and no until is a sample it cites itself.
func (s *WorldServer) citedSamples(list []*pb.Entity) []*pb.Reference {
	type sample struct {
		entity string
		from   int64
	}
	var out []*pb.Reference
	seen := map[sample]bool{}
	add := func(ref *pb.Reference) {
		if ref.GetEntityId() == "" || !ref.GetFrom().IsValid() || ref.Until != nil {
			return
		}
		k := sample{ref.GetEntityId(), ref.GetFrom().AsTime().UnixNano()}
		if !seen[k] {
			seen[k] = true
			out = append(out, ref)
		}
	}
	var ids []string
	cites := func(e *pb.Entity) {
		d, t := e.GetDetection(), e.GetTrack()
		add(d.GetFrame())
		for _, refs := range [][]*pb.Reference{d.GetReferences(), t.GetReferences()} {
			for _, r := range refs {
				add(r)
				if r.GetFrom() == nil {
					ids = append(ids, r.GetEntityId())
				}
			}
		}
		ids = append(ids, d.GetEvidence()...)
		ids = append(ids, t.GetEvidence()...)
	}
	for _, e := range list {
		cites(e)
	}
	if len(ids) == 0 {
		return out
	}
	visited := map[string]bool{}
	for _, e := range list {
		visited[e.GetId()] = true
	}
	s.l.RLock()
	defer s.l.RUnlock()
	for hop := 1; hop < citeDepth && len(ids) > 0; hop++ {
		next := ids
		ids = nil
		for _, id := range next {
			if id == "" || visited[id] {
				continue
			}
			visited[id] = true
			if es := s.head[id]; es != nil && (es.entity.Detection != nil || es.entity.Track != nil) {
				cites(es.entity)
			}
		}
	}
	return out
}

// keepEvidence keeps the evidence of a detection or track as the ids written
// there plus those of its references.
func keepEvidence(e *pb.Entity) {
	union := func(ids []string, refs []*pb.Reference) []string {
		out := make([]string, 0, len(ids)+len(refs))
		for _, id := range ids {
			if id != "" && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
		for _, r := range refs {
			if id := r.GetEntityId(); id != "" && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
		return out
	}
	if d := e.Detection; d != nil && (len(d.Evidence) > 0 || len(d.References) > 0) {
		d.Evidence = union(d.Evidence, d.References)
	}
	if t := e.Track; t != nil && (len(t.Evidence) > 0 || len(t.References) > 0) {
		t.Evidence = union(t.Evidence, t.References)
	}
}

// reconcile merges changes and replacements into head, as a push. It
// returns the fresh stamped on each change, nil where one was not accepted.
func (s *WorldServer) reconcile(ctx context.Context, peerAddr string, changes, replacements []*pb.Entity) ([]*timestamppb.Timestamp, error) {
	fresh := make([]*timestamppb.Timestamp, len(changes))
	s.l.Lock()
	defer s.l.Unlock()

	peer := parsePeer(peerAddr)
	pc, _ := ctx.Value(peerEntityKey).(*peerConn)
	actor := actorFromContext(ctx)
	if pc != nil {
		s.connTracker.addPush(actor)
	}
	builtinName, _ := ctx.Value(builtinNameKey).(string)
	federationNode, _ := ctx.Value(federationNodeKey).(string)
	isFederation := builtinName == "federation"
	// A federation push that declares an actor (the local link entity) is
	// credited to it; federation's own control-plane (no declared actor) falls
	// through to the normal local-node attribution.
	federationActor := isFederation && actor != anonymousEntity

	// Validate incoming entities before any merge.
	for _, e := range changes {
		if !isURLSafeID(e.Id) {
			return nil, connect.NewError(connect.CodeInvalidArgument,
				fmt.Errorf("entity id %q must be url safe and at most 250 bytes", e.Id))
		}
		if e.Routing != nil {
			for _, ch := range e.Routing.Channels {
				if ch.Name != "" && !isURLSafeID(ch.Name) {
					return nil, connect.NewError(connect.CodeInvalidArgument,
						fmt.Errorf("entity %s routing channel name %q must be url safe", e.Id, ch.Name))
				}
			}
		}
		if !isFederation && e.Controller != nil && e.Controller.Node != nil && s.nodeID != "" && *e.Controller.Node != s.nodeID {
			return nil, connect.NewError(connect.CodePermissionDenied,
				fmt.Errorf("entity %s: only federation may set Controller.Node to a foreign value", e.Id))
		}
		if !isFederation {
			for _, tr := range s.transformers {
				if err := tr.Validate(s.headView, e); err != nil {
					return nil, err
				}
			}
		}
	}
	// An upload is authorized on its entity, and writes the blob that the
	// artifact id names: an entity names no other entity's blob.
	for _, list := range [][]*pb.Entity{changes, replacements} {
		for _, e := range list {
			if id := e.GetArtifact().GetId(); id != "" && id != e.Id { //nolint:staticcheck // SA1019: Artifact.Id migration pending
				return nil, connect.NewError(connect.CodeInvalidArgument,
					fmt.Errorf("entity %s: artifact id %q is not the entity id", e.Id, id))
			}
		}
	}

	configChanged := false
	// Set when a change touches an entity that is an anchor *before* the write,
	// so re-parenting one out of authn.service also invalidates the pool.
	anchorTouched := false
	var changedIDs []string

	var peerOrigin string
	if federationActor {
		// Federation relays a remote node's changes; credit the link entity it
		// declared as actor, not this local node.
		peerOrigin = actor
	} else if peer.local && s.nodeEntity != nil {
		peerOrigin = s.nodeEntity.Id
	} else if pc != nil {
		// Remote pushes are attributed to the authenticated identity.
		peerOrigin = actor
	}

	// originNode is the node the change originated on, kept distinct from actor:
	// a federation relay carries the remote node; any other locally-applied write
	// (in-process builtin, loopback client) is this node; a remote peer has none.
	originNode := ""
	if federationNode != "" {
		originNode = federationNode
	} else if peer.local && s.nodeEntity != nil {
		originNode = s.nodeEntity.Id
	}

	prov := meta.Component{Builtin: builtinName, Actor: actor, OriginNode: originNode}

	// One trace per entity change, derived from the version it produces
	// (startChange), covering merge, transformers and notification; watchers
	// and expiry continue it later by deriving the same ids.
	writes := make(map[string]entityWrite, len(changes)+len(replacements))
	defer func() {
		for _, w := range writes {
			w.span.End()
		}
	}()

	for ci, e := range changes {
		anchorTouched = anchorTouched || isTrustAnchorLocked(s.head[e.Id])
		// What the write names, before the engine touches it: a sender that
		// set fresh owns the root of the change's trace.
		external := e.GetLifetime().GetFresh().IsValid()
		var before *timestamppb.Timestamp
		if es := s.head[e.Id]; es != nil {
			before = es.entity.GetLifetime().GetFresh()
		}
		started := time.Now()

		// Enforce lease: reject if entity is leased by a different controller.
		if e.Lease != nil {
			if es, ok := s.head[e.Id]; ok && es.entity.Lease != nil {
				if es.entity.Lease.Controller != e.Lease.Controller {
					return nil, connect.NewError(connect.CodeFailedPrecondition,
						fmt.Errorf("entity %s is leased by controller %s", e.Id, es.entity.Lease.Controller))
				}
			}
		}

		if es, ok := s.head[e.Id]; ok && es.hardExpire {
			s.expireEntity(ctx, e.Id, es)
			before = nil
		}

		var writeFresh *timestamppb.Timestamp
		if es, ok := s.head[e.Id]; ok {
			merged, accepted, stamped := mergeEntityComponents(e.Id, es, e, prov)
			if !accepted {
				continue
			}
			writeFresh = timestamppb.New(stamped)
			s.head[e.Id].entity = merged
			s.headView[e.Id] = merged
		} else {
			hadNoLifetime := lifetimeEmpty(e.Lifetime)
			if e.Lifetime == nil {
				e.Lifetime = &pb.Lifetime{}
			}
			if !e.Lifetime.From.IsValid() {
				e.Lifetime.From = timestamppb.New(time.Now())
			}
			if e.Lifetime.Fresh == nil || !e.Lifetime.Fresh.IsValid() {
				e.Lifetime.Fresh = e.Lifetime.From
			}
			writeFresh = e.Lifetime.Fresh
			s.initEntityFrom(e, prov, hadNoLifetime)
		}

		fresh[ci] = writeFresh
		if h := s.streamsUp.Load(); h != nil {
			h.reconciled(e, s.head[e.Id].entity)
		}

		// Stamp controller node after merge so we never clobber an
		// existing Controller.Id with a synthetic empty Controller.
		stored := s.head[e.Id].entity
		if w, ok := s.startChange(ctx, e, stored, writeFresh, before, external, started, prov); ok {
			if prev, dup := writes[e.Id]; dup {
				prev.span.End()
			}
			writes[e.Id] = w
		}
		if s.nodeID != "" {
			if stored.Controller == nil {
				stored.Controller = &pb.Controller{}
			}
			if stored.Controller.Node == nil {
				stored.Controller.Node = &s.nodeID
			}
		}
		if stored.Controller == nil {
			stored.Controller = &pb.Controller{}
		}
		if federationActor {
			stored.Controller.Origin = proto.String(peerOrigin)
		} else if peer.local {
			if stored.Controller.Origin == nil && s.nodeEntity != nil {
				stored.Controller.Origin = &s.nodeEntity.Id
			}
		} else if pc != nil {
			stored.Controller.Origin = proto.String(peerOrigin)
		}
		changedIDs = append(changedIDs, e.Id)
		if e.Config != nil {
			configChanged = true
		}
	}

	// Process replacements (full entity swap, no merge)
	for _, e := range replacements {
		anchorTouched = anchorTouched || isTrustAnchorLocked(s.head[e.Id])
		if !isFederation && e.Controller != nil && e.Controller.Node != nil && s.nodeID != "" && *e.Controller.Node != s.nodeID {
			return nil, connect.NewError(connect.CodePermissionDenied,
				fmt.Errorf("entity %s: only federation may set Controller.Node to a foreign value", e.Id))
		}
		external := e.GetLifetime().GetFresh().IsValid()
		var before *timestamppb.Timestamp
		if es := s.head[e.Id]; es != nil {
			before = es.entity.GetLifetime().GetFresh()
		}
		started := time.Now()
		if e.Lifetime == nil {
			e.Lifetime = &pb.Lifetime{}
		}
		if !e.Lifetime.From.IsValid() {
			e.Lifetime.From = timestamppb.New(time.Now())
		}
		if e.Lifetime.Fresh == nil || !e.Lifetime.Fresh.IsValid() {
			e.Lifetime.Fresh = e.Lifetime.From
		}
		if s.nodeID != "" {
			if e.Controller == nil {
				e.Controller = &pb.Controller{}
			}
			if e.Controller.Node == nil {
				e.Controller.Node = &s.nodeID
			}
		}
		if e.Controller == nil {
			e.Controller = &pb.Controller{}
		}
		if federationActor {
			e.Controller.Origin = proto.String(peerOrigin)
		} else if peer.local {
			if e.Controller.Origin == nil && s.nodeEntity != nil {
				e.Controller.Origin = &s.nodeEntity.Id
			}
		} else if pc != nil {
			e.Controller.Origin = proto.String(peerOrigin)
		}

		if es := s.head[e.Id]; es != nil {
			e.Stream = es.entity.Stream // survives the swap
		}
		s.initEntityFrom(e, prov)
		s.markStreamLocked(s.head[e.Id])
		if h := s.streamsUp.Load(); h != nil {
			h.reconciled(e, s.head[e.Id].entity)
		}
		if w, ok := s.startChange(ctx, e, s.head[e.Id].entity, e.Lifetime.Fresh, before, external, started, prov); ok {
			if prev, dup := writes[e.Id]; dup {
				prev.span.End()
			}
			writes[e.Id] = w
		}
		changedIDs = append(changedIDs, e.Id)
		if e.Config != nil {
			configChanged = true
		}
	}

	// Run transformers, then notify subscribers.
	// Transformers must run after merge (to see latest state) but before
	// Dirty (so subscribers see transformer-computed fields like Geo from PoseComponent).
	// Skip transforms for remote entities — transforms already ran at origin.
	for _, id := range changedIDs {
		if s.isRemoteEntity(id) {
			continue
		}
		ectx := ctx
		if w, ok := writes[id]; ok {
			ectx = w.ctx
		}
		upserted, removed, genBy := transform.RunTransformers(ectx, s.transformers, s.headView, s.bus, id, s.head[id].lifetimes)
		s.syncTransformerResults(upserted, removed)
		s.markGeneratedComponents(id, genBy[id])
		// Transformers also write components in place on other entities
		// (e.g. a child's Geo computed when its parent moves); mark those
		// too so they never masquerade as authored data.
		for _, uid := range upserted {
			s.markGeneratedComponents(uid, genBy[uid])
		}
	}
	for _, id := range changedIDs {
		ectx := ctx
		if w, ok := writes[id]; ok {
			ectx = w.ctx
		}
		_, notify := tracing.Tracer().Start(ectx, "notify")
		if notify.IsRecording() {
			notify.SetAttributes(attribute.Int("hydris.consumers", s.bus.ConsumerCount()))
		}
		s.bus.Dirty(ectx, id, s.head[id].entity, pb.EntityChange_EntityChangeUpdated)
		notify.End()
	}

	if configChanged {
		s.notifyPersist()
	}

	for _, id := range changedIDs {
		if id == authzPolicyEntity || id == authnPolicyEntity || anchorTouched || s.isAuthnSubtreeLocked(id) {
			go s.policyEval.Rebuild()
			break
		}
	}

	return fresh, nil
}

func (s *WorldServer) ExpireEntity(ctx context.Context, req *connect.Request[pb.ExpireEntityRequest]) (*connect.Response[pb.ExpireEntityResponse], error) {
	if err := validateExpireRequest(req.Msg); err != nil {
		return nil, err
	}

	s.l.Lock()
	defer s.l.Unlock()

	if req.Msg.Filter != nil {
		matched := s.expireMatchesLocked(req.Msg.Filter)
		for _, es := range matched {
			s.expireLocked(ctx, es)
		}
		return connect.NewResponse(&pb.ExpireEntityResponse{Expired: uint32(len(matched))}), nil
	}

	es, exists := s.head[req.Msg.Id]
	if !exists {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("entity with id %s not found", req.Msg.Id))
	}
	s.expireLocked(ctx, es)
	return connect.NewResponse(&pb.ExpireEntityResponse{Expired: 1}), nil
}

// validateExpireRequest requires exactly one of id or a non-empty filter.
// An empty filter matches everything, which is what HardReset is for.
func validateExpireRequest(m *pb.ExpireEntityRequest) error {
	switch {
	case m.Id != "" && m.Filter != nil:
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("set either id or filter, not both"))
	case m.Filter != nil && proto.Size(m.Filter) == 0:
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("empty filter would expire every entity"))
	case m.Id == "" && m.Filter == nil:
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("id or filter is required"))
	}
	return nil
}

// expireMatchesLocked returns the entities an ExpireEntity filter selects,
// skipping those already hard-expired. Caller holds s.l (read or write).
func (s *WorldServer) expireMatchesLocked(filter *pb.EntityFilter) []*entityState {
	var out []*entityState
	for _, es := range s.head {
		if es.hardExpire || !s.matchesEntityFilter(es.entity, filter) {
			continue
		}
		out = append(out, es)
	}
	return out
}

// expireLocked marks es for unconditional removal. Caller holds s.l.
func (s *WorldServer) expireLocked(ctx context.Context, es *entityState) {
	id := es.entity.Id
	now := timestamppb.New(time.Now())
	wasAnchor := s.isAuthnSubtreeLocked(id)

	// Marks the entity; the removal is the GC's "entity.expire" span in the
	// same trace. Started with StartSpan so the RPC is linked as carrier.
	ectx, span := tracing.StartSpan(ctx, es.version(), "entity.expire.request",
		trace.WithAttributes(tracing.AttrEntityID.String(id)))
	defer span.End()

	// Mark for unconditional removal by the GC. Subsequent pushes
	// cannot revive an entity once hard-expired.
	es.hardExpire = true

	// Also set entity-level lifetime for backward compat / visibility.
	if es.entity.Lifetime == nil {
		es.entity.Lifetime = &pb.Lifetime{}
	}
	es.entity.Lifetime.Until = now

	s.bus.Dirty(ectx, es.entity.Id, es.entity, pb.EntityChange_EntityChangeUpdated)

	// Expiring an anchor must drop it from the pool now, not at the next GC.
	if es.entity.GetPolicy() != nil || wasAnchor {
		go s.policyEval.Rebuild()
	}
}

func (s *WorldServer) HardReset(ctx context.Context, req *connect.Request[pb.HardResetRequest]) (*connect.Response[pb.HardResetResponse], error) {
	slog.Warn("hard reset requested", "peer", req.Peer().Addr)

	s.l.Lock()
	for id, es := range s.head {
		snapshot := es.entity
		deleteArtifactBlob(snapshot)
		s.deleteEntity(id)
		for _, t := range s.transformers {
			t.Resolve(s.headView, id, nil)
		}
		s.bus.Dirty(ctx, id, snapshot, pb.EntityChange_EntityChangeExpired)
	}
	if s.worldFile != "" {
		if err := os.WriteFile(s.worldFile, nil, 0o644); err != nil {
			slog.Warn("hard reset: truncate world file", "error", err)
		}
	}
	// what streams retain goes with the world (LoadMission resets here too)
	if h := s.streamsUp.Load(); h != nil {
		h.reset()
	}
	s.l.Unlock()

	s.bus.CloseAll()
	builtin.ResetHTTPHandlers()

	if err := s.LoadDefaults(builtin.DefaultWorld()); err != nil {
		slog.Warn("hard reset: reload defaults", "error", err)
	}
	s.InitNodeIdentity()

	builtin.RestartAll()

	s.policyEval.Rebuild()

	s.startTime = time.Now()

	slog.Info("hard reset complete")
	return connect.NewResponse(&pb.HardResetResponse{}), nil
}

func (s *WorldServer) LoadMission(ctx context.Context, req *connect.Request[pb.LoadMissionRequest]) (*connect.Response[pb.LoadMissionResponse], error) {
	artifactID := req.Msg.GetArtifactId()
	if artifactID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("artifact_id is required"))
	}

	slog.Warn("load mission requested", "peer", req.Peer().Addr, "artifact_id", artifactID)

	if artifacts.Server == nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("artifact server not initialized"))
	}
	store := artifacts.Server.Local()
	if store == nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("local artifact store not available"))
	}

	f, err := store.Open(ctx, artifactID)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("artifact %s: %w", artifactID, err))
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("stat artifact: %w", err))
	}

	unpacked, err := missionpkg.Unpack(ctx, f, stat.Size())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unpack: %w", err))
	}
	if unpacked.World == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("mission pack has no world.yaml"))
	}

	entities, err := ParseEntities(unpacked.World)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("parse world.yaml: %w", err))
	}
	dump := missionpkg.IsMCAP(f)

	if _, err := s.HardReset(ctx, connect.NewRequest(&pb.HardResetRequest{})); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("reset: %w", err))
	}

	// only the files of the dump's live artifacts are stored: an artifact
	// is not kept beyond its lifetime (an older dump may carry the files
	// of artifacts that had expired; nothing would delete them)
	live := map[string]bool{}
	for _, e := range entities {
		if id := e.GetArtifact().GetId(); id != "" { //nolint:staticcheck // SA1019: Artifact.Id migration pending
			live[id] = true
		}
	}
	var artifactCount uint32 = 0
	var artifactTotalSize uint64 = 0
	for _, a := range unpacked.Artifacts {
		if dump && !live[a.ID] {
			continue
		}
		if err := store.Put(ctx, a.ID, bytes.NewReader(a.Data)); err != nil {
			slog.Warn("load mission: store artifact", "id", a.ID, "error", err)
		} else {
			artifactCount += 1
			artifactTotalSize += uint64(len(a.Data))
		}
	}

	entities = adoptEntities(entities, s.nodeID)

	// A diagnostic dump carries the recorded history of the node it came
	// from: it replaces this node's history, so the loaded world can be
	// scrubbed back through what led to it. Before the push, so the loaded
	// world is recorded after it.
	if s.history != nil && dump {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			slog.Warn("load mission: rewind for history", "error", err)
		} else if hist, err := s.history.Import(ctx, []io.Reader{f}, history.ImportOptions{Replace: true}); err != nil {
			slog.Warn("load mission: import history", "error", err)
		} else {
			slog.Info("load mission: imported history", "messages", hist.Messages, "frames", hist.Frames, "from", hist.From, "to", hist.To)
		}
	}

	var loadErr string
	if _, err := s.Push(ctx, connect.NewRequest(&pb.EntityChangeRequest{Changes: entities})); err != nil {
		loadErr = fmt.Sprintf("push entities: %v", err)
		slog.Error("load mission: push entities failed after reset", "error", err)
	}

	appliedCount := len(entities)
	pack := &pb.MissionPack{
		EntityCount:       proto.Uint32(uint32(appliedCount)),
		PackVersion:       proto.String(version.Version),
		ImportedAt:        timestamppb.New(time.Now()),
		ArtifactCount:     &artifactCount,
		ArtifactTotalSize: &artifactTotalSize,
	}
	if unpacked.Index.MissionKit != nil {
		pack.Layouts = unpacked.Index.MissionKit.Layouts
	}

	s.l.Lock()
	if es, ok := s.head["node."+s.nodeID]; ok && es != nil {
		if es.entity.Device == nil {
			es.entity.Device = &pb.DeviceComponent{}
		}
		if es.entity.Device.Node == nil {
			es.entity.Device.Node = &pb.NodeDevice{}
		}
		es.entity.Device.Node.Mission = pack
	}
	s.l.Unlock()

	resp := &pb.LoadMissionResponse{Mission: pack}
	if loadErr != "" {
		resp.Error = &loadErr
	}

	slog.Info("load mission complete", "sent", len(entities), "applied", appliedCount, "error", loadErr)
	return connect.NewResponse(resp), nil
}

// NewAPIMux creates an http.ServeMux with the gRPC-Connect APIs, the media
// session endpoint (when sessions is set), healthz, and metrics registered.
// It does NOT serve the frontend — callers can add a "/" handler for that.
// Used by both StartEngine and the Wails desktop app.
func NewAPIMux(engine *WorldServer, promHandler http.Handler, sessions http.Handler, ring *LogRing) *http.ServeMux {
	mux := http.NewServeMux()

	// Tracing wraps policy so authorization is inside the RPC span.
	worldPath, worldHandler := _goconnect.NewWorldServiceHandler(engine,
		connect.WithInterceptors(tracing.ConnectInterceptor(), engine.policyEval.Interceptor()),
	)
	mux.Handle(worldPath, worldHandler)

	historyPath, historyHandler := _goconnect.NewHistoryServiceHandler(&HistoryServer{w: engine},
		connect.WithInterceptors(tracing.ConnectInterceptor(), engine.policyEval.Interceptor()),
	)
	mux.Handle(historyPath, historyHandler)

	streamPath, streamHandler := _goconnect.NewStreamServiceHandler(engine,
		connect.WithInterceptors(tracing.ConnectInterceptor(), engine.policyEval.Interceptor()),
		connect.WithReadMaxBytes(sbMaxMessageBytes),
		connect.WithSendMaxBytes(sbMaxMessageBytes),
	)
	mux.Handle(streamPath, streamHandler)

	// Decoded frames of streams, at the caller's pace (MediaService.GrabFrame).
	// The frame server reads as the media server; each call is checked as a
	// read of the topic by its caller.
	if frameConn, err := builtin.BuiltinClientConn("mediaserver"); err == nil {
		frames := mediaserver.NewFrameServer(mediaserver.GRPCConn(pb.NewWorldServiceClient(frameConn), pb.NewStreamServiceClient(frameConn)))
		engine.frames = frames
		frames.Authorize = func(ctx context.Context, peerAddr, entityID string, component pb.EntityComponent) error {
			return engine.policyEval.CheckStreamRead(ctx, _goconnect.MediaServiceGrabFrameProcedure, peerAddr, entityID, component)
		}
		mediaPath, mediaHandler := _goconnect.NewMediaServiceHandler(frames,
			connect.WithInterceptors(tracing.ConnectInterceptor(), engine.policyEval.Interceptor()),
			// frames are JPEG or raw planes: gzip barely shrinks either and
			// cost as much CPU as decoding them (a detector in this process
			// asks for raw planes over the builtin connection)
			connect.WithCompression("gzip", nil, nil),
		)
		mux.Handle(mediaPath, mediaHandler)
	} else {
		slog.Error("media service unavailable", "error", err)
	}

	if artifacts.Server != nil {
		artPath, artHandler := _goconnect.NewArtifactServiceHandler(artifacts.Server,
			connect.WithInterceptors(tracing.ConnectInterceptor(), engine.policyEval.Interceptor()),
		)
		mux.Handle(artPath, artHandler)

		// Serve mbtiles artifacts at /tiles/entity_id/z/x/y.ext
		var ts *tileserver.Server
		if local := artifacts.Server.Local(); local != nil {
			ts = tileserver.NewServer(local)
			mux.Handle("GET /tiles/{entityID}/{z}/{x}/{y}", ts.Handler())
			mux.Handle("GET /glyphs/{fontstack}/{range}", ts.GlyphsHandler())
		}

		// Access is enforced by the global policy Middleware (which wraps the
		// whole mux), so these handlers are registered directly.
		mux.Handle("GET /artifacts/{id}", handleArtifactGet(engine))
		mux.Handle("POST /artifacts/{id}", handleArtifactPost(ts))
	}

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("OK"))
	})

	if promHandler != nil {
		mux.Handle("/metrics", promHandler)
	}

	// pprof — guarded to localhost only.
	pprofMux := http.DefaultServeMux
	mux.Handle("/debug/pprof/", localhostOnly(pprofMux))

	// Plugin dev loading — localhost only.
	mux.Handle("POST /plugin/dev", localhostOnly(http.HandlerFunc(handlePluginDev)))

	// Video reaches clients only as WebRTC sessions (pkg/mediaserver): one peer
	// connection per client, streams subscribed over its control channel.
	if sessions != nil {
		mux.Handle("POST /media/session", sessions)
	}

	// Plugin map layers - proxies tile/image requests.
	var tileStore builtinmaps.TileStore
	if artifacts.Server != nil {
		tileStore = artifacts.Server.Local()
	}
	mapLayerHandler := builtinmaps.NewMapLayerHandler(tileStore)
	mux.Handle("GET /map/", mapLayerHandler)

	// Generic /plugin/<name>/... namespace for builtins to expose HTTP services.
	mux.Handle("/plugin/", builtin.HTTPHandler())

	if ring != nil {
		mux.Handle("/logs", ring)
	}
	mux.Handle("POST /mission/export", handleMissionExport(engine, ring, exportOpts{}))
	mux.Handle("POST "+historyImportPath, handleHistoryImport(engine))
	mux.Handle("GET "+historyExportPath, handleHistoryExport(engine))
	mux.Handle("POST /diagnostic/export", handleMissionExport(engine, ring, exportOpts{IncludeDiagnostic: true, AllEntities: true}))

	return mux
}

// localhostOnly rejects requests not originating from loopback.
func localhostOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// EngineConfig holds configuration for starting the engine
type EngineConfig struct {
	WorldFile       string
	NoDefaults      bool
	DisableSecurity bool
	LogRing         *LogRing
	// LogRecords is the log handler whose records the history recorder
	// keeps (otel/logs); nil records no logs.
	LogRecords *otelrecord.LogHandler
	// HistoryDir holds the recorded history: the store of the embedded
	// NATS server's JetStream. Default: a "history" directory next to the
	// world file.
	HistoryDir string
	// HistoryLimit is the storage budget of the history: a size ("1GB") or a
	// share of the disk ("80%"). Default 1GB; "0" or "off" disables it.
	HistoryLimit string
	// AdvertiseURL is the externally-reachable base URL for this node (e.g.
	// https://node.example.com). When set it is shown in the startup banner.
	AdvertiseURL string
	// WorldFlushInterval is how often the world file is rewritten; 0 is the
	// default, 10 s. Changes since the last write are lost when the process
	// ends, except a config set by a Push, which its own debounced flush
	// writes regardless of this parameter.
	WorldFlushInterval time.Duration
}

// defaultWorldFlushInterval is how often the world file is rewritten when
// EngineConfig.WorldFlushInterval is 0.
const defaultWorldFlushInterval = 10 * time.Second

// worldFlushInterval is cfg.WorldFlushInterval, or its default for 0.
func (cfg EngineConfig) worldFlushInterval() (time.Duration, error) {
	switch {
	case cfg.WorldFlushInterval < 0:
		return 0, fmt.Errorf("world flush interval %s: want more than 0", cfg.WorldFlushInterval)
	case cfg.WorldFlushInterval == 0:
		return defaultWorldFlushInterval, nil
	}
	return cfg.WorldFlushInterval, nil
}

// StartEngine starts the Hydris engine and returns the server address.
// If worldFile is provided, it loads entities from that file on startup
// and periodically flushes the current state back to the file.
func StartEngine(ctx context.Context, cfg EngineConfig) (string, error) {
	_, addr, err := StartEngineServer(ctx, cfg)
	return addr, err
}

// StartEngineServer is StartEngine but also returns the world server, for
// hosts (android) that need to drive it after startup.
func StartEngineServer(ctx context.Context, cfg EngineConfig) (*WorldServer, string, error) {
	flushEvery, ferr := cfg.worldFlushInterval()
	if ferr != nil {
		return nil, "", ferr
	}
	engine := NewWorldServer()
	// Replaced before anything in this engine can dial it.
	builtinListener := builtin.ResetBuiltinListener()

	// Default to a platform-appropriate config directory when no world file is specified.
	worldFile := cfg.WorldFile
	if worldFile == "" {
		if configDir, err := os.UserConfigDir(); err == nil {
			dir := configDir + "/hydris"
			if err := os.MkdirAll(dir, 0o755); err == nil {
				worldFile = dir + "/world.yaml"
			}
		}
	}
	// A node with no persistence directory has nowhere to keep its world state,
	// artifacts, or TLS identity — it can't run sensibly. Fail fast rather than
	// limp along storing things in the process working directory.
	if worldFile == "" {
		panic("engine: no world file and no usable config directory; refusing to start without persistence")
	}

	// The recorded history: history/ next to the world file unless given.
	engine.historyDir = cfg.HistoryDir
	if engine.historyDir == "" {
		engine.historyDir = filepath.Join(filepath.Dir(worldFile), "history")
	}

	// Set up world file persistence
	{
		engine.worldFile = worldFile

		// Load existing state from file
		if err := engine.LoadFromFile(worldFile); err != nil {
			return nil, "", fmt.Errorf("failed to load world file: %w", err)
		}

		// Rewrite the file every flushEvery, and soon after config changes
		engine.StartPeriodicFlush(flushEvery)
	}

	// Load builtin defaults with a very old lifetime.from so they never
	// overwrite entities that were persisted with a real timestamp.
	if !cfg.NoDefaults {
		if err := engine.LoadDefaults(builtin.DefaultWorld()); err != nil {
			slog.Warn("failed to load default world", "error", err)
		}
	}

	// Initialize stable node identity (after loading world state)
	engine.InitNodeIdentity()

	// Distributed tracing: propagation is always on; export only when an OTLP
	// endpoint is configured through the OTEL_* environment. The recorder
	// keeps the spans too (otel/traces), every one when recorder.service
	// asks for it.
	engine.spans = otelrecord.NewSpanProcessor()
	if err := tracing.Init(ctx, tracing.Options{
		ServiceName: "hydris",
		Version:     version.Version,
		NodeID:      engine.nodeID,
		Processors:  []sdktrace.SpanProcessor{engine.spans},
	}); err != nil {
		slog.Warn("tracing disabled", "error", err)
	}

	if cfg.DisableSecurity {
		slog.Warn("~~~~~~~~~~~~~ DANGER ~~~~~~~~~~~")
		slog.Warn("ALL SECURITY DISABLED")
		slog.Warn("DONT DO THAT")
		slog.Warn("~~~~~~~~~~~~~ DANGER ~~~~~~~~~~~")
		engine.policyEval = nil
	} else {
		engine.policyEval.Rebuild()
	}

	// Track live connections and per-actor activity (authz.service metrics).
	engine.connTracker = newConnTracker(engine)
	engine.connTracker.start(ctx)

	// Initialize Prometheus exporter and OpenTelemetry metrics
	promHandler, err := metrics.InitPrometheus()
	if err != nil {
		return nil, "", fmt.Errorf("failed to initialize prometheus: %w", err)
	}

	if err := metrics.Init(); err != nil {
		return nil, "", fmt.Errorf("failed to initialize metrics: %w", err)
	}

	if err := metrics.RegisterCollector(NewEntityMetricsCollector(engine)); err != nil {
		return nil, "", fmt.Errorf("failed to register entity metrics collector: %w", err)
	}

	// Start metrics updater
	StartMetricsUpdater(engine)

	// Get port from environment or use default
	port := os.Getenv("PORT")
	if port == "" {
		port = "50051"
	}

	// PORT must be odd. The RTSP server binds RTP on the nearest even port >=
	// PORT and RTCP on the next one (see pkg/mediaserver/rtsp.go); when PORT is even
	// the RTP listener lands on PORT itself and collides with the shared
	// API/WebRTC UDP listener, aborting startup with an opaque "address already
	// in use" only after most subsystems have come up. Fail fast with context.
	if p, err := strconv.Atoi(port); err != nil {
		return nil, "", fmt.Errorf("invalid PORT %q: %w", port, err)
	} else if p%2 == 0 {
		return nil, "", fmt.Errorf("PORT must be odd: %d is even, so the RTSP RTP listener would bind UDP :%d and collide with the API/WebRTC listener on the same port (use an odd port, e.g. %d)", p, p, p+1)
	}

	if os.Getenv("HYDRIS_SERVER") == "" {
		os.Setenv("HYDRIS_SERVER", "http://localhost:"+port)
	}

	// Set up WebRTC UDP mux so all ICE traffic goes through a single port.
	// Non-fatal: the UDP port may be taken by another app (video conferencing
	// tools grab ports in this range), and Wine fails all UDP binds because it
	// doesn't implement the SIO_UDP_CONNRESET ioctl Go issues on UDP sockets.
	// WebRTC still works via ICE over TCP on the shared mux listener.
	var udpListener net.PacketConn
	if conn, err := net.ListenPacket("udp", ":"+port); err != nil {
		slog.Warn("failed to listen UDP; WebRTC will fall back to TCP", "port", port, "error", err)
	} else {
		udpListener = conn
	}

	// Plugins are unpacked next to the world state, not in the system temp
	// dir: native plugins execute from there. Android sets its own.
	if plugin.TempDir == "" {
		if err := plugin.SetWorkDir(filepath.Join(filepath.Dir(worldFile), "plugins")); err != nil {
			return nil, "", fmt.Errorf("plugin work dir: %w", err)
		}
	}

	// Set up artifact storage.
	artDir := filepath.Join(filepath.Dir(worldFile), "artifacts")
	artLocal, err := artifacts.NewLocalStore(artDir)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create artifact store: %w", err)
	}
	grpcConn, err := builtin.BuiltinClientConn("engine")
	if err != nil {
		return nil, "", fmt.Errorf("failed to create builtin client: %w", err)
	}
	worldClient := pb.NewWorldServiceClient(grpcConn)
	artifacts.Server = artifacts.NewArtifactServer(artLocal, worldClient)

	engine.startHistory(cfg.HistoryLimit, cfg.LogRecords)

	// Generate or load the node's TLS identity, then build a server TLS config.
	// The mux listener uses it to terminate TLS on the shared port; clients are
	// invited to present a certificate (RequestClientCert) but not yet required.
	engine.InitNodeSecrets()
	var tlsConfig *tls.Config
	if cert, err := engine.loadNodeTLS(); err != nil {
		slog.Warn("node TLS identity unavailable; serving without TLS", "error", err)
	} else {
		NodeTLSCert = cert
		// The node entity predates the TLS identity; record it now.
		engine.StampNodeTLSFingerprint()
		// SECURITY: RequestClientCert skips chain checks but crypto/tls still
		// verifies CertificateVerify when a cert is presented, proving private-key
		// possession. verifyMTLS's `self` admin check relies on this. A handshake
		// path that skips CertificateVerify makes anyone with node-tls.pem admin.
		tlsConfig = &tls.Config{
			Certificates: []tls.Certificate{*cert},
			ClientAuth:   tls.RequestClientCert,
			MinVersion:   tls.VersionTLS12,
			NextProtos:   []string{"h2", "http/1.1"},
		}
	}

	// The media server plays entities' streams to clients, as WebRTC
	// sessions and over RTSP. It is a read-only client of this API; a
	// session reads as the client that opened it, under stream policy.
	mediaConn, err := builtin.BuiltinClientConn("mediaserver")
	if err != nil {
		return nil, "", fmt.Errorf("failed to create media server client: %w", err)
	}
	mediaAPI := mediaserver.GRPCConn(pb.NewWorldServiceClient(mediaConn), pb.NewStreamServiceClient(mediaConn))
	mediaAPI.History = mediaserver.GRPCHistory(pb.NewHistoryServiceClient(mediaConn))
	// synced playback draws detections into the pictures the frame server
	// decodes for the detectors anyway (NewAPIMux sets it up, before any
	// session opens)
	type authorizer = func(ctx context.Context, entity string, component pb.EntityComponent) error
	pictures := func(authorize authorizer) func(ctx context.Context, entity string, component pb.EntityComponent) (func() (*mediaserver.Picture, error), error) {
		return func(ctx context.Context, entity string, component pb.EntityComponent) (func() (*mediaserver.Picture, error), error) {
			if engine.frames == nil {
				return nil, fmt.Errorf("media service unavailable")
			}
			if authorize != nil {
				if err := authorize(ctx, entity, component); err != nil {
					return nil, err
				}
			}
			return engine.frames.Pictures(ctx, entity, component)
		}
	}
	analyzing := func(entity string, component pb.EntityComponent) bool {
		return engine.frames != nil && engine.frames.Grabbing(entity, component)
	}
	sessions := &mediaserver.SessionServer{
		Open: func(r *http.Request) (*mediaserver.Conn, error) {
			authorize, err := engine.policyEval.StreamReadAuthorizer(r)
			if err != nil {
				return nil, err
			}
			if authorize == nil {
				conn := *mediaAPI
				conn.Pictures = pictures(nil)
				conn.Analyzing = analyzing
				return &conn, nil
			}
			// replaying a recorded topic needs the right to read it, as live
			history := &mediaserver.HistoryConn{
				Read: func(ctx context.Context, entity string, component pb.EntityComponent, from time.Time, keyframe bool, timeline pb.HistoryTimeline) (func() ([]*pb.RecordedSample, error), error) {
					if err := authorize(ctx, entity, component); err != nil {
						return nil, err
					}
					return mediaAPI.History.Read(ctx, entity, component, from, keyframe, timeline)
				},
			}
			return &mediaserver.Conn{
				GetEntity: mediaAPI.GetEntity,
				Watch:     mediaAPI.Watch,
				History:   history,
				Pictures:  pictures(authorize),
				Analyzing: analyzing,
				Read: func(ctx context.Context, req *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
					for _, sc := range req.GetRead() {
						if err := authorize(ctx, sc.GetEntityId(), sc.GetComponent()); err != nil {
							return nil, err
						}
					}
					return mediaAPI.Read(ctx, req)
				},
			}, nil
		},
	}

	// Create HTTP handler: API endpoints + frontend on "/"
	mux := NewAPIMux(engine, promHandler, sessions, cfg.LogRing)

	webServer, err := view.NewWebServer()
	if err != nil {
		return nil, "", fmt.Errorf("failed to create web server: %w", err)
	}
	mux.Handle("/", webServer)

	corsHandler := cors.New(cors.Options{
		AllowOriginRequestFunc: corsOrigin(corsOriginsFromEnv()),
		AllowedMethods:         []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:         []string{"*"},
		ExposedHeaders:         []string{"Content-Disposition"},
	})

	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetUnencryptedHTTP2(true)
	httpServer := &http.Server{
		Addr:        ":" + port,
		Handler:     corsHandler.Handler(engine.policyEval.Middleware(mux)),
		ConnContext: engine.ConnContext,
		Protocols:   &protos,
	}

	// Create listener first to fail fast if port is in use
	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return nil, "", fmt.Errorf("failed to listen on port %s: %w", port, err)
	}

	// Protocol-multiplex: TLS, RTSP, HTTP, and ICE TCP share the same port.
	muxLn := muxlistener.New(listener, tlsConfig)
	webrtcAPI, err := mediaserver.NewWebRTCAPI(udpListener, muxLn.ICE())
	if err != nil {
		return nil, "", fmt.Errorf("failed to set up WebRTC: %w", err)
	}
	sessions.API = webrtcAPI

	// Start the RTSP server on the RTSP sub-listener.
	rtspServer := mediaserver.NewRTSPServer(mediaAPI, engine.policyEval.AllowMedia)
	if err := rtspServer.Start(muxLn.RTSP()); err != nil {
		return nil, "", fmt.Errorf("failed to start RTSP server: %v", err)
	}

	localIPs := getAllLocalIPs()
	green := color.New(color.FgGreen)
	cyan := color.New(color.FgCyan)
	bold := color.New(color.Bold)

	fmt.Println()
	_, _ = green.Print("  ➜ ")
	_, _ = bold.Print("Hydris World Server ")
	fmt.Printf("(%s)", version.Version)
	fmt.Println(" running at:")
	_, _ = green.Print("  ➜ ")
	fmt.Print("Local:   ")
	_, _ = cyan.Printf("http://localhost:%s\n", port)

	for _, ip := range localIPs {
		_, _ = green.Print("  ➜ ")
		fmt.Print("Network: ")
		_, _ = cyan.Printf("http://%s:%s\n", ip, port)
	}
	if cfg.AdvertiseURL != "" {
		_, _ = green.Print("  ➜ ")
		fmt.Print("Public:  ")
		_, _ = cyan.Printf("%s\n", strings.TrimRight(cfg.AdvertiseURL, "/"))
	}
	fmt.Println()

	// Serve HTTP on the HTTP sub-listener.
	go func() {
		err := httpServer.Serve(&trackingListener{muxLn.HTTP()})
		// Shutdown closes the mux, and with it this listener, before the
		// server is told to shut down.
		if err != nil && err != http.ErrServerClosed && ctx.Err() == nil {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	// Run the mux listener's accept loop.
	go func() {
		if err := muxLn.Serve(); err != nil {
			slog.Debug("mux listener closed", "error", err)
		}
	}()

	// Start in-process server for builtin services
	builtinServer := NewBuiltinServer(mux)
	go func() {
		if err := builtinServer.Serve(builtinListener); err != nil && err != http.ErrServerClosed {
			slog.Error("builtin server error", "error", err)
			os.Exit(1)
		}
	}()

	go func() {
		<-ctx.Done()
		rtspServer.Close()
		_ = muxLn.Close()
		_ = httpServer.Shutdown(context.Background())
		_ = builtinServer.Shutdown(context.Background())
		_ = tracing.Shutdown(context.Background())
	}()

	return engine, "localhost:" + port, nil
}

// setEntity stores an entity in head and updates the headView.
func (s *WorldServer) setEntity(id string, e *pb.Entity, lifetimes map[int32]meta.Component) {
	_, existed := s.head[id]
	s.head[id] = &entityState{entity: e, lifetimes: lifetimes}
	s.headView[id] = e
	// created while its streams are read (a reader came first, it expired,
	// the world was reset): its producer is to see the readers. Not under
	// the world lock, which publishing takes.
	if !existed {
		if h := s.streamsUp.Load(); h != nil && h.wants(id) {
			go s.publishStreamAs(id, true)
		}
	}
}

// setEntityMetrics overwrites an entity's Metric component (clone + swap) and
// marks it dirty, leaving Lifetime and the per-component lifetime map untouched.
// Telemetry therefore never extends the host entity's expiry — vital when the
// host is a credential (auth:*) — and the entity is still reaped on its
// own schedule. No-op if the entity is absent.
func (s *WorldServer) setEntityMetrics(id string, metrics []*pb.Metric) {
	s.l.Lock()
	defer s.l.Unlock()
	s.setEntityMetricsLocked(id, metrics)
}

// setEntityMetricsLocked is setEntityMetrics for callers already holding s.l
// (the Push handler, via connTracker.addPush).
func (s *WorldServer) setEntityMetricsLocked(id string, metrics []*pb.Metric) {
	es, ok := s.head[id]
	if !ok {
		return
	}
	updated := proto.Clone(es.entity).(*pb.Entity)
	updated.Metric = &pb.MetricComponent{Metrics: metrics}
	es.entity = updated
	s.headView[id] = updated
	s.bus.Dirty(context.Background(), id, updated, pb.EntityChange_EntityChangeUpdated)
}

// setStream sets an entity's StreamComponent. It is the engine's own: not
// persisted, never federated, and a pushed one is dropped.
// It reports whether the entity is in head to take it.
func (s *WorldServer) setStream(id string, sc *pb.StreamComponent) bool {
	s.l.Lock()
	defer s.l.Unlock()
	es, ok := s.head[id]
	if !ok {
		return false
	}
	updated := proto.Clone(es.entity).(*pb.Entity)
	updated.Stream = sc
	es.entity = updated
	s.headView[id] = updated
	s.markStreamLocked(es)
	// volatile: watchers (producers) see it, the history does not
	s.bus.DirtyUnrecorded(context.Background(), id, updated, pb.EntityChange_EntityChangeUpdated)
	return true
}

func (s *WorldServer) markStreamLocked(es *entityState) {
	if es.entity.Stream == nil {
		delete(es.lifetimes, streamNum)
		return
	}
	if es.lifetimes == nil {
		es.lifetimes = make(map[int32]meta.Component)
	}
	es.lifetimes[streamNum] = meta.Component{Generated: true, NoLifetime: true, WrittenAt: time.Now()}
}

// deleteEntity removes an entity from head and headView.
func (s *WorldServer) deleteEntity(id string) {
	delete(s.head, id)
	delete(s.headView, id)
}

func (s *WorldServer) expireEntity(ctx context.Context, id string, es *entityState) {
	deleteArtifactBlob(es.entity)
	s.deleteEntity(id)
	// what its streams retain goes with it
	if h := s.streamsUp.Load(); h != nil {
		h.forgetEntity(id)
	}
	s.bus.Dirty(ctx, id, es.entity, pb.EntityChange_EntityChangeExpired)
}

func (s *WorldServer) isRemoteEntity(id string) bool {
	es := s.head[id]
	return s.nodeID != "" && es != nil &&
		es.entity.Controller != nil &&
		es.entity.Controller.Node != nil &&
		*es.entity.Controller.Node != s.nodeID
}

// syncTransformerResults adds/removes transformer-generated entities in
// s.head so they stay in sync with s.headView.
func (s *WorldServer) syncTransformerResults(upserted, removed []string) {
	for _, uid := range upserted {
		if es, exists := s.head[uid]; exists {
			es.entity = s.headView[uid]
		} else {
			s.head[uid] = &entityState{entity: s.headView[uid]}
		}
	}
	for _, rid := range removed {
		delete(s.head, rid)
	}
}

// markGeneratedComponents detects components on an entity that have no
// lifetime entry (i.e. were set by a transformer, not by an external push)
// and marks them as Generated in the lifetimes map. genBy maps a component's
// proto field number to the transformer that produced it (from RunTransformers).
func (s *WorldServer) markGeneratedComponents(id string, genBy map[int32]string) {
	es, ok := s.head[id]
	if !ok {
		return
	}
	v := reflect.ValueOf(es.entity).Elem()
	for protoNum, fieldIdx := range protoNumToFieldIdx {
		if protoNum == lifetimeProtoNum {
			continue
		}
		f := v.Field(fieldIdx)
		if f.Kind() != reflect.Pointer || f.IsNil() {
			continue
		}
		if _, exists := es.lifetimes[protoNum]; exists {
			continue
		}
		if es.lifetimes == nil {
			es.lifetimes = make(map[int32]meta.Component)
		}
		es.lifetimes[protoNum] = meta.Component{Generated: true, NoLifetime: true, WrittenAt: time.Now(), Transformer: genBy[protoNum]}
	}
}

// lifetimeEmpty reports whether a Lifetime carries no lifetime at all: nil,
// or a message with none of from, until and fresh set. Such a push is treated
// exactly like one without a Lifetime, so an empty message never turns a
// component into a lifetime-tracked (and possibly permanent) one.
func lifetimeEmpty(l *pb.Lifetime) bool {
	return l == nil || (!l.From.IsValid() && !l.Until.IsValid() && !l.Fresh.IsValid())
}

// lifetimeTime returns the effective timestamp for a Lifetime, preferring
// Fresh over From. Returns the zero time if neither is set.
func lifetimeTime(l *pb.Lifetime) time.Time {
	if l == nil {
		return time.Time{}
	}
	if l.Fresh != nil && l.Fresh.IsValid() {
		return l.Fresh.AsTime()
	}
	if l.From != nil && l.From.IsValid() {
		return l.From.AsTime()
	}
	return time.Time{}
}

// lifetimeStale extracts the stale time from a Lifetime. Zero: none stated,
// current until until.
func lifetimeStale(l *pb.Lifetime) time.Time {
	if l != nil && l.Stale != nil && l.Stale.IsValid() {
		return l.Stale.AsTime()
	}
	return time.Time{}
}

// lifetimeUntil extracts the until time from a Lifetime. Zero means no expiry.
func lifetimeUntil(l *pb.Lifetime) time.Time {
	if l != nil && l.Until != nil && l.Until.IsValid() {
		return l.Until.AsTime()
	}
	return time.Time{}
}

// initEntity stores an entity in head with per-component lifetime metadata
// derived from the entity's Lifetime field. If noLifetime is true, the
// original push had no Lifetime set — components are marked accordingly so
// they inherit the entity's lifetime from other components during merge.
func (s *WorldServer) initEntity(e *pb.Entity, noLifetime ...bool) {
	s.initEntityFrom(e, meta.Component{}, noLifetime...)
}

// initEntityFrom stores a new entity, stamping each component with the given
// provenance. prov carries the attribution fields (Builtin/Actor/OriginNode/
// Reloaded); the lifetime and timing fields are filled in here.
func (s *WorldServer) initEntityFrom(e *pb.Entity, prov meta.Component, noLifetime ...bool) {
	s.setEntity(e.Id, e, componentMeta(e, prov, len(noLifetime) > 0 && noLifetime[0]))
}

// componentMeta is the lifetime metadata of each component of a new entity,
// nil when it has none.
func componentMeta(e *pb.Entity, prov meta.Component, nl bool) map[int32]meta.Component {
	fresh := lifetimeTime(e.Lifetime)
	until := lifetimeUntil(e.Lifetime)
	now := time.Now()

	v := reflect.ValueOf(e).Elem()
	cms := make(map[int32]meta.Component)
	for protoNum, fieldIdx := range protoNumToFieldIdx {
		if protoNum == lifetimeProtoNum {
			continue
		}
		f := v.Field(fieldIdx)
		if f.Kind() == reflect.Pointer && !f.IsNil() {
			cm := prov
			cm.Fresh, cm.Until, cm.Stale, cm.NoLifetime, cm.WrittenAt = fresh, until, lifetimeStale(e.Lifetime), nl, now
			cms[protoNum] = cm
		}
	}
	if len(cms) == 0 {
		return nil
	}
	return cms
}

// componentAccepted checks whether an incoming component should replace an existing one.
// Rules: fresher wins; on equal freshness, shorter until wins.
func componentAccepted(incomingFresh, incomingUntil time.Time, existing meta.Component) bool {
	if existing.Fresh.IsZero() || incomingFresh.IsZero() {
		return true // missing timestamps → accept
	}
	if incomingFresh.After(existing.Fresh) {
		return true
	}
	if incomingFresh.Before(existing.Fresh) {
		return false
	}
	// Identical timestamps with explicit expiry — nothing changed, reject.
	// Both-permanent (zero until) is excluded: permanent entities may carry
	// content updates at the same freshness.
	if !incomingUntil.IsZero() && incomingFresh.Equal(existing.Fresh) && incomingUntil.Equal(existing.Until) {
		return false
	}
	// Equal freshness — tiebreak: shorter until wins.
	// Zero until means no expiry (infinite), which is the longest possible.
	if incomingUntil.IsZero() && existing.Until.IsZero() {
		return true // both permanent, accept
	}
	if incomingUntil.IsZero() {
		return false // incoming is permanent (longer), existing has until (shorter) → keep existing
	}
	if existing.Until.IsZero() {
		return true // incoming has until (shorter), existing is permanent → accept
	}
	return !incomingUntil.After(existing.Until)
}

// mergeEntityComponents performs per-component LWW merge.
// Each non-nil pointer field in incoming is independently compared against
// the existing component's lifetime. Returns the merged entity and whether
// at least one component was accepted.
// The returned time is the fresh stamped on every component the write
// touched (the incoming fresh, or now when the write carried none): the
// version this write produced, which its trace is derived from.
func mergeEntityComponents(entityID string, existing *entityState, incoming *pb.Entity, prov meta.Component) (*pb.Entity, bool, time.Time) {
	merged := proto.Clone(existing.entity).(*pb.Entity)

	now := time.Now()
	inFresh := lifetimeTime(incoming.Lifetime)
	if inFresh.IsZero() {
		inFresh = now
	}
	inUntil := lifetimeUntil(incoming.Lifetime)
	inStale := lifetimeStale(incoming.Lifetime)

	srcV := reflect.ValueOf(incoming).Elem()
	mergedV := reflect.ValueOf(merged).Elem()

	anyAccepted := false

	for protoNum, fieldIdx := range protoNumToFieldIdx {
		if protoNum == lifetimeProtoNum {
			continue
		}
		sf := srcV.Field(fieldIdx)
		if sf.Kind() != reflect.Pointer || sf.IsNil() {
			continue
		}
		mf := mergedV.Field(fieldIdx)
		if !mf.CanSet() {
			continue
		}

		if em, has := existing.lifetimes[protoNum]; has && !componentAccepted(inFresh, inUntil, em) {
			continue
		}

		mf.Set(sf)
		applyComponentMergers(protoNum, merged, existing.entity)
		if existing.lifetimes == nil {
			existing.lifetimes = make(map[int32]meta.Component)
		}
		cm := prov
		cm.Fresh, cm.Until, cm.Stale, cm.NoLifetime, cm.WrittenAt = inFresh, inUntil, inStale, lifetimeEmpty(incoming.Lifetime), now
		existing.lifetimes[protoNum] = cm
		anyAccepted = true
	}

	// Update entity-level Lifetime to reflect the largest span across all components.
	// If no tracked (has-lifetime) components exist, preserve the existing Lifetime.
	if anyAccepted {
		var earliestFresh, latestFresh, latestUntil, latestStale time.Time
		permanent := false
		// the entity is stale once its last component is; a component without
		// a stale time stays current until its until (forever if permanent)
		neverStale := false
		tracked := 0
		for _, cm := range existing.lifetimes {
			if cm.NoLifetime || cm.Generated {
				continue
			}
			tracked++
			if earliestFresh.IsZero() || cm.Fresh.Before(earliestFresh) {
				earliestFresh = cm.Fresh
			}
			if cm.Fresh.After(latestFresh) {
				latestFresh = cm.Fresh
			}
			if cm.Until.IsZero() {
				permanent = true
			} else if cm.Until.After(latestUntil) {
				latestUntil = cm.Until
			}
			stale := cm.Stale
			if stale.IsZero() {
				stale = cm.Until
			}
			if stale.IsZero() {
				neverStale = true
			} else if stale.After(latestStale) {
				latestStale = stale
			}
		}
		if tracked > 0 {
			merged.Lifetime = &pb.Lifetime{
				From:  timestamppb.New(earliestFresh),
				Fresh: timestamppb.New(latestFresh),
			}
			if !permanent && !latestUntil.IsZero() {
				merged.Lifetime.Until = timestamppb.New(latestUntil)
			}
			// only worth stating when it says more than until does
			if !neverStale && !latestStale.IsZero() && (permanent || latestStale.Before(latestUntil)) {
				merged.Lifetime.Stale = timestamppb.New(latestStale)
			}
		}
		// Every accepted write is a new version of the entity: its fresh is
		// at least the write's, also when the write's components have no
		// lifetime of their own.
		if merged.Lifetime == nil {
			merged.Lifetime = &pb.Lifetime{}
		}
		if f := merged.Lifetime.GetFresh(); !f.IsValid() || f.AsTime().Before(inFresh) {
			merged.Lifetime.Fresh = timestamppb.New(inFresh)
		}
	}

	return merged, anyAccepted, inFresh
}
