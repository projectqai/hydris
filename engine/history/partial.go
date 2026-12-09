package history

import "google.golang.org/protobuf/encoding/protowire"

// Fields is a set of Entity field numbers.
type Fields [2]uint64

// Has reports whether n is in the set.
func (s Fields) Has(n protowire.Number) bool { return n < 128 && s[n/64]&(1<<(n%64)) != 0 }

func (s *Fields) add(n protowire.Number) {
	if n < 128 {
		s[n/64] |= 1 << (n % 64)
	}
}

// Wire field numbers of EntityChangeBatch.events and EntityChangeEvent.entity.
const (
	batchEvents = 1
	eventEntity = 1
)

// partialBatch re-encodes the EntityChangeBatch data into dst with each
// event's entity cut down to the fields whole reports true for, and appends
// to present, per event, every field its entity had. It cuts the wire form
// rather than decoding, so what is cut is never allocated. ok is false for
// data that is not a batch.
func partialBatch(dst, data []byte, whole func(protowire.Number) bool, present []Fields) (out []byte, pres []Fields, ok bool) {
	var ev, ent []byte
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return dst, present, false
		}
		if num != batchEvents || typ != protowire.BytesType {
			m := protowire.ConsumeFieldValue(num, typ, data[n:])
			if m < 0 {
				return dst, present, false
			}
			dst = append(dst, data[:n+m]...)
			data = data[n+m:]
			continue
		}
		v, m := protowire.ConsumeBytes(data[n:])
		if m < 0 {
			return dst, present, false
		}
		data = data[n+m:]
		var fields Fields
		ev, ent, fields, ok = partialEvent(ev[:0], ent, v, whole)
		if !ok {
			return dst, present, false
		}
		present = append(present, fields)
		dst = protowire.AppendTag(dst, batchEvents, protowire.BytesType)
		dst = protowire.AppendBytes(dst, ev)
	}
	return dst, present, true
}

// partialEvent re-encodes an EntityChangeEvent into dst with its entity cut;
// ent is scratch space.
func partialEvent(dst, ent, data []byte, whole func(protowire.Number) bool) ([]byte, []byte, Fields, bool) {
	var fields Fields
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return dst, ent, fields, false
		}
		m := protowire.ConsumeFieldValue(num, typ, data[n:])
		if m < 0 {
			return dst, ent, fields, false
		}
		field := data[:n+m]
		data = data[n+m:]
		if num != eventEntity || typ != protowire.BytesType {
			dst = append(dst, field...)
			continue
		}
		v, _ := protowire.ConsumeBytes(field[n:])
		ent = ent[:0]
		for len(v) > 0 {
			num, typ, n := protowire.ConsumeTag(v)
			if n < 0 {
				return dst, ent, fields, false
			}
			m := protowire.ConsumeFieldValue(num, typ, v[n:])
			if m < 0 {
				return dst, ent, fields, false
			}
			fields.add(num)
			if whole(num) {
				ent = append(ent, v[:n+m]...)
			}
			v = v[n+m:]
		}
		dst = protowire.AppendTag(dst, eventEntity, protowire.BytesType)
		dst = protowire.AppendBytes(dst, ent)
	}
	return dst, ent, fields, true
}
