package history

// How a stored import is read (see stored.go): a file of ours through its
// own index (tableFromIndex); any other by one scan of it, whose table,
// views' indexes and keyframes are written into the file's tail (tail.go).

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/pkg/media/webcodecs"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	batchMediaType = "application/x-protobuf; proto=world.EntityChangeBatch"
	storedRunLimit = 1 << 20 // records outside chunks: read in runs of about this
)

// ---------------------------------------------------------------------------
// a file of ours, by its own index

// worldChannels are the channels of a file that are its world as ours
// writes it.
func worldChannels(info *mcap.Info) map[uint16]bool {
	out := map[uint16]bool{}
	for id, c := range info.Channels {
		sc := info.Schemas[c.SchemaID]
		if sc != nil && sc.Name == schemaBatch && LandingOf(c.Topic, sc.Name, c.MessageEncoding, c.Metadata, "").Kind == LandWorld {
			out[id] = true
		}
	}
	return out
}

// errNeedsIndex: a stored file has no index that says its views (none,
// or one from before views were in it): it is scanned again.
var errNeedsIndex = errors.New("history: no index of views")

// tableFromIndex is the table of a stored file, and its views' indexes, as
// its summary and its index (hydris/index) say: nothing of it is decoded.
// errNeedsIndex: its index does not do.
func tableFromIndex(path string, rec, node string) (t *storedTable, idxs []*pb.HistoryIndex, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	rd, err := mcap.NewReader(f)
	if err != nil {
		return nil, nil, err
	}
	info, err := rd.Info()
	if err != nil {
		return nil, nil, fmt.Errorf("history: no summary (%w): %w", err, errNeedsIndex)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, nil, err
	}
	idx, err := FileIndex(f)
	if err != nil || idx == nil || len(idx.GetViews()) == 0 {
		return nil, nil, errNeedsIndex
	}
	t = &storedTable{Recording: rec, Node: node, Foreign: idx.GetForeign(), World: map[uint16]bool{}}
	if !t.Foreign {
		t.World = worldChannels(info)
	}
	for id, sc := range info.Schemas {
		t.Schemas = append(t.Schemas, storedSchema{ID: id, Name: sc.Name, Encoding: sc.Encoding, Data: sc.Data})
	}
	for id, c := range info.Channels {
		t.Channels = append(t.Channels, storedChannel{ID: id, Schema: c.SchemaID, Topic: c.Topic, Encoding: c.MessageEncoding, Meta: c.Metadata})
	}
	sort.Slice(t.Schemas, func(i, j int) bool { return t.Schemas[i].ID < t.Schemas[j].ID })
	sort.Slice(t.Channels, func(i, j int) bool { return t.Channels[i].ID < t.Channels[j].ID })
	if st := info.Statistics; st != nil {
		for id, n := range st.ChannelMessageCounts {
			c := info.Channels[id]
			if c == nil {
				continue
			}
			if t.World[id] || otelSchemas[c.Topic] != nil {
				t.Messages += n
			} else {
				t.Frames += n
			}
		}
	}
	// the chunks: the index's, else the summary's
	if cs := idx.GetChunks(); len(cs) > 0 {
		for _, c := range cs {
			sc := storedChunk{Off: int64(c.GetOffset()), Len: int64(c.GetLength()), Start: nsOf(c.GetStart()), End: nsOf(c.GetEnd()), Acc0: nsOf(c.GetFirstAccepted())} //nolint:gosec // offsets
			for _, ch := range c.GetChannels() {
				sc.Channels = append(sc.Channels, uint16(ch)) //nolint:gosec // an MCAP channel id
			}
			t.Chunks = append(t.Chunks, sc)
		}
	} else {
		cis := slices.Clone(info.ChunkIndexes)
		sort.Slice(cis, func(i, j int) bool { return cis[i].ChunkStartOffset < cis[j].ChunkStartOffset })
		for _, ci := range cis {
			c := storedChunk{Off: int64(ci.ChunkStartOffset), Len: int64(ci.ChunkLength), Start: ci.MessageStartTime, End: ci.MessageEndTime} //nolint:gosec // offsets
			// the channels it holds, as its message indexes name them;
			// none named: not known
			if len(ci.MessageIndexOffsets) > 0 {
				c.Channels = slices.Sorted(maps.Keys(ci.MessageIndexOffsets))
			}
			t.Chunks = append(t.Chunks, c)
		}
	}
	chunkAt := map[uint64]int{} // by offset
	for i, c := range t.Chunks {
		chunkAt[uint64(c.Off)] = i //nolint:gosec // an offset
	}
	// the views, each up to the next
	for k, v := range idx.GetViews() {
		c, ok := chunkAt[v.GetChunk()]
		if !ok {
			return nil, nil, fmt.Errorf("history: view %d at no chunk (%d): %w", k, v.GetChunk(), errNeedsIndex)
		}
		sv := storedViewInfo{T: nsOf(v.GetAccepted()), C0: c}
		if kt := nsOf(v.GetKeyframeTime()); kt != 0 {
			sv.InFile, sv.KC, sv.KT, sv.K0 = true, c, kt, kt
		}
		t.Views = append(t.Views, sv)
	}
	t.Views[0].C0, t.Views[0].K0 = 0, 0 // what comes before its keyframe too
	for k := range t.Views {
		v := &t.Views[k]
		if k+1 < len(t.Views) {
			v.C1, v.K1 = t.Views[k+1].C0, t.Views[k+1].K0
		} else {
			v.C1 = len(t.Chunks)
		}
		v.AccLast = v.T
		for i := v.C0; i < len(t.Chunks) && (i < v.C1 || (i == v.C1 && v.K1 != 0)); i++ {
			c := t.Chunks[i]
			if v.Fresh[0] == 0 || (c.Start != 0 && c.Start < v.Fresh[0]) {
				v.Fresh[0] = c.Start
			}
			v.Fresh[1] = max(v.Fresh[1], c.End)
			v.AccLast = max(v.AccLast, c.End, c.Acc0)
		}
	}
	// where the attachments of a scanned file are
	t.Keyframes = map[int]int64{}
	for _, ai := range info.AttachmentIndexes {
		if k, ok := strings.CutPrefix(ai.Name, storedKeyframeAtt); ok {
			if n, err := strconv.Atoi(k); err == nil {
				t.Keyframes[n] = int64(ai.Offset) //nolint:gosec // an offset
			}
		}
		if ai.Name == storedEntitiesAtt {
			t.Entities = int64(ai.Offset) //nolint:gosec // an offset
		}
	}
	for k, v := range t.Views {
		if !v.InFile && t.Keyframes[k] == 0 {
			return nil, nil, fmt.Errorf("history: view %d without its keyframe: %w", k, errNeedsIndex)
		}
	}
	idxs = splitIndex(idx, t, chunkAt)
	return t, idxs, nil
}

