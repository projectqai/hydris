package history

// The world's state as a writer or reader replays it: per entity its
// version with the newest fresh (last writer wins, as the engine merges),
// and when that version was accepted. An expiry is kept as a tombstone, so
// that a late row older than it does not bring the entity back.

import (
	"sort"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// stateEntry is an entity's version in a state.
type stateEntry struct {
	raw        []byte     // the encoded Entity
	e          *pb.Entity // decoded, once asked for
	fresh, acc uint64
	gone       bool // expired
}

func (s *stateEntry) entity() *pb.Entity {
	if s.e == nil && s.raw != nil {
		var e pb.Entity
		if proto.Unmarshal(s.raw, &e) == nil {
			s.e = &e
		}
	}
	return s.e
}

// worldState is the state of a world being replayed.
type worldState map[string]*stateEntry

// apply applies one change of fresh and accepted time: the newer fresh
// wins, of equal ones the later accepted. It says whether it changed the
// state.
func (s worldState) apply(change pb.EntityChange, id string, raw []byte, fresh, acc uint64) bool {
	old := s[id]
	if old != nil && (fresh < old.fresh || (fresh == old.fresh && acc < old.acc)) {
		return false
	}
	switch change {
	case pb.EntityChange_EntityChangeUpdated:
		s[id] = &stateEntry{raw: raw, fresh: fresh, acc: acc}
	case pb.EntityChange_EntityChangeExpired, pb.EntityChange_EntityChangeUnobserved:
		if old == nil {
			return false
		}
		s[id] = &stateEntry{fresh: fresh, acc: acc, gone: true}
	default:
		return false
	}
	return true
}

// applyRow applies an encoded EntityChangeBatch row of fresh and accepted
// time; a keyframe replaces the state with its entities (each at its own
// fresh), keeping the tombstones newer than it.
func (s worldState) applyRow(data []byte, fresh, acc uint64) {
	if isKeyframeBatch(data) {
		s.applyKeyframe(data, acc)
		return
	}
	forEachChange(data, func(change pb.EntityChange, id string, entity []byte) {
		s.apply(change, id, entity, fresh, acc)
	})
}

// applyKeyframe replaces the state with a keyframe's entities, at t.
func (s worldState) applyKeyframe(data []byte, t uint64) {
	in := map[string]bool{}
	forEachChange(data, func(change pb.EntityChange, id string, entity []byte) {
		if change != pb.EntityChange_EntityChangeUpdated {
			return
		}
		in[id] = true
		f := entityFresh(entity)
		if f == 0 {
			f = t
		}
		if old := s[id]; old != nil && !old.gone && old.fresh > f {
			return // the state holds a fresher one already
		}
		s[id] = &stateEntry{raw: entity, fresh: f, acc: t}
	})
	for id, e := range s {
		if !in[id] && !e.gone && e.acc <= t {
			delete(s, id)
		}
	}
}

// upsert merges a keyframe's entities in without removing any: of several
// recordings, each keyframe holds only its own.
func (s worldState) upsert(data []byte, t uint64) {
	forEachChange(data, func(change pb.EntityChange, id string, entity []byte) {
		if change != pb.EntityChange_EntityChangeUpdated {
			return
		}
		f := entityFresh(entity)
		if f == 0 {
			f = t
		}
		s.apply(change, id, entity, f, t)
	})
}

// prune drops the tombstones, and the entities whose lifetime ended
// before t (as a read has them, lapsed): a writer that lets its entities
// lapse, without expiring them, would otherwise carry every one it ever
// wrote into every keyframe.
func (s worldState) prune(t uint64) {
	for id, e := range s {
		if e.gone {
			delete(s, id)
			continue
		}
		if u := entityUntil(e.raw); u != 0 && u < t {
			delete(s, id)
		}
	}
}

// ids are the live entities, sorted.
func (s worldState) ids() []string {
	out := make([]string, 0, len(s))
	for id, e := range s {
		if !e.gone {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// keyframe is the state as a keyframe batch: every live entity (those keep
// selects, all with keep nil) as EntityChangeUpdated at the time its
// version was accepted.
func (s worldState) keyframe(keep func(id string, e *stateEntry) bool) []byte {
	var b []byte
	for _, id := range s.ids() {
		e := s[id]
		if keep != nil && !keep(id, e) {
			continue
		}
		var ev []byte
		ev = protowire.AppendTag(ev, 1, protowire.BytesType)
		ev = protowire.AppendBytes(ev, e.raw)
		ev = protowire.AppendTag(ev, 2, protowire.VarintType)
		ev = protowire.AppendVarint(ev, uint64(pb.EntityChange_EntityChangeUpdated))
		ev = protowire.AppendTag(ev, 3, protowire.BytesType)
		ev = protowire.AppendBytes(ev, encTimestamp(time.Unix(0, int64(e.acc)))) //nolint:gosec // fits until 2262
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, ev)
	}
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	return protowire.AppendVarint(b, 1)
}

// isKeyframeBatch says whether an encoded EntityChangeBatch is a keyframe.
func isKeyframeBatch(data []byte) bool {
	kf := false
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return kf
		}
		data = data[n:]
		if num == 2 && typ == protowire.VarintType {
			v, n := protowire.ConsumeVarint(data)
			if n < 0 {
				return kf
			}
			kf, data = v != 0, data[n:]
			continue
		}
		if n = protowire.ConsumeFieldValue(num, typ, data); n < 0 {
			return kf
		}
		data = data[n:]
	}
	return kf
}

// entityFresh is the Lifetime.fresh of an encoded Entity, 0 when unset.
func entityFresh(b []byte) uint64 {
	lt := field(b, 4) // Entity.lifetime
	if lt == nil {
		return 0
	}
	return tsField(lt, 3) // Lifetime.fresh
}

// entityUntil is the Lifetime.until of an encoded Entity, 0 when unset.
func entityUntil(b []byte) uint64 {
	lt := field(b, 4) // Entity.lifetime
	if lt == nil {
		return 0
	}
	return tsField(lt, 2) // Lifetime.until
}

// field is the last value of a length-delimited field of an encoded
// message, nil when it has none.
func field(b []byte, want protowire.Number) []byte {
	var out []byte
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return out
		}
		b = b[n:]
		if num == want && typ == protowire.BytesType {
			v, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return out
			}
			out, b = v, b[n:]
			continue
		}
		if n = protowire.ConsumeFieldValue(num, typ, b); n < 0 {
			return out
		}
		b = b[n:]
	}
	return out
}

