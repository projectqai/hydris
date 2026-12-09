package history

// # Stored imports
//
// An imported MCAP file is kept as it came, with what says how to read it:
// its chunks (any compression, or runs of records outside chunks) with the
// fresh times they hold, and views of it. A view is a stretch of the file
// read like one of our own files: it starts with a keyframe of the world
// (the file's own, or one in its tail) and holds the messages after it, up
// to the next view. The reader opens each view as a file of
// its own, of the recording's run (see storedView, fileIndex.stored).
//
// The file's channels are mapped to ours when read (landing.go): a world
// channel's changes onto hydris/world, a stream's samples onto
// hydris/stream/<entity>/<component>, telemetry onto otel/*, anything else
// kept raw as mcap_message samples. The entities of a foreign file's
// channels (and the recording's own) are in every keyframe.
//
// A file of ours (an export: its world on world.EntityChangeBatch channels,
// with an index naming the world's keyframes) is read through its own
// index; nothing of it is decoded to import it, nothing is added to it.
// Any other file is scanned once, as it arrives, and its data section kept
// with a tail written after it (tail.go): its table, its views' indexes and
// a keyframe every keyframe interval of the file's time.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// storedChunk is a stretch of a stored file a lexer reads on its own: a
// chunk record, or a run of records outside chunks
// (HistoryStoredFile.Chunk).
type storedChunk struct {
	Off int64
	Len int64
	// Start, End: the fresh times of what it holds, as read (0: none)
	Start uint64
	End   uint64
	// Acc0: the accepted time of its first message, 0 when not known
	Acc0 uint64
	// Channels: the file's channels of the messages it holds, ascending;
	// empty when not known (a file of ours without message indexes)
	Channels []uint16
}

// storedViewInfo is a view of a stored file (HistoryIndex.View): a seek
// point, read as if it were one of the recorder's files. It is its keyframe
// and the messages after it: from chunk C0 (from the file's world keyframe
// of log time K0 when K0 is set) up to chunk C1 (exclusive; up to the next
// view's keyframe of log time K1 in it when K1 is set).
type storedViewInfo struct {
	T       uint64 // its keyframe holds what was accepted up to this time
	C0      int
	K0      uint64
	C1      int
	K1      uint64
	Fresh   [2]uint64
	AccLast uint64
	// InFile: its keyframe is the file's own world keyframe of log time
	// KT, in chunk KC
	InFile bool
	KC     int
	KT     uint64
}

type storedSchema struct {
	ID       uint16
	Name     string
	Encoding string
	Data     []byte
}

type storedChannel struct {
	ID       uint16
	Schema   uint16
	Topic    string
	Encoding string
	Meta     map[string]string
}

// storedTable is what a stored file's index and summary say of it
// (tableFromIndex), or a scan of it found.
type storedTable struct {
	Recording string
	Node      string
	Foreign   bool
	DataEnd   int64 // where the file's data section, as it came, ends
	Chunks    []storedChunk
	Views     []storedViewInfo
	Schemas   []storedSchema
	Channels  []storedChannel
	Messages  uint64
	Frames    uint64
	World     map[uint16]bool // the file's world channels of ours
	// Atts: the attachments of its data section, as a scan found them
	Atts []dataAtt
	// of a scanned file's tail, from its attachment index
	Keyframes map[int]int64 // view → attachment offset
	Entities  int64         // attachment offset, 0 none
}

// Selection of a stored import, applied when it is read.
type storedSelection struct {
	Skip     map[string]bool `json:"skip,omitempty"`
	Channels map[string]bool `json:"channels,omitempty"`
	// AllChannels: Channels is nil (every one)
	AllChannels bool `json:"all_channels"`
	Internal    bool `json:"internal"`
	// Imported is when it was imported (unix ns): imports over budget go
	// in that order, the earliest first. 0: from before it was kept
	Imported int64 `json:"imported,omitempty"`
}

func (s storedSelection) selection() selection {
	sel := selection{channels: s.Channels, internal: s.Internal}
	if s.AllChannels {
		sel.channels = nil
	}
	return sel
}