// splitIndex is a file's index split by view: by time, and by the chunk an
// entry is in. Its channels are the file's channels as read (synthStream +
// the file's id).
func splitIndex(idx *pb.HistoryIndex, t *storedTable, chunkAt map[uint64]int) []*pb.HistoryIndex {
	viewAt := func(at uint64) int {
		k := sort.Search(len(t.Views), func(i int) bool { return t.Views[i].T > at }) - 1
		return max(k, 0)
	}
	viewOfChunk := func(off uint64, at uint64) int {
		c, ok := chunkAt[off]
		if !ok {
			return viewAt(at)
		}
		for k, v := range t.Views {
			if c >= v.C0 && (c < v.C1 || (c == v.C1 && v.K1 != 0 && at < v.K1)) {
				return k
			}
		}
		return viewAt(at)
	}
	idxs := make([]*pb.HistoryIndex, len(t.Views))
	for k := range idxs {
		idxs[k] = &pb.HistoryIndex{}
	}
	for _, b := range idx.GetBuckets() {
		k := viewAt(nsOf(b.GetFrom()))
		idxs[k].Buckets = append(idxs[k].Buckets, b)
	}
	for _, e := range idx.GetEvents() {
		k := viewAt(nsOf(e.GetAt()))
		idxs[k].Events = append(idxs[k].Events, e)
	}
	for _, kf := range idx.GetKeyframes() {
		if t.World[uint16(kf.GetChannel())] { //nolint:gosec // a channel id
			continue // the views say
		}
		ch := uint32(synthStream) + kf.GetChannel()
		byView := map[int]*pb.HistoryIndex_Keyframes{}
		for _, e := range kf.GetEntries() {
			if _, ok := chunkAt[e.GetChunk()]; !ok {
				continue
			}
			k := viewOfChunk(e.GetChunk(), nsOf(e.GetTime()))
			g := byView[k]
			if g == nil {
				g = &pb.HistoryIndex_Keyframes{Channel: ch}
				byView[k] = g
				idxs[k].Keyframes = append(idxs[k].Keyframes, g)
			}
			g.Entries = append(g.Entries, e)
		}
	}
	for _, ci := range idx.GetCitations() {
		byView := map[int]*pb.HistoryIndex_Citations{}
		for _, e := range ci.GetEntries() {
			if _, ok := chunkAt[e.GetChunk()]; !ok {
				continue
			}
			k := viewOfChunk(e.GetChunk(), nsOf(e.GetTime()))
			g := byView[k]
			if g == nil {
				g = &pb.HistoryIndex_Citations{EntityId: ci.GetEntityId()}
				byView[k] = g
				idxs[k].Citations = append(idxs[k].Citations, g)
			}
			g.Entries = append(g.Entries, e)
		}
	}
	idxs[0].RoutingChannels, idxs[0].Internal = idx.GetRoutingChannels(), idx.GetInternal()
	return idxs
}

