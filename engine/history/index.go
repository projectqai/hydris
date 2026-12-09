package history

// Each file's own index (world.HistoryIndex), derived from its messages as
// they are written and stored as the attachment hydris/index when the file
// is sealed. It holds nothing the messages do not: where reading a channel
// can start (world keyframes, video keyframes, every image), the changes
// citing an entity, the timeline (histogram buckets by fresh, markers, late
// arrivals), and the routing channels of the entities in the file. Without the attachment it is rebuilt by one scan
// (rebuildIndex), and equals what the writer stored.

import (
	"sort"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// lateThreshold: a change accepted this long after its fresh is a late
// arrival.
const lateThreshold = uint64(5 * time.Second)

// flags classify a change for the histogram and markers.
type flags uint8

const (
	fTrack flags = 1 << iota
	fDetection
	fAlert
	fSensor
	fExpired
)

// classify reads what the histogram and markers need from an entity.
func classify(e *pb.Entity, change pb.EntityChange) flags {
	var f flags
	if e == nil {
		return f
	}
	if e.Track != nil || e.Transponder != nil || e.Detection != nil {
		f |= fTrack
	}
	if e.Detection != nil {
		f |= fDetection
	}
	if e.GetPriority() == pb.Priority_PriorityFlash {
		f |= fAlert
	}
	if e.Sensor != nil {
		f |= fSensor
	}
	if change == pb.EntityChange_EntityChangeExpired {
		f |= fExpired
	}
	return f
}

// identityOf is an entity's affiliation: its classification's identity,
// else its symbol's standard identity (the SIDC's second character),
// else Invalid.
func identityOf(e *pb.Entity) pb.ClassificationIdentity {
	if id := e.GetClassification().GetIdentity(); id != pb.ClassificationIdentity_ClassificationIdentityInvalid { //nolint:staticcheck // the identity the map draws by
		return id
	}
	sidc := e.GetSymbol().GetMilStd2525C()
	if len(sidc) < 2 {
		return pb.ClassificationIdentity_ClassificationIdentityInvalid
	}
	switch sidc[1] {
	case 'P':
		return pb.ClassificationIdentity_ClassificationIdentityPending
	case 'U':
		return pb.ClassificationIdentity_ClassificationIdentityUnknown
	case 'F', 'A':
		return pb.ClassificationIdentity_ClassificationIdentityFriend
	case 'N':
		return pb.ClassificationIdentity_ClassificationIdentityNeutral
	case 'H', 'J':
		return pb.ClassificationIdentity_ClassificationIdentityHostile
	case 'S', 'K':
		return pb.ClassificationIdentity_ClassificationIdentitySuspect
	}
	return pb.ClassificationIdentity_ClassificationIdentityInvalid
}

// countAffiliation counts n of affiliation id into c; nothing for Invalid.
func countAffiliation(c *pb.HistoryAffiliationCounts, id pb.ClassificationIdentity, n uint32) {
	switch id {
	case pb.ClassificationIdentity_ClassificationIdentityPending:
		c.Pending += n
	case pb.ClassificationIdentity_ClassificationIdentityUnknown:
		c.Unknown += n
	case pb.ClassificationIdentity_ClassificationIdentityFriend:
		c.Friend += n
	case pb.ClassificationIdentity_ClassificationIdentityNeutral:
		c.Neutral += n
	case pb.ClassificationIdentity_ClassificationIdentityHostile:
		c.Hostile += n
	case pb.ClassificationIdentity_ClassificationIdentitySuspect:
		c.Suspect += n
	}
}

// addAffiliations adds the counts of b to a.
func addAffiliations(a, b *pb.HistoryAffiliationCounts) {
	a.Pending += b.GetPending()
	a.Unknown += b.GetUnknown()
	a.Friend += b.GetFriend()
	a.Neutral += b.GetNeutral()
	a.Hostile += b.GetHostile()
	a.Suspect += b.GetSuspect()
}

// cited are the entities a change cites: those its detection's frame and
// references, and its track's references, name.
func cited(e *pb.Entity) []string {
	var out []string
	add := func(id string) {
		for _, o := range out {
			if o == id {
				return
			}
		}
		if id != "" {
			out = append(out, id)
		}
	}
	add(e.GetDetection().GetFrame().GetEntityId())
	for _, r := range e.GetDetection().GetReferences() {
		add(r.GetEntityId())
	}
	for _, r := range e.GetTrack().GetReferences() {
		add(r.GetEntityId())
	}
	return out
}

// routingOf are the routing channels of an entity; internal: it has no
// Routing.
func routingOf(e *pb.Entity) (channels []string, internal bool) {
	if e.GetRouting() == nil {
		return nil, true
	}
	for _, c := range e.GetRouting().GetChannels() {
		channels = append(channels, c.GetName())
	}
	if len(channels) == 0 {
		channels = []string{""}
	}
	return channels, false
}

// isKeyframe: a sample a reader can start at: a video keyframe, or an
// image.
func isKeyframe(e *pb.Entity) bool {
	if v := e.GetVideoFrame(); v != nil {
		return v.GetKeyframe()
	}
	return e.GetImage() != nil
}

func tsOf(t uint64) *timestamppb.Timestamp {
	return timestamppb.New(time.Unix(0, int64(t))) //nolint:gosec // fits until 2262
}

func nsOf(t *timestamppb.Timestamp) uint64 {
	if !t.IsValid() {
		return 0
	}
	return ns(t.AsTime())
}

// affKey is an entity of an affiliation in a bucket.
type affKey struct {
	bucket uint64
	aff    pb.ClassificationIdentity
	entity string
}

// indexer derives a file's index from its messages.
type indexer struct {
	alive    map[string]flags
	buckets  map[uint64]*pb.HistoryBucket
	counted  map[affKey]bool // the entities in the buckets' affiliation
	events   []*pb.HistoryEvent
	kf       map[uint32]*pb.HistoryIndex_Keyframes
	cites    map[string]*pb.HistoryIndex_Citations
	routing  map[string]bool
	internal bool
}

func newIndexer() *indexer {
	return &indexer{alive: map[string]flags{}, buckets: map[uint64]*pb.HistoryBucket{}, counted: map[affKey]bool{},
		kf: map[uint32]*pb.HistoryIndex_Keyframes{}, cites: map[string]*pb.HistoryIndex_Citations{},
		routing: map[string]bool{}}
}

// add notes one message written to the chunk at m.chunk.
func (x *indexer) add(c *chanInfo, m message) {
	switch {
	case c.topic == TopicWorld:
		var b pb.EntityChangeBatch
		if proto.Unmarshal(m.data, &b) != nil {
			return
		}
		if b.GetKeyframe() {
			x.keyframe(c.id, m)
			// the entities alive go on from the keyframe: the same whether
			// written or rebuilt
			x.alive = map[string]flags{}
			for _, ev := range b.Events {
				x.alive[ev.GetEntity().GetId()] = classify(ev.GetEntity(), ev.T)
				x.route(ev.GetEntity())
			}
			return
		}
		for _, ev := range b.Events {
			x.change(ev.GetEntity(), ev.T, m)
		}
	case isRawTopic(c.topic):
		var ev pb.EntityChangeEvent
		if proto.Unmarshal(m.data, &ev) == nil {
			x.sample(c, m, isKeyframe(ev.GetEntity()))
		}
	}
}

// sample indexes a sample of a stream: keyframe, one a read may start
// at.
func (x *indexer) sample(c *chanInfo, m message, keyframe bool) {
	if keyframe {
		x.keyframe(c.id, m)
	}
}

func (x *indexer) keyframe(ch uint16, m message) {
	k := x.kf[uint32(ch)]
	if k == nil {
		k = &pb.HistoryIndex_Keyframes{Channel: uint32(ch)}
		x.kf[uint32(ch)] = k
	}
	k.Entries = append(k.Entries, &pb.HistoryIndexEntry{Time: tsOf(m.logT), Chunk: m.chunk})
}

func (x *indexer) route(e *pb.Entity) {
	chans, internal := routingOf(e)
	for _, c := range chans {
		x.routing[c] = true
	}
	x.internal = x.internal || internal
}

// change counts one change into the histogram (at its fresh), and its
// entity into its bucket's affiliation once, notes what
// it cites and refers to, and records a marker when it starts, ends or
// alerts an entity, or arrives late.
func (x *indexer) change(e *pb.Entity, change pb.EntityChange, m message) {
	id := e.GetId()
	fresh, acc := m.logT, m.pubT
	x.route(e)
	for _, c := range cited(e) {
		ci := x.cites[c]
		if ci == nil {
			ci = &pb.HistoryIndex_Citations{EntityId: c}
			x.cites[c] = ci
		}
		ci.Entries = append(ci.Entries, &pb.HistoryIndexEntry{Time: tsOf(m.logT), Chunk: m.chunk})
	}
	fl := classify(e, change)
	key := fresh - fresh%uint64(BucketWidth)
	bk := x.buckets[key]
	if bk == nil {
		bk = &pb.HistoryBucket{From: tsOf(key)}
		x.buckets[key] = bk
	}
	bk.Changes++
	if fl&fDetection != 0 {
		bk.Detections++
	}
	aff := identityOf(e)
	if k := (affKey{key, aff, id}); aff != pb.ClassificationIdentity_ClassificationIdentityInvalid && !x.counted[k] {
		x.counted[k] = true
		if bk.Affiliation == nil {
			bk.Affiliation = &pb.HistoryAffiliationCounts{}
		}
		countAffiliation(bk.Affiliation, aff, 1)
	}
	late := acc > fresh+lateThreshold
	if late {
		bk.Late++
	}

	prev, known := x.alive[id]
	var ev pb.HistoryEventKind
	switch {
	case fl&fExpired != 0:
		delete(x.alive, id)
		if known && prev&(fTrack|fSensor) != 0 {
			ev = pb.HistoryEventKind_HistoryEventKindTrackLost
			if prev&fSensor != 0 && prev&fTrack == 0 {
				ev = pb.HistoryEventKind_HistoryEventKindSensor
			}
		}
	default:
		x.alive[id] = fl
		switch {
		case fl&fAlert != 0 && prev&fAlert == 0:
			ev = pb.HistoryEventKind_HistoryEventKindAlert
		case !known && fl&fTrack != 0:
			ev = pb.HistoryEventKind_HistoryEventKindTrackNew
		case !known && fl&fSensor != 0:
			ev = pb.HistoryEventKind_HistoryEventKindSensor
		}
	}
	if ev != pb.HistoryEventKind_HistoryEventKindInvalid {
		x.events = append(x.events, &pb.HistoryEvent{At: tsOf(fresh), Kind: ev, EntityId: id, Label: e.GetLabel(), Identity: aff})
	}
	if late {
		// at both times: where it happened, then where it arrived
		for _, t := range []uint64{fresh, acc} {
			x.events = append(x.events, &pb.HistoryEvent{At: tsOf(t), Kind: pb.HistoryEventKind_HistoryEventKindLate, EntityId: id, Label: e.GetLabel(), Identity: aff})
		}
	}
}

// index is what the file holds so far.
func (x *indexer) index() *pb.HistoryIndex {
	idx := &pb.HistoryIndex{Internal: x.internal}
	chans := make([]uint32, 0, len(x.kf))
	for ch := range x.kf {
		chans = append(chans, ch)
	}
	sort.Slice(chans, func(i, j int) bool { return chans[i] < chans[j] })
	for _, ch := range chans {
		idx.Keyframes = append(idx.Keyframes, proto.Clone(x.kf[ch]).(*pb.HistoryIndex_Keyframes))
	}
	for _, id := range sortedKeys2(x.cites) {
		idx.Citations = append(idx.Citations, proto.Clone(x.cites[id]).(*pb.HistoryIndex_Citations))
	}
	starts := make([]uint64, 0, len(x.buckets))
	for s := range x.buckets {
		starts = append(starts, s)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	for _, s := range starts {
		idx.Buckets = append(idx.Buckets, proto.Clone(x.buckets[s]).(*pb.HistoryBucket))
	}
	for _, e := range x.events {
		idx.Events = append(idx.Events, proto.Clone(e).(*pb.HistoryEvent))
	}
	idx.RoutingChannels = sortedKeys2(x.routing)
	return idx
}

// take is the file's index; the indexer is done with.
func (x *indexer) take() *pb.HistoryIndex { return x.index() }

// rebuildIndex derives a file's index from its messages, by one scan.
func rebuildIndex(ix *fileIndex) (*pb.HistoryIndex, error) {
	x := newIndexer()
	err := ix.scan(0, ^uint64(0), nil, func(c *chanInfo, m message) bool {
		x.add(c, m)
		return true
	})
	return x.take(), err
}

// keyframeEntries are the keyframe entries of a channel of an index.
func keyframeEntries(idx *pb.HistoryIndex, ch uint16) []*pb.HistoryIndexEntry {
	for _, k := range idx.GetKeyframes() {
		if k.GetChannel() == uint32(ch) {
			return k.GetEntries()
		}
	}
	return nil
}

// citationsOf are the chunks holding the changes that cite an entity.
func citationsOf(idx *pb.HistoryIndex, entity string) map[uint64]bool {
	cs := idx.GetCitations()
	i := sort.Search(len(cs), func(i int) bool { return cs[i].GetEntityId() >= entity })
	if i == len(cs) || cs[i].GetEntityId() != entity {
		return nil
	}
	out := map[uint64]bool{}
	for _, e := range cs[i].GetEntries() {
		out[e.GetChunk()] = true
	}
	return out
}