// filters says whether it leaves anything out of the routed entities.
func (s storedSelection) filters() bool { return !s.AllChannels || !s.Internal }

// storedChunksRead counts the chunks of stored files read (tests).
var storedChunksRead atomic.Int64

// Synthetic channel ids of a stored file's views: what its channels are
// read as.
const (
	synthWorld   = 1
	synthLogs    = 2
	synthTraces  = 3
	synthMetrics = 4
	synthStream  = 16 // + the file's channel id
)

// storedFile is a stored import, opened.
type storedFile struct {
	path     string
	size     int64 // of the file, as opened
	t        storedTable
	sel      storedSelection
	byOff    map[int64]int
	schemas  map[uint16]*mcap.Schema
	channels map[uint16]*mcap.Channel

	mu       sync.Mutex
	convs    map[uint16]*storedConv
	synth    map[uint16]*chanInfo
	byTopic  map[string]*chanInfo
	extras   map[string]*pb.Entity // entities of the file's channels and its recording
	extrasOK bool
	views    []*fileIndex
	kfs      map[int][]byte
	kfEnts   map[int]map[string]*pb.Entity
	indexes  map[int]*pb.HistoryIndex
}

// storedName is the name of a run's stored file.
func storedName(run string) string {
	if run != "" {
		return "stored~" + run + ".mcap"
	}
	return "stored.mcap"
}

// isStoredName says whether name is a stored file.
func isStoredName(name string) (run string, ok bool) {
	s, ok := strings.CutSuffix(name, ".mcap")
	if !ok {
		return "", false
	}
	if s == "stored" {
		return "", true
	}
	run, ok = strings.CutPrefix(s, "stored~")
	return run, ok && run != ""
}

// openStored opens a stored file of recording rec (recorded by node)
// through its index. errNeedsIndex: it has none that does (one from before,
// or one cut short by a crash before it was written out: imports are not
// synced); it is not read.
func openStored(path, rec, node string, sel storedSelection) (*storedFile, error) {
	s := &storedFile{path: path, sel: sel}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	s.size = st.Size()
	t, idxs, err := tableFromIndex(path, rec, node)
	if err != nil {
		return nil, err
	}
	s.t = *t
	s.init()
	for k, idx := range idxs {
		s.indexes[k] = idx
	}
	return s, nil
}

func (s *storedFile) init() {
	s.byOff = map[int64]int{}
	for i, c := range s.t.Chunks {
		s.byOff[c.Off] = i
	}
	s.schemas, s.channels = map[uint16]*mcap.Schema{}, map[uint16]*mcap.Channel{}
	for _, sc := range s.t.Schemas {
		s.schemas[sc.ID] = &mcap.Schema{ID: sc.ID, Name: sc.Name, Encoding: sc.Encoding, Data: sc.Data}
	}
	for _, c := range s.t.Channels {
		s.channels[c.ID] = &mcap.Channel{ID: c.ID, SchemaID: c.Schema, Topic: c.Topic, MessageEncoding: c.Encoding, Metadata: c.Meta}
	}
	s.convs, s.synth, s.byTopic = map[uint16]*storedConv{}, map[uint16]*chanInfo{}, map[string]*chanInfo{}
	s.views = make([]*fileIndex, len(s.t.Views))
	s.kfs, s.kfEnts, s.indexes = map[int][]byte{}, map[int]map[string]*pb.Entity{}, map[int]*pb.HistoryIndex{}
	for _, ci := range []*chanInfo{
		{id: synthWorld, topic: TopicWorld, schema: batchSchema},
		{id: synthLogs, topic: TopicLogs, schema: logsSchema},
		{id: synthTraces, topic: TopicTraces, schema: tracesSchema},
		{id: synthMetrics, topic: TopicMetrics, schema: metricsSchema},
	} {
		s.synth[ci.id], s.byTopic[ci.topic] = ci, ci
	}
	for _, c := range s.t.Channels {
		_ = s.conv(c.ID)
	}
}

// bytes is what the stored file takes on disk.
func (s *storedFile) bytes() int64 { return s.size }