// ---------------------------------------------------------------------------
// any other file, by one scan

// scanBuilder makes the tail of a file by one scan of it.
type scanBuilder struct {
	s        *storedFile
	sw       *tailWriter
	interval uint64
	label    string
	state    worldState
	x        *indexer
	idxs     []*pb.HistoryIndex
	extras   map[string]*pb.Entity
	seenCh   map[uint16]bool
	sizedCh  map[uint16]bool // video channels whose size was found
	// the fresh span of the whole file
	first, last uint64

	// what the file is, known at its first chunk or message (resolve)
	meta     func(md map[string]string) (scanMeta, error)
	resolved bool
	tailPath string // where the tail is written, once resolved
	// where the file's data section ends: its DataEnd, or the end of its
	// last whole record
	dataEnd int64

	// the file's index, once finished
	merged *pb.HistoryIndex

	// buffers reused from record to record, chunk to chunk
	rec, recs []byte
	msgs      []mcap.Message
}

type emitted struct {
	ci         *chanInfo
	fresh, acc uint64
	data       []byte // a world message, logs, spans, metrics
	sample     bool   // a sample, its data not read
	keyframe   bool   // a sample a read may start at
}

// scanMeta is what a scanned file is.
type scanMeta struct {
	rec, node, label string
	foreign          bool
}

// errScanDeferred: the file is one of ours, read through its own index
// once it is whole rather than scanned.
var errScanDeferred = errors.New("history: scan deferred")

// scanInput is a file to scan, possibly as it is written: r reads it from
// its start; meta is called once at its first chunk or message (or its
// end) with the "hydris" metadata before it, and says what the file is,
// or errScanDeferred.
type scanInput struct {
	r    io.Reader
	meta func(md map[string]string) (scanMeta, error)
}