// tsField is a google.protobuf.Timestamp field of an encoded message, in
// ns; 0 when unset.
func tsField(b []byte, num protowire.Number) uint64 {
	t := field(b, num)
	if t == nil {
		return 0
	}
	var sec, nano uint64
	for len(t) > 0 {
		n, typ, k := protowire.ConsumeTag(t)
		if k < 0 {
			return 0
		}
		t = t[k:]
		if typ != protowire.VarintType {
			if k = protowire.ConsumeFieldValue(n, typ, t); k < 0 {
				return 0
			}
			t = t[k:]
			continue
		}
		v, k := protowire.ConsumeVarint(t)
		if k < 0 {
			return 0
		}
		t = t[k:]
		switch n {
		case 1:
			sec = v
		case 2:
			nano = v
		}
	}
	if int64(sec) <= 0 { //nolint:gosec // two's complement
		return 0
	}
	return sec*uint64(time.Second) + nano
}

// rowFresh is the fresh of a change: the entity's Lifetime.fresh, else
// when it was accepted. An expiry happens when it is accepted.
func rowFresh(change pb.EntityChange, e *pb.Entity, acc uint64) uint64 {
	if change != pb.EntityChange_EntityChangeUpdated {
		return acc
	}
	if f := e.GetLifetime().GetFresh(); f.IsValid() {
		if t := ns(f.AsTime()); t > 0 {
			return t
		}
	}
	return acc
}

// worldRow is a row of hydris/world: one change, at its fresh (log time)
// and accepted (publish time).
func worldRow(data []byte, fresh, acc uint64) pendingMessage {
	return pendingMessage{topic: TopicWorld, schema: batchSchema, encoding: "protobuf", compressed: true, logT: fresh, pubT: acc, data: data}
}

// encodeRow is the encoded batch of one change accepted at acc.
func encodeRow(e *pb.Entity, change pb.EntityChange, acc uint64) ([]byte, error) {
	return proto.Marshal(&pb.EntityChangeBatch{Events: []*pb.EntityChangeEvent{{
		Entity: e, T: change, Now: tsOf(acc),
	}}})
}