// segFiles are the views as files of a run.
func (s *storedFile) segFiles() []*segFile {
	var out []*segFile
	for k, v := range s.t.Views {
		f := &segFile{path: fmt.Sprintf("%s#%d", s.path, k), start: v.T, view: &storedView{s: s, k: k}}
		if k == 0 {
			f.size.Store(s.bytes())
		}
		f.fresh, f.known = v.Fresh, true
		out = append(out, f)
	}
	return out
}

// storedView is a view of a stored file, as a file of its run.
type storedView struct {
	s *storedFile
	k int
}

// storedConv is how a channel of a stored file is read.
type storedConv struct {
	land   Landing
	schema *mcap.Schema
	ch     *mcap.Channel
	out    *chanInfo // what it is read as; nil: left out
}

// conv is how channel id is read, made once. Called with or without s.mu.
func (s *storedFile) conv(id uint16) *storedConv {
	if c := s.convs[id]; c != nil {
		return c
	}
	ch := s.channels[id]
	if ch == nil {
		return nil
	}
	sc := s.schemas[ch.SchemaID]
	if sc == nil {
		sc = &mcap.Schema{}
	}
	c := &storedConv{ch: ch, schema: sc, land: LandingOf(ch.Topic, sc.Name, ch.MessageEncoding, ch.Metadata, s.t.Recording)}
	s.convs[id] = c
	if s.sel.Skip[ch.Topic] || c.land.Err != nil {
		return c
	}
	stream := func(component string) {
		topic := RawTopic(c.land.Entity, component)
		ci := s.byTopic[topic]
		if ci == nil {
			ci = &chanInfo{id: synthStream + id, topic: topic, schema: rawSchema, meta: map[string]string{"entity": c.land.Entity, "component": component}}
			s.synth[ci.id], s.byTopic[topic] = ci, ci
		}
		c.out = ci
	}
	switch c.land.Kind {
	case LandWorld, LandGeo:
		c.out = s.synth[synthWorld]
	case LandLogs:
		c.out = s.synth[synthLogs]
	case LandSpans:
		c.out = s.synth[synthTraces]
	case LandMetrics:
		c.out = s.synth[synthMetrics]
	case LandStream:
		stream(c.land.Component)
	case LandVideo:
		stream(ComponentName(int32(pb.EntityComponent_EntityComponentVideoFrame)))
	case LandImage:
		stream(ComponentName(int32(pb.EntityComponent_EntityComponentImage)))
	case LandAudio:
		stream(ComponentName(int32(pb.EntityComponent_EntityComponentAudioFrame)))
	case LandRaw:
		stream(ComponentName(int32(pb.EntityComponent_EntityComponentMcapMessage)))
	}
	return c
}

// emitFunc takes a message as read: on ci, at fresh and accepted.
type emitFunc func(ci *chanInfo, fresh, acc uint64, data []byte) bool