// scanStored scans a whole stored file and writes its tail (scanFile,
// finishStored): up to the tail it has, if any (one written before, or an
// index of ours that does not do), which the new one replaces. Whether it
// is one of ours its "hydris" metadata says.
func scanStored(path, rec, node, label string, skip map[string]bool, interval uint64) (*storedTable, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if cut := tailStart(f); cut > 0 {
		r = io.LimitReader(f, cut)
	}
	t, tail, err := scanFile(path, scanInput{
		r: r,
		meta: func(md map[string]string) (scanMeta, error) {
			return scanMeta{rec: rec, node: node, label: label, foreign: md["recording"] == ""}, nil
		},
	}, skip, interval)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	return t, finishStored(path, t, tail)
}

// tailStart is where the attachments of a tail (or an index) start in a
// file with a summary, 0 when it has none of them.
func tailStart(f *os.File) int64 {
	rd, err := mcap.NewReader(f)
	if err != nil {
		return 0
	}
	info, err := rd.Info()
	if err != nil {
		return 0
	}
	var cut int64
	for _, ai := range info.AttachmentIndexes {
		if off := int64(ai.Offset); isTailAtt(ai.Name) && (cut == 0 || off < cut) { //nolint:gosec // an offset
			cut = off
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0
	}
	return cut
}

// scanFile reads the file at path by one read-only scan, and writes what
// its tail is to hold (finishStored puts it in place): its chunks, a view
// (and a keyframe) every interval of its accepted time, the views'
// indexes. A file cut short is read as far as it is whole.
func scanFile(path string, in scanInput, skip map[string]bool, interval uint64) (*storedTable, *tailWriter, error) {
	s := &storedFile{path: path, sel: storedSelection{Skip: skip, AllChannels: true, Internal: true},
		t: storedTable{World: map[uint16]bool{}}}
	s.init()
	b := &scanBuilder{s: s, interval: interval, state: worldState{}, extras: map[string]*pb.Entity{}, seenCh: map[uint16]bool{}, sizedCh: map[uint16]bool{},
		meta: in.meta, tailPath: path + ".tail"}
	err := b.scan(in.r)
	if err == nil && !b.resolved {
		err = b.resolve(nil)
	}
	if err != nil {
		if b.sw != nil {
			_ = b.sw.close()
			_ = os.Remove(b.sw.path)
		}
		return nil, nil, err
	}
	s.t.DataEnd = b.dataEnd
	b.finish()
	b.sw.attachProto(IndexAttachment, IndexMediaType, b.merged)
	if err := b.sw.close(); err != nil {
		_ = os.Remove(b.sw.path)
		return nil, nil, err
	}
	return &s.t, b.sw, nil
}

// fileIndex is the file's index, of its views' indexes: the file's own
// channel ids (of the channels read as streams), the views and the chunks
// as the scan found them.
func (b *scanBuilder) fileIndex() *pb.HistoryIndex {
	s := b.s
	out := &pb.HistoryIndex{Foreign: s.t.Foreign}
	kfs := map[uint32]*pb.HistoryIndex_Keyframes{}
	cites := map[string]*pb.HistoryIndex_Citations{}
	for _, x := range b.idxs {
		out.Buckets = append(out.Buckets, x.GetBuckets()...)
		out.Events = append(out.Events, x.GetEvents()...)
		for _, k := range x.GetKeyframes() {
			if k.GetChannel() < synthStream {
				continue // the world's: the views say
			}
			ch := k.GetChannel() - synthStream
			g := kfs[ch]
			if g == nil {
				g = &pb.HistoryIndex_Keyframes{Channel: ch}
				kfs[ch] = g
				out.Keyframes = append(out.Keyframes, g)
			}
			g.Entries = append(g.Entries, k.GetEntries()...)
		}
		for _, c := range x.GetCitations() {
			g := cites[c.GetEntityId()]
			if g == nil {
				g = &pb.HistoryIndex_Citations{EntityId: c.GetEntityId()}
				cites[c.GetEntityId()] = g
				out.Citations = append(out.Citations, g)
			}
			g.Entries = append(g.Entries, c.GetEntries()...)
		}
		out.RoutingChannels = append(out.RoutingChannels, x.GetRoutingChannels()...)
		out.Internal = out.Internal || x.GetInternal()
	}
	slices.Sort(out.RoutingChannels)
	out.RoutingChannels = slices.Compact(out.RoutingChannels)
	for _, v := range s.t.Views {
		out.Views = append(out.Views, &pb.HistoryIndex_View{Accepted: tsOrNil(v.T), Chunk: uint64(s.t.Chunks[v.C0].Off)}) //nolint:gosec // an offset
	}
	for _, c := range s.t.Chunks {
		pc := &pb.HistoryIndex_Chunk{Offset: uint64(c.Off), Length: uint64(c.Len), Start: tsOrNil(c.Start), End: tsOrNil(c.End), FirstAccepted: tsOrNil(c.Acc0)} //nolint:gosec // offsets
		for _, ch := range c.Channels {
			pc.Channels = append(pc.Channels, uint32(ch))
		}
		out.Chunks = append(out.Chunks, pc)
	}
	return out
}

// tsOrNil is t as a timestamp, nil for 0 (unset).
func tsOrNil(t uint64) *timestamppb.Timestamp {
	if t == 0 {
		return nil
	}
	return tsOf(t)
}

// resolve learns what the file is, from the "hydris" metadata before its
// first chunk or message, and starts its tail.
func (b *scanBuilder) resolve(md map[string]string) error {
	b.resolved = true
	m, err := b.meta(md)
	if err != nil {
		return err
	}
	s := b.s
	s.t.Recording, s.t.Node, s.t.Foreign, b.label = m.rec, m.node, m.foreign, m.label
	for _, c := range s.t.Channels {
		b.worldChannel(c.ID)
	}
	b.sw, err = newTailWriter(b.tailPath)
	return err
}

// countReader counts what is read through it.
type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (b *scanBuilder) scan(r io.Reader) error {
	cr := &countReader{r: bufio.NewReaderSize(r, 4<<20)}
	s := b.s
	var attErr error
	lex, err := mcap.NewLexer(cr, &mcap.LexerOptions{
		EmitChunks: true, MaxRecordSize: maxRecordBytes, MaxDecompressedChunkSize: maxChunkBytes,
		AttachmentCallback: func(ar *mcap.AttachmentReader) error {
			// the record started at the header, before the fields read
			pre := int64(9 + 8 + 8 + 4 + len(ar.Name) + 4 + len(ar.MediaType) + 8)
			off := cr.n - pre
			s.t.Atts = append(s.t.Atts, dataAtt{name: ar.Name, mediaType: ar.MediaType, logT: ar.LogTime, createT: ar.CreateTime,
				off: off, len: pre + int64(ar.DataSize) + 4, size: int64(ar.DataSize)}) //nolint:gosec // a size
			return attErr
		},
	})
	if err != nil {
		return fmt.Errorf("history: not an mcap file: %w", err)
	}
	defer lex.Close()
	var md map[string]string // the "hydris" metadata, until resolved
	resolve := func() error {
		if b.resolved {
			return nil
		}
		return b.resolve(md)
	}
	// messages outside chunks, kept (copied) until their run is complete
	var run []mcap.Message
	runStart, runEnd := int64(-1), int64(0)
	flush := func() {
		if runStart >= 0 {
			b.chunk(storedChunk{Off: runStart, Len: runEnd - runStart}, run)
		}
		run, runStart = nil, -1
	}
	for {
		tok, data, err := lex.Next(b.rec)
		if err != nil {
			// the end, or a file cut short: what was whole is read
			if errors.Is(err, io.EOF) {
				b.dataEnd = cr.n
			}
			break
		}
		if cap(data) > cap(b.rec) {
			b.rec = data[:0]
		}
		end := cr.n
		start := end - 9 - int64(len(data))
		b.dataEnd = end
		switch tok {
		case mcap.TokenMetadata:
			if !b.resolved && md == nil {
				if m, perr := mcap.ParseMetadata(data); perr == nil && m.Name == metaFile {
					md = m.Metadata
				}
			}
		case mcap.TokenSchema, mcap.TokenChannel:
			b.declare(tok, data)
			if runStart >= 0 {
				runEnd = end
			}
		case mcap.TokenMessage:
			if err := resolve(); err != nil {
				return err
			}
			m, perr := mcap.ParseMessage(data)
			if perr != nil {
				continue
			}
			m.Data = bytes.Clone(m.Data) // data is the next record's buffer
			if runStart < 0 {
				runStart = start
			}
			run, runEnd = append(run, *m), end
			if runEnd-runStart >= storedRunLimit {
				flush()
			}
		case mcap.TokenChunk:
			if err := resolve(); err != nil {
				return err
			}
			flush()
			b.msgs = b.msgs[:0]
			if recs, cerr := chunkRecords(data, &b.recs, true); cerr == nil {
				b.msgs = chunkMessages(recs, b.msgs, func(op byte, body []byte) {
					if op == opSchema {
						b.declare(mcap.TokenSchema, body)
					} else {
						b.declare(mcap.TokenChannel, body)
					}
				})
			}
			b.chunk(storedChunk{Off: start, Len: end - start}, b.msgs)
		case mcap.TokenDataEnd, mcap.TokenFooter:
			flush()
			b.dataEnd = start
			return resolve()
		default:
			flush()
		}
	}
	flush()
	return resolve()
}

func (b *scanBuilder) startIdxs() {
	if b.idxs == nil {
		b.idxs = []*pb.HistoryIndex{{}}
	}
}

// declare takes a schema or channel of the file.
func (b *scanBuilder) declare(tok mcap.TokenType, data []byte) {
	s := b.s
	switch tok {
	case mcap.TokenSchema:
		sc, err := mcap.ParseSchema(data)
		if err != nil || s.schemas[sc.ID] != nil {
			return
		}
		s.schemas[sc.ID] = sc
		s.t.Schemas = append(s.t.Schemas, storedSchema{ID: sc.ID, Name: sc.Name, Encoding: sc.Encoding, Data: sc.Data})
	case mcap.TokenChannel:
		c, err := mcap.ParseChannel(data)
		if err != nil || s.channels[c.ID] != nil {
			return
		}
		s.channels[c.ID] = c
		s.t.Channels = append(s.t.Channels, storedChannel{ID: c.ID, Schema: c.SchemaID, Topic: c.Topic, Encoding: c.MessageEncoding, Meta: c.Metadata})
		if b.resolved {
			b.worldChannel(c.ID)
		}
	}
}

// worldChannel notes whether a channel of the file is its world as ours
// writes it: a file of ours only, so known once the file is.
func (b *scanBuilder) worldChannel(id uint16) {
	s := b.s
	c := s.channels[id]
	if c == nil {
		return
	}
	if sc := s.schemas[c.SchemaID]; !s.t.Foreign && sc != nil && sc.Name == schemaBatch {
		s.t.World[c.ID] = true
	}
}

// channelEntity notes the entity of a channel of a foreign file, the
// first time one of its messages is read.
func (b *scanBuilder) channelEntity(cv *storedConv, m *mcap.Message) {
	if !b.s.t.Foreign || cv.out == nil || b.seenCh[cv.ch.ID] {
		return
	}
	l := cv.land
	switch l.Kind {
	case LandWorld, LandLogs, LandSpans, LandMetrics, LandDerived:
		return
	}
	b.seenCh[cv.ch.ID] = true
	e := b.extras[l.Entity]
	if e == nil {
		e = &pb.Entity{Id: l.Entity}
		b.extras[l.Entity] = e
	}
	if l.Foreign {
		e.Label = proto.String(cv.ch.Topic)
		e.Device = &pb.DeviceComponent{Parent: proto.String(b.s.t.Recording)}
	}
	switch l.Kind {
	case LandRaw:
		meta := map[string]string{}
		for k, v := range cv.ch.Metadata {
			if k != "entity" && k != "component" {
				meta[k] = v
			}
		}
		e.McapChannel = &pb.McapChannelComponent{Topic: cv.ch.Topic, MessageEncoding: cv.ch.MessageEncoding,
			SchemaName: cv.schema.Name, SchemaEncoding: cv.schema.Encoding, Schema: cv.schema.Data, Metadata: meta}
	case LandVideo, LandAudio:
		if fx, ok := decodeFoxglove(cv.schema.Name, m.Data); ok {
			if fx.video != nil {
				e.Video = &pb.VideoComponent{Codec: webcodecs.Codec(fx.codec, fx.video.GetBody())}
			}
			if fx.audio != nil {
				e.Audio = fx.audio
			}
		}
	}
}

// videoSize gives the VideoComponent of a foreign video channel's entity
// the display size and codec string its first keyframe with an SPS says. The channel's
// messages are looked at only until one does; a later change of size is
// not followed.
func (b *scanBuilder) videoSize(cv *storedConv, m *mcap.Message) {
	if !b.s.t.Foreign || cv.out == nil || cv.land.Kind != LandVideo || b.sizedCh[cv.ch.ID] {
		return
	}
	v := b.extras[cv.land.Entity].GetVideo()
	if v == nil {
		return
	}
	fx, ok := decodeFoxglove(cv.schema.Name, m.Data)
	if !ok || !fx.video.GetKeyframe() {
		return
	}
	if w, h := videoSize(fx.codec, fx.video.GetBody()); w > 0 && h > 0 {
		b.sizedCh[cv.ch.ID] = true
		v.Width, v.Height = proto.Uint32(uint32(w)), proto.Uint32(uint32(h)) //nolint:gosec // an SPS size
		v.Codec = webcodecs.Codec(fx.codec, fx.video.GetBody())
	}
}

// chunk reads one chunk of the file.
func (b *scanBuilder) chunk(c storedChunk, msgs []mcap.Message) {
	s := b.s
	var out []emitted
	base := func(id string) *pb.Entity { return b.extras[id] }
	for i := range msgs {
		m := &msgs[i]
		cv := s.conv(m.ChannelID)
		if cv == nil || cv.out == nil {
			continue
		}
		b.channelEntity(cv, m)
		b.videoSize(cv, m)
		// a sample is indexed by when it is and whether a read may start
		// at it: not converted, its data not copied
		if fresh, acc, kf, ok, isSample := s.sampleOf(cv, m); isSample {
			if ok {
				out = append(out, emitted{ci: cv.out, fresh: fresh, acc: acc, sample: true, keyframe: kf})
			}
			continue
		}
		s.convert(cv, m, base, func(ci *chanInfo, fresh, acc uint64, data []byte) bool {
			// the chunk's buffer is the next chunk's: what is kept of
			// it (the state) is copied
			out = append(out, emitted{ci: ci, fresh: fresh, acc: acc, data: bytes.Clone(data)})
			return true
		})
	}
	c.Channels = make([]uint16, 0, 4)
	for i := range msgs {
		if ch := msgs[i].ChannelID; !slices.Contains(c.Channels, ch) {
			c.Channels = append(c.Channels, ch)
		}
	}
	slices.Sort(c.Channels)
	i := len(s.t.Chunks)
	if len(out) > 0 {
		c.Acc0 = out[0].acc
		if n := len(s.t.Views); n == 0 || c.Acc0 >= s.t.Views[n-1].T+b.interval {
			// just before its first message: what is accepted at the
			// keyframe's time is in it
			t := c.Acc0 - min(c.Acc0, 1)
			if n > 0 {
				t = max(t, s.t.Views[n-1].T+1)
			}
			b.view(i, t)
		}
	}
	k := len(s.t.Views) - 1
	for _, e := range out {
		if c.Start == 0 || e.fresh < c.Start {
			c.Start = e.fresh
		}
		c.End = max(c.End, e.fresh)
		if b.first == 0 || e.fresh < b.first {
			b.first = e.fresh
		}
		b.last = max(b.last, e.fresh)
		v := &s.t.Views[k]
		if v.Fresh[0] == 0 || e.fresh < v.Fresh[0] {
			v.Fresh[0] = e.fresh
		}
		v.Fresh[1], v.AccLast = max(v.Fresh[1], e.fresh), max(v.AccLast, e.acc)
		msg := message{channel: e.ci.id, logT: e.fresh, pubT: e.acc, data: e.data, chunk: uint64(c.Off)} //nolint:gosec // an offset
		if e.sample {
			b.x.sample(e.ci, msg, e.keyframe)
		} else {
			b.x.add(e.ci, msg)
		}
		switch {
		case e.ci.topic == TopicWorld && isKeyframeBatch(e.data):
			b.state.applyKeyframe(e.data, e.acc)
		case e.ci.topic == TopicWorld:
			b.state.applyRow(e.data, e.fresh, e.acc)
			s.t.Messages++
		case isRawTopic(e.ci.topic):
			s.t.Frames++
		default:
			s.t.Messages++
		}
	}
	s.t.Chunks = append(s.t.Chunks, c)
}

// view starts a view at chunk i, its keyframe the state at t.
func (b *scanBuilder) view(i int, t uint64) {
	s := b.s
	n := len(s.t.Views)
	if n > 0 {
		s.t.Views[n-1].C1 = i
		b.idxs[n-1] = b.x.index()
	} else {
		i = 0 // the chunks before the first message too
	}
	b.startIdxs()
	if n > 0 {
		b.idxs = append(b.idxs, &pb.HistoryIndex{})
	}
	s.t.Views = append(s.t.Views, storedViewInfo{T: t, C0: i})
	b.state.prune(t)
	kf := b.state.keyframe(nil)
	b.sw.attach(storedKeyframeAtt+strconv.Itoa(n), batchMediaType, kf)
	b.x = newIndexer()
	b.x.add(s.synth[synthWorld], message{logT: t, pubT: t, data: kf})
}

// finish completes the last view and writes the indexes and the entities
// of the file's channels.
func (b *scanBuilder) finish() {
	s := b.s
	n := len(s.t.Views)
	if n == 0 {
		return
	}
	s.t.Views[n-1].C1 = len(s.t.Chunks)
	b.idxs[n-1] = b.x.index()
	if s.t.Foreign {
		e := &pb.Entity{Id: s.t.Recording, Label: proto.String(b.label), Lifetime: &pb.Lifetime{From: tsOf(b.first), Fresh: tsOf(max(b.first, b.last))}}
		if s.t.Node != "" {
			e.Controller = &pb.Controller{Node: proto.String(s.t.Node)}
		}
		b.extras[e.Id] = e
	}
	// the routing channels of what the keyframes add
	for _, e := range b.extras {
		chans, internal := routingOf(e)
		b.idxs[0].RoutingChannels = append(b.idxs[0].RoutingChannels, chans...)
		b.idxs[0].Internal = b.idxs[0].Internal || internal
	}
	slices.Sort(b.idxs[0].RoutingChannels)
	b.idxs[0].RoutingChannels = slices.Compact(b.idxs[0].RoutingChannels)
	b.merged = b.fileIndex()
	if len(b.extras) > 0 {
		batch := &pb.EntityChangeBatch{Keyframe: true}
		for _, id := range sortedKeys2(b.extras) {
			batch.Events = append(batch.Events, &pb.EntityChangeEvent{Entity: b.extras[id], T: pb.EntityChange_EntityChangeUpdated})
		}
		b.sw.attachProto(storedEntitiesAtt, batchMediaType, batch)
	}
}
