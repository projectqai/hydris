package history

// # MCAP
//
// The history travels as MCAP: a history download, a diagnostic dump, or a
// recording from elsewhere. An export is one recording: the world as merged from every
// recording held, under the local recording's id (its "hydris" metadata
// "recording"), in accepted order (log time fresh, publish time accepted):
//
//	hydris/world      world.EntityChangeBatch: a keyframe of the merged
//	                  world first and every keyframe interval, the changes
//	hydris/stream/<entity>/<component>  world.EntityChangeEvent: samples
//	otel/logs, otel/traces, otel/metrics  OTLP
//	a raw channel     written back under its topic, schema and encoding
//	attachments       "artifacts/<blob id>": the artifact files kept with
//	                  the history; "hydris/index": its index (the world's
//	                  keyframes, the streams' keyframes, citations,
//	                  histogram, routing channels), by which an import
//	                  reads it without decoding it
//
// With Foxglove selected, samples that have a Foxglove type are written as
// it (see rawcodec.go), and the detections citing a video frame or image
// as foxglove.ImageAnnotations after it (see annotations.go).
//
// Export selects by routing channel: an entity's changes and samples go
// when one of its routing channels (at that time) is selected; one without
// Routing is internal.

import (
	"bytes"
	"context"
	"io"
	"sort"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/pkg/media/webcodecs"
	pb "github.com/projectqai/proto/go"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// MCAP topics.
const (
	TopicWorld   = "hydris/world"
	TopicLogs    = "otel/logs"
	TopicTraces  = "otel/traces"
	TopicMetrics = "otel/metrics"
	// RawTopicPrefix starts the topic of every stream channel.
	RawTopicPrefix = "hydris/stream/"

	// maxRecordBytes bounds one record read from a file, maxChunkBytes a
	// decompressed chunk: a crafted file can claim any length
	maxRecordBytes = 256 << 20
	maxChunkBytes  = 256 << 20
)

// RawTopic is the MCAP topic of the samples of a component of an entity,
// e.g. hydris/stream/cam1/video_frame.
func RawTopic(entity, component string) string { return RawTopicPrefix + entity + "/" + component }

// entityFields are the fields of world.Entity, the components.
var entityFields = (&pb.Entity{}).ProtoReflect().Descriptor().Fields()

// ComponentName is the name of a component of an entity, its field's name
// (video_frame); "" for none.
func ComponentName(n int32) string {
	if fd := entityFields.ByNumber(protoreflect.FieldNumber(n)); fd != nil {
		return string(fd.Name())
	}
	return ""
}

// ComponentNumber is the component of a name, 0 for none.
func ComponentNumber(name string) int32 {
	if fd := entityFields.ByName(protoreflect.Name(name)); fd != nil {
		return int32(fd.Number())
	}
	return 0
}

// schemaFor is the MCAP schema of a protobuf message: its name and the
// FileDescriptorSet of its file and what that imports.
func schemaFor(m proto.Message, id uint16) *mcap.Schema {
	d := m.ProtoReflect().Descriptor()
	set := &descriptorpb.FileDescriptorSet{}
	seen := map[string]bool{}
	var add func(fd protoreflect.FileDescriptor)
	add = func(fd protoreflect.FileDescriptor) {
		if seen[fd.Path()] {
			return
		}
		seen[fd.Path()] = true
		imports := fd.Imports()
		for i := range imports.Len() {
			add(imports.Get(i).FileDescriptor)
		}
		set.File = append(set.File, protodesc.ToFileDescriptorProto(fd))
	}
	add(d.ParentFile())
	b, err := proto.Marshal(set)
	if err != nil {
		panic("history: marshal descriptor: " + err.Error())
	}
	return &mcap.Schema{ID: id, Name: string(d.FullName()), Encoding: "protobuf", Data: b}
}

var (
	batchSchema   = schemaFor(&pb.EntityChangeBatch{}, 1)
	logsSchema    = schemaFor(&logspb.LogsData{}, 2)
	tracesSchema  = schemaFor(&tracepb.TracesData{}, 3)
	rawSchema     = schemaFor(&pb.EntityChangeEvent{}, 5)
	metricsSchema = schemaFor(&metricspb.MetricsData{}, 6)
)

// Schema is the MCAP schema of the world's messages: world.EntityChangeBatch.
func Schema() mcap.Schema { return *batchSchema }

// StreamSchema is the MCAP schema of a stream's samples
// (hydris/stream/<entity>/<component>): world.EntityChangeEvent.
func StreamSchema() mcap.Schema { return *rawSchema }

// Channel is an exported channel of the world: its topic and the schema of
// its messages.
type Channel struct {
	Topic  string
	Schema mcap.Schema
}

// Channels are the world's channels: what a pack declares up front.
// Stream channels follow as their samples come.
func Channels() []Channel {
	return []Channel{
		{TopicWorld, *batchSchema},
		{TopicLogs, *logsSchema},
		{TopicTraces, *tracesSchema},
		{TopicMetrics, *metricsSchema},
	}
}

// otelSchemas are the schemas of the telemetry topics.
var otelSchemas = map[string]*mcap.Schema{
	TopicLogs:    logsSchema,
	TopicTraces:  tracesSchema,
	TopicMetrics: metricsSchema,
}

// Sink is where an export writes: an MCAP pack (missionpkg.MCAPPacker).
type Sink interface {
	// WriteMessageOn appends a message on topic, on a channel of schema,
	// message encoding ("" protobuf) and meta, made before its first
	// message.
	WriteMessageOn(topic string, schema mcap.Schema, encoding string, meta map[string]string, logT, pubT uint64, data []byte) error
	// WriteAttachment adds a file, unless one of that name was written.
	WriteAttachment(name, mediaType string, size int64, r io.Reader)
}

// ExportOptions shape an Export.
type ExportOptions struct {
	// Foxglove writes samples as Foxglove types where there is one, and
	// detections as image annotations.
	Foxglove bool
	// Channels are the routing channels selected ("" the default); nil:
	// every one.
	Channels map[string]bool
	// Internal selects the entities without Routing; nil: only when
	// nothing in the history is routed.
	Internal *bool
}

// RoutingChannels are the routing channels of the recorded history, and
// whether it holds internal entities, from the files' indexes.
func (r *Recorder) RoutingChannels() (channels []string, internal bool) {
	seen := map[string]bool{}
	for _, rec := range r.snapshotRecs() {
		for _, f := range rec.snapshotFiles() {
			idx, err := r.indexOf(f)
			if err != nil {
				continue
			}
			for _, c := range idx.GetRoutingChannels() {
				seen[c] = true
			}
			internal = internal || idx.GetInternal()
		}
	}
	return sortedKeys2(seen), internal
}

// selection says which entities a routing channel selection keeps.
type selection struct {
	channels map[string]bool // nil: all
	internal bool
}

func (s selection) keeps(e *pb.Entity) bool {
	chans, internal := routingOf(e)
	if internal {
		return s.internal
	}
	for _, c := range chans {
		if s.channels == nil || s.channels[c] {
			return true
		}
	}
	return false
}

// exporter is what an Export keeps as it goes.
type exporter struct {
	w     Sink
	o     ExportOptions
	sel   selection
	state worldState
	// interval between the keyframes written; the last one's time
	interval, lastKF uint64
	ann              *Annotations
	params           map[string]*streamParams // per stream topic
	size             map[string][2]int        // stream topic → picture size
	routing          map[string]bool
	internal         bool
	// idx derives the export's index, with chanID the ids of its channels
	// (nil: the sink does not say; the index then holds only its routing
	// channels)
	idx    *indexer
	chanID func(topic, schema string) uint16
	chunks chunkedSink // nil: the index says no chunks, nor views
	views  []*pb.HistoryIndex_View
}

// channelIDs is a Sink that says which channel it wrote a message on.
type channelIDs interface {
	ChannelID(topic, schema string) uint16
}

// chunkedSink is a Sink that says which chunk it wrote a message into
// (numbered from 0, the open one until Flush), and where its chunks are
// once written (missionpkg.MCAPPacker).
type chunkedSink interface {
	Chunk() int
	Flush() error
	ChunkOffsets() []uint64
}

// index notes a message just written into the export's index, with the
// number of the chunk it went into (made an offset by chunkOffsets).
func (x *exporter) index(topic string, schema *mcap.Schema, m message) {
	if x.chanID == nil {
		return
	}
	if x.chunks != nil {
		m.chunk = uint64(x.chunks.Chunk()) //nolint:gosec // a count
	}
	if id := x.chanID(topic, schema.Name); id != 0 {
		x.idx.add(&chanInfo{id: id, topic: topic}, m)
	}
}

// chunkOffsets makes the chunk numbers of the index's entries the offsets
// of those chunks in the file, once they are written; without them, 0 (not
// known).
func chunkOffsets(idx *pb.HistoryIndex, offs []uint64) {
	fix := func(es []*pb.HistoryIndexEntry) {
		for _, e := range es {
			if n := e.GetChunk(); n < uint64(len(offs)) {
				e.Chunk = offs[n]
			} else {
				e.Chunk = 0
			}
		}
	}
	for _, k := range idx.GetKeyframes() {
		fix(k.GetEntries())
	}
	for _, c := range idx.GetCitations() {
		fix(c.GetEntries())
	}
}

// entity is an entity as the export's world has it, nil when it has none.
func (x *exporter) entity(id string) *pb.Entity {
	if e := x.state[id]; e != nil && !e.gone {
		return e.entity()
	}
	return nil
}

func (x *exporter) note(e *pb.Entity) {
	chans, internal := routingOf(e)
	for _, c := range chans {
		x.routing[c] = true
	}
	x.internal = x.internal || internal
}

// keyframe writes a keyframe of the world selected at t.
func (x *exporter) keyframe(t uint64) error {
	x.lastKF = t
	data := x.state.keyframe(func(_ string, e *stateEntry) bool {
		ent := e.entity()
		if ent == nil || !x.sel.keeps(ent) {
			return false
		}
		x.note(ent)
		return true
	})
	if err := x.w.WriteMessageOn(TopicWorld, *batchSchema, "", nil, t, t, data); err != nil {
		return err
	}
	x.index(TopicWorld, batchSchema, message{logT: t, pubT: t, data: data})
	if x.chunks != nil {
		// a view from it: it is written before the change accepted at t,
		// so it holds what was accepted before
		x.views = append(x.views, &pb.HistoryIndex_View{Accepted: tsOf(t - min(t, 1)), Chunk: uint64(x.chunks.Chunk()), KeyframeTime: tsOf(t)}) //nolint:gosec // a count
	}
	return nil
}

// write writes one message read, at its place in accepted order.
func (x *exporter) write(m timed) error {
	if m.topic != TopicWorld || !isKeyframeBatch(m.data) {
		if x.lastKF == 0 || m.acc >= x.lastKF+x.interval {
			if err := x.keyframe(m.acc); err != nil {
				return err
			}
		}
	}
	switch {
	case m.topic == TopicWorld:
		if isKeyframeBatch(m.data) {
			// each recording's keyframe holds its own entities
			x.state.upsert(m.data, m.acc)
			return nil
		}
		var b pb.EntityChangeBatch
		if proto.Unmarshal(m.data, &b) != nil {
			return nil
		}
		keep := false
		for _, ev := range b.Events {
			e := ev.GetEntity()
			if ev.T != pb.EntityChange_EntityChangeUpdated {
				if old := x.entity(e.GetId()); old != nil {
					e = old
				}
			}
			if x.sel.keeps(e) {
				keep = true
				x.note(e)
			}
		}
		x.state.applyRow(m.data, m.fresh, m.acc)
		if !keep {
			return nil
		}
		if err := x.w.WriteMessageOn(TopicWorld, *batchSchema, "", nil, m.fresh, m.acc, m.data); err != nil {
			return err
		}
		x.index(TopicWorld, batchSchema, message{logT: m.fresh, pubT: m.acc, data: m.data})
		return nil
	case otelSchemas[m.topic] != nil:
		return x.w.WriteMessageOn(m.topic, *otelSchemas[m.topic], "", nil, m.fresh, m.acc, m.data)
	}
	entity, component, ok := TopicOfRaw(m.topic)
	if !ok {
		return nil
	}
	ev, fresh, ok := sampleOf(m.data)
	if !ok {
		return nil
	}
	world := x.entity(entity)
	if world == nil {
		world = &pb.Entity{Id: entity}
	}
	if !x.sel.keeps(world) {
		return nil
	}
	x.note(world)
	meta := map[string]string{"entity": entity, "component": component}
	e := ev.GetEntity()
	if mm := e.GetMcapMessage(); mm != nil {
		if ch := world.GetMcapChannel(); ch != nil {
			// a foreign channel kept raw goes back as it came
			for k, v := range ch.GetMetadata() {
				meta[k] = v
			}
			meta["entity"], meta["component"] = entity, component
			schema := mcap.Schema{Name: ch.GetSchemaName(), Encoding: ch.GetSchemaEncoding(), Data: ch.GetSchema()}
			return x.w.WriteMessageOn(ch.GetTopic(), schema, ch.GetMessageEncoding(), meta, fresh, m.acc, mm.GetData())
		}
	}
	if x.o.Foxglove {
		ps := x.params[m.topic]
		if ps == nil {
			ps = &streamParams{}
			x.params[m.topic] = ps
		}
		schema, data := encodeFoxglove(e, time.Unix(0, int64(fresh)), webcodecs.ContentType(world.GetVideo().GetCodec()), world.GetAudio(), ps) //nolint:gosec // fits until 2262
		if schema != nil {
			if err := x.w.WriteMessageOn(m.topic, *schema, "", meta, fresh, m.acc, data); err != nil {
				return err
			}
			x.index(m.topic, schema, message{logT: fresh, pubT: m.acc, data: m.data})
			if wd, ht, ok := FrameSize(schema.Name, data); ok {
				x.size[m.topic] = [2]int{wd, ht}
			}
			sz := x.size[m.topic]
			ann, ok := x.ann.take(entity, component, time.Unix(0, int64(fresh)), sz[0], sz[1]) //nolint:gosec // fits until 2262
			if !ok {
				return nil
			}
			meta := map[string]string{"entity": entity, "component": component, "annotates": m.topic}
			return x.w.WriteMessageOn(m.topic+AnnotationsSuffix, *annotationsSchema, "", meta, fresh, m.acc, ann)
		}
	}
	if err := x.w.WriteMessageOn(m.topic, *rawSchema, "", meta, fresh, m.acc, m.data); err != nil {
		return err
	}
	x.index(m.topic, rawSchema, message{logT: fresh, pubT: m.acc, data: m.data})
	return nil
}

// Export writes the recorded history, of every recording merged into one,
// to w, in accepted order: the world's changes, with keyframes of it, and
// the samples, then the artifact files kept with it and the export's own
// index (its routing channels). See ExportOptions.
func (r *Recorder) Export(ctx context.Context, w Sink, o ExportOptions) error {
	r.Flush()
	recs := r.snapshotRecs()
	sel := selection{channels: o.Channels}
	if o.Internal != nil {
		sel.internal = *o.Internal
	} else {
		routed, _ := r.RoutingChannels()
		sel.internal = len(routed) == 0
	}
	x := &exporter{w: w, o: o, sel: sel, state: worldState{}, interval: uint64(r.o.KeyframeInterval), ann: newAnnotations(),
		params: map[string]*streamParams{}, size: map[string][2]int{}, routing: map[string]bool{}, idx: newIndexer()}
	if c, ok := w.(channelIDs); ok {
		x.chanID = c.ChannelID
	}
	if c, ok := w.(chunkedSink); ok {
		x.chunks = c
	}

	// One pass, in accepted order. A frame's detections come after it,
	// once the detector is done: everything is held back exportLookahead,
	// so that a frame is written with all of its detections known.
	var held []timed // in accepted order, not yet written
	var werr error
	merged(ctx, recs, aheadMessages, func(ctx context.Context, rec *recording, out chan<- timed) error {
		return r.scanTo(ctx, rec, Accepted, 0, ^uint64(0), nil, out)
	}, func(m timed) bool {
		if o.Foxglove && m.topic == TopicWorld && !isKeyframeBatch(m.data) {
			var b pb.EntityChangeBatch
			if proto.Unmarshal(m.data, &b) == nil {
				for _, ev := range b.GetEvents() {
					if ev.GetT() == pb.EntityChange_EntityChangeUpdated {
						x.ann.add(ev.GetEntity())
					}
				}
			}
		}
		held = append(held, m)
		n := 0
		for n < len(held) && held[n].acc+uint64(exportLookahead) < m.acc {
			if werr = x.write(held[n]); werr != nil {
				return false
			}
			n++
		}
		held = held[:copy(held, held[n:])]
		return true
	})
	for _, m := range held {
		if werr != nil || ctx.Err() != nil {
			break
		}
		werr = x.write(m)
	}
	if werr != nil {
		return werr
	}

	idx := x.idx.index()
	if x.chanID == nil {
		idx = &pb.HistoryIndex{}
	}
	var offs []uint64
	if x.chunks != nil {
		if err := x.chunks.Flush(); err != nil {
			return err
		}
		offs = x.chunks.ChunkOffsets()
	}
	chunkOffsets(idx, offs)
	for _, v := range x.views {
		if v.GetChunk() < uint64(len(offs)) {
			v.Chunk = offs[v.GetChunk()]
			idx.Views = append(idx.Views, v)
		}
	}
	idx.RoutingChannels, idx.Internal = sortedKeys2(x.routing), x.internal
	if data, err := proto.Marshal(idx); err == nil {
		w.WriteAttachment(IndexAttachment, IndexMediaType, int64(len(data)), bytes.NewReader(data))
	}
	return ctx.Err()
}

// exportLookahead is how long after a frame its detections may come and
// still be exported with it: how far an export holds messages back.
const exportLookahead = 5 * time.Second

func sortedKeys2[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