// convert reads one message of the file as ours. base is the entity of a
// foreign channel as its keyframes have it (nil: none).
func (s *storedFile) convert(c *storedConv, m *mcap.Message, base func(id string) *pb.Entity, emit emitFunc) bool {
	if c == nil || c.out == nil {
		return true
	}
	pub := m.PublishTime
	if pub == 0 {
		pub = m.LogTime
	}
	l := c.land
	switch l.Kind {
	case LandLogs, LandSpans, LandMetrics:
		return emit(c.out, m.LogTime, pub, m.Data)
	case LandWorld:
		if !s.t.Foreign && c.schema.Name == schemaBatch {
			return emit(c.out, m.LogTime, pub, m.Data) // as recorded
		}
		return s.convertWorld(c, m, pub, emit)
	case LandStream:
		return emit(c.out, m.LogTime, pub, m.Data)
	}
	raw := func() bool {
		e := &pb.Entity{Id: l.Entity, Lifetime: &pb.Lifetime{Fresh: tsOf(pub)}, McapMessage: &pb.McapMessageComponent{Data: m.Data}}
		data, err := SampleEvent(e, time.Unix(0, int64(pub))) //nolint:gosec // fits until 2262
		if err != nil {
			return true
		}
		return emit(c.out, pub, pub, data)
	}
	if l.Kind == LandRaw {
		return raw()
	}
	fx, ok := decodeFoxglove(c.schema.Name, m.Data)
	if !ok {
		return true
	}
	fresh := fx.t
	if fresh == 0 {
		fresh = pub
	}
	e := &pb.Entity{Id: l.Entity, Lifetime: &pb.Lifetime{Fresh: tsOf(fresh)}}
	switch {
	case fx.geo != nil:
		// reconciled: the entity changes at the fix's time
		if b := base(l.Entity); b != nil {
			e = proto.Clone(b).(*pb.Entity)
			e.Lifetime = &pb.Lifetime{Fresh: tsOf(fresh)}
		}
		e.Geo = fx.geo
		data, err := encodeRow(e, pb.EntityChange_EntityChangeUpdated, pub)
		if err != nil {
			return true
		}
		return emit(c.out, fresh, pub, data)
	case fx.video != nil:
		e.VideoFrame = fx.video
	case fx.image != nil:
		e.Image = fx.image
	case fx.wave != nil:
		e.AudioFrame = fx.wave
	default:
		return true
	}
	data, err := SampleEvent(e, time.Unix(0, int64(pub))) //nolint:gosec // fits until 2262
	if err != nil {
		return true
	}
	return emit(c.out, fresh, pub, data)
}

// sampleOf is what an index needs of a message that convert makes a
// sample of, without making it: its fresh and accepted times, and whether
// a read may start at it (isKeyframe of the sample). isSample false: convert
// makes no sample of it; ok false: convert drops it.
func (s *storedFile) sampleOf(c *storedConv, m *mcap.Message) (fresh, acc uint64, keyframe, ok, isSample bool) {
	pub := m.PublishTime
	if pub == 0 {
		pub = m.LogTime
	}
	switch c.land.Kind {
	case LandStream:
		switch c.land.Component {
		case ComponentName(int32(pb.EntityComponent_EntityComponentVideoFrame)), ComponentName(int32(pb.EntityComponent_EntityComponentImage)):
			// as written: whether it is a keyframe is in it
			var ev pb.EntityChangeEvent
			keyframe = proto.Unmarshal(m.Data, &ev) == nil && isKeyframe(ev.GetEntity())
		}
		return m.LogTime, pub, keyframe, true, true
	case LandRaw:
		return pub, pub, false, true, true
	case LandVideo, LandImage, LandAudio:
		fx, ok := decodeFoxglove(c.schema.Name, m.Data)
		if !ok {
			return 0, 0, false, false, true
		}
		fresh = fx.t
		if fresh == 0 {
			fresh = pub
		}
		switch {
		case fx.video != nil:
			return fresh, pub, fx.video.GetKeyframe(), true, true
		case fx.image != nil:
			return fresh, pub, true, true, true
		case fx.wave != nil:
			return fresh, pub, false, true, true
		}
		return 0, 0, false, false, true
	}
	return 0, 0, false, false, false
}

// convertWorld reads a world message of a foreign file: a batch (a
// keyframe, or changes), an event, or a bare entity; a row per change.
func (s *storedFile) convertWorld(c *storedConv, m *mcap.Message, pub uint64, emit emitFunc) bool {
	var events []*pb.EntityChangeEvent
	keyframe := false
	switch c.schema.Name {
	case schemaBatch:
		var b pb.EntityChangeBatch
		if proto.Unmarshal(m.Data, &b) != nil {
			return true
		}
		events, keyframe = b.Events, b.GetKeyframe()
	case schemaEvent:
		var ev pb.EntityChangeEvent
		if proto.Unmarshal(m.Data, &ev) != nil {
			return true
		}
		events = []*pb.EntityChangeEvent{&ev}
	case schemaEntity:
		var e pb.Entity
		if proto.Unmarshal(m.Data, &e) != nil {
			return true
		}
		events = []*pb.EntityChangeEvent{{Entity: &e, T: pb.EntityChange_EntityChangeUpdated}}
	}
	accOf := func(ev *pb.EntityChangeEvent) uint64 {
		if ev.GetNow().IsValid() {
			if t := ns(ev.GetNow().AsTime()); t > 0 {
				return t
			}
		}
		return pub
	}
	if keyframe {
		t := pub
		if len(events) > 0 {
			t = accOf(events[0])
		}
		for _, ev := range events {
			fillRecording(ev.GetEntity(), s.t.Recording)
		}
		b, err := proto.Marshal(&pb.EntityChangeBatch{Events: events, Keyframe: true})
		if err != nil {
			return true
		}
		return emit(c.out, t, t, b)
	}
	for _, ev := range events {
		e := ev.GetEntity()
		if e == nil || e.GetId() == "" {
			continue
		}
		if ev.T != pb.EntityChange_EntityChangeUpdated && ev.T != pb.EntityChange_EntityChangeExpired {
			continue
		}
		fillRecording(e, s.t.Recording)
		acc := accOf(ev)
		// a change's fresh: its entity's, else its now, else the log time
		fresh := nsOf(e.GetLifetime().GetFresh())
		if fresh == 0 && ev.GetNow().IsValid() {
			fresh = ns(ev.GetNow().AsTime())
		}
		if fresh == 0 {
			fresh = m.LogTime
		}
		if ev.T != pb.EntityChange_EntityChangeUpdated {
			fresh = acc
		}
		data, err := encodeRow(e, ev.T, acc)
		if err != nil {
			continue
		}
		if !emit(c.out, fresh, acc, data) {
			return false
		}
	}
	return true
}

// lexChunk calls f with the messages of a chunk of the stored file (a
// chunk record, or a run of records outside chunks), in the order stored,
// until it returns false. Schemas and channels in it are known from the
// table. The messages' data is f's to keep: the chunk is read into
// buffers of its own.
func lexChunk(file io.ReaderAt, c storedChunk, f func(m *mcap.Message) bool) error {
	storedChunksRead.Add(1)
	if c.Len <= 0 || c.Len > maxRecordBytes+recordHeader {
		return fmt.Errorf("history: chunk of %d bytes", c.Len)
	}
	raw := make([]byte, c.Len)
	n, err := file.ReadAt(raw, c.Off)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	raw = raw[:n] // a file cut short: what is whole of it
	var msgs []mcap.Message
	var cerr error
	records(raw, func(op byte, body []byte, _ int) bool {
		switch op {
		case opChunk:
			var buf []byte
			recs, err := chunkRecords(body, &buf, false)
			if err != nil {
				cerr = err
				return false
			}
			msgs = chunkMessages(recs, msgs, nil)
		case opMessage:
			if m, err := parseMessage(body); err == nil {
				msgs = append(msgs, mcap.Message{ChannelID: m.channel, LogTime: m.logT, PublishTime: m.pubT, Data: m.data})
			}
		}
		return true
	})
	if cerr != nil {
		return cerr
	}
	for i := range msgs {
		if !f(&msgs[i]) {
			return nil
		}
	}
	return nil
}

// loadExtras reads the entities of the file's channels, once.
func (s *storedFile) loadExtras() map[string]*pb.Entity {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.extrasOK {
		return s.extras
	}
	s.extrasOK = true
	s.extras = map[string]*pb.Entity{}
	if s.t.Entities == 0 {
		return s.extras
	}
	data, err := readAttachmentAt(s.path, s.t.Entities)
	if err != nil {
		return s.extras
	}
	var b pb.EntityChangeBatch
	if proto.Unmarshal(data, &b) == nil {
		for _, ev := range b.Events {
			if e := ev.GetEntity(); e != nil {
				s.extras[e.GetId()] = e
			}
		}
	}
	return s.extras
}

// rawKeyframe is view k's keyframe as the file has it: the file's own or
// the one in its tail, with the entities of the file's channels; decoded.
func (s *storedFile) rawKeyframe(k int) (*pb.EntityChangeBatch, error) {
	v := s.t.Views[k]
	var data []byte
	switch {
	case v.InFile:
		file, err := os.Open(s.path)
		if err != nil {
			return nil, err
		}
		err = lexChunk(file, s.t.Chunks[v.KC], func(m *mcap.Message) bool {
			if s.t.World[m.ChannelID] && m.LogTime == v.KT && isKeyframeBatch(m.Data) {
				data = m.Data
				return false
			}
			return true
		})
		_ = file.Close()
		if err != nil {
			return nil, err
		}
	case s.t.Keyframes[k] > 0:
		var err error
		if data, err = readAttachmentAt(s.path, s.t.Keyframes[k]); err != nil {
			return nil, err
		}
	}
	b := &pb.EntityChangeBatch{}
	if err := proto.Unmarshal(data, b); err != nil {
		return nil, err
	}
	b.Keyframe = true
	have := map[string]bool{}
	for _, ev := range b.Events {
		have[ev.GetEntity().GetId()] = true
	}
	extras := s.loadExtras()
	for _, id := range sortedKeys2(extras) {
		if !have[id] {
			b.Events = append(b.Events, &pb.EntityChangeEvent{Entity: extras[id], T: pb.EntityChange_EntityChangeUpdated, Now: tsOf(v.T)})
		}
	}
	return b, nil
}

// keyframe is view k's keyframe, as selected, encoded.
func (s *storedFile) keyframe(k int) ([]byte, error) {
	s.mu.Lock()
	if kf, ok := s.kfs[k]; ok {
		s.mu.Unlock()
		return kf, nil
	}
	s.mu.Unlock()
	b, err := s.rawKeyframe(k)
	if err != nil {
		return nil, err
	}
	ents := map[string]*pb.Entity{}
	for _, ev := range b.Events {
		ents[ev.GetEntity().GetId()] = ev.GetEntity()
	}
	if s.sel.filters() {
		sel := s.sel.selection()
		b.Events = slices.DeleteFunc(b.Events, func(ev *pb.EntityChangeEvent) bool { return !sel.keeps(ev.GetEntity()) })
	}
	data, err := proto.Marshal(b)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.kfs[k], s.kfEnts[k] = data, ents
	s.mu.Unlock()
	return data, nil
}

// kfEntities are the entities of view k's keyframe as the file has it, by
// id: what a selection is checked against for samples.
func (s *storedFile) kfEntities(k int) map[string]*pb.Entity {
	if _, err := s.keyframe(k); err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kfEnts[k]
}

// index is view k's own index.
func (s *storedFile) index(k int) *pb.HistoryIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if idx := s.indexes[k]; idx != nil {
		return idx
	}
	idx := &pb.HistoryIndex{}
	s.indexes[k] = idx
	return idx
}

// fileIndex is view k as a file's index: its chunks, and the channels of
// ours the file is read as.
func (s *storedFile) fileIndex(k int) *fileIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ix := s.views[k]; ix != nil {
		return ix
	}
	v := s.t.Views[k]
	ix := newFileIndex(s.path)
	ix.sealed, ix.stored = true, &storedView{s: s, k: k}
	ix.channels, ix.byTopic = s.synth, s.byTopic
	ix.first, ix.last, ix.lastPub = v.Fresh[0], v.Fresh[1], v.AccLast
	ix.size = s.size
	ix.pubOnce.Do(func() {})
	for i := v.C0; i < len(s.t.Chunks) && (i < v.C1 || (i == v.C1 && v.K1 != 0)); i++ {
		c := s.t.Chunks[i]
		ix.chunks = append(ix.chunks, &chunkInfo{off: c.Off, recordsLen: c.Len, start: c.Start, end: max(c.End, c.Start), pub0: c.Acc0, pubKnown: c.Acc0 > 0})
	}
	s.views[k] = ix
	return ix
}

// read calls f with the messages of the wanted channels (as read) of one
// chunk of the view, until f returns false.
func (sv *storedView) read(file *os.File, c *chunkInfo, want func(*chanInfo) bool, f func(*chanInfo, message) bool) error {
	s := sv.s
	i, ok := s.byOff[c.off]
	if !ok {
		return nil
	}
	v := s.t.Views[sv.k]
	started := i != v.C0 || v.K0 == 0
	stopAt := i == v.C1 && v.K1 != 0
	var extras map[string]*pb.Entity
	base := func(id string) *pb.Entity {
		if extras == nil {
			extras = s.loadExtras()
		}
		return extras[id]
	}
	sel := s.sel.selection()
	filters := s.sel.filters()
	var kfEnts map[string]*pb.Entity
	keeps := func(ci *chanInfo, data []byte) bool {
		if !filters {
			return true
		}
		if ci.topic == TopicWorld {
			if isKeyframeBatch(data) {
				return true
			}
			var b pb.EntityChangeBatch
			if proto.Unmarshal(data, &b) != nil {
				return false
			}
			for _, ev := range b.Events {
				e := ev.GetEntity()
				if ev.T != pb.EntityChange_EntityChangeUpdated {
					if kfEnts == nil {
						kfEnts = s.kfEntities(sv.k)
					}
					if old := kfEnts[e.GetId()]; old != nil {
						e = old
					}
				}
				if sel.keeps(e) {
					return true
				}
			}
			return false
		}
		id := ci.meta["entity"]
		if id == "" {
			return true // telemetry
		}
		if kfEnts == nil {
			kfEnts = s.kfEntities(sv.k)
		}
		e := kfEnts[id]
		if e == nil {
			e = &pb.Entity{Id: id}
		}
		return sel.keeps(e)
	}
	more := true
	if world := s.synth[synthWorld]; i == v.C0 && !v.InFile && (want == nil || want(world)) {
		// the view starts with its keyframe, as a file of ours does
		kf, err := s.keyframe(sv.k)
		if err != nil {
			return err
		}
		if !f(world, message{channel: world.id, logT: v.T, pubT: v.T, data: kf, chunk: uint64(c.off)}) { //nolint:gosec // an offset
			return nil
		}
	}
	if want != nil && !s.chunkWanted(i, want) {
		return nil // none of its messages is: not decompressed
	}
	err := lexChunk(file, s.t.Chunks[i], func(m *mcap.Message) bool {
		isKF := func(k uint64) bool {
			return m.LogTime == k && s.t.World[m.ChannelID] && isKeyframeBatch(m.Data)
		}
		if !started {
			if !isKF(v.K0) {
				return true
			}
			started = true
		}
		if stopAt && isKF(v.K1) {
			return false
		}
		s.mu.Lock()
		cv := s.conv(m.ChannelID)
		s.mu.Unlock()
		if cv == nil || cv.out == nil || (want != nil && !want(cv.out)) {
			return true
		}
		return s.convert(cv, m, base, func(ci *chanInfo, fresh, acc uint64, data []byte) bool {
			if !keeps(ci, data) {
				return true
			}
			more = f(ci, message{channel: ci.id, logT: fresh, pubT: acc, data: data, chunk: uint64(c.off)}) //nolint:gosec // an offset
			return more
		})
	})
	if err != nil {
		return err
	}
	return nil
}

// chunkWanted says whether chunk i may hold a message of the channels (as
// read) want selects: by the file's channels its sidecar says it holds,
// when it says.
func (s *storedFile) chunkWanted(i int, want func(*chanInfo) bool) bool {
	chans := s.t.Chunks[i].Channels
	if len(chans) == 0 {
		return true // not known
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range chans {
		if cv := s.conv(ch); cv != nil && cv.out != nil && want(cv.out) {
			return true
		}
	}
	return false
}

// readAttachmentAt reads the data of the attachment record at off.
func readAttachmentAt(path string, off int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var hdr [9]byte
	if _, err := f.ReadAt(hdr[:], off); err != nil {
		return nil, err
	}
	if mcap.OpCode(hdr[0]) != mcap.OpAttachment {
		return nil, errors.New("history: not an attachment")
	}
	n := le.Uint64(hdr[1:])
	if n > maxRecordBytes {
		return nil, mcap.ErrRecordTooLarge
	}
	body := make([]byte, n)
	if _, err := f.ReadAt(body, off+9); err != nil {
		return nil, err
	}
	a, err := parseAttachment(body)
	if err != nil {
		return nil, err
	}
	return a.data, nil
}
