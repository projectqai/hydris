package engine

import (
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"math"
	"sync"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// compSet is a set of Entity field numbers.
type compSet [2]uint64

func (s *compSet) add(n protoreflect.FieldNumber) { s[n/64] |= 1 << (n % 64) }

func (s compSet) has(n protoreflect.FieldNumber) bool { return s[n/64]&(1<<(n%64)) != 0 }

// minus is what is in s but not in o.
func (s compSet) minus(o compSet) compSet { return compSet{s[0] &^ o[0], s[1] &^ o[1]} }

func (s compSet) empty() bool { return s[0] == 0 && s[1] == 0 }

func init() {
	for i := range entityFields.Len() {
		if n := entityFields.Get(i).Number(); n >= 128 {
			panic(fmt.Sprintf("Entity field %d does not fit compSet", n))
		}
	}
}

// alwaysSent reports whether fd is sent in every diff (and so not tracked).
func alwaysSent(fd protoreflect.FieldDescriptor) bool {
	switch fd.Name() {
	case "id", "lifetime", "controller":
		return true
	}
	return false
}

// components is the set of components entity has, but for those of alwaysSent.
func components(e *pb.Entity) compSet {
	var s compSet
	e.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if !alwaysSent(fd) {
			s.add(fd.Number())
		}
		return true
	})
	return s
}

// componentVersions records, for diff watchers, when each component of each
// entity last changed. It is kept at Bus.Dirty, which every change of head
// goes through, in place or not: a component's value is hashed there once per
// change, whatever the number of watchers, and the component gets a new
// version when the hash differs. A watcher then remembers only the version it
// last saw, and sends what changed after it.
//
// Kept only while a diff watcher is registered: a table not kept up to date
// could miss a change back to an older value, so it is dropped when the last
// one goes.
type componentVersions struct {
	mu       sync.Mutex
	seq      uint64
	seed     maphash.Seed
	buf      []byte
	entities map[string][]compVersion
}

type compVersion struct {
	n       protoreflect.FieldNumber
	hash    uint64
	changed uint64 // seq at which the value last changed
}

func newComponentVersions() *componentVersions {
	return &componentVersions{seed: maphash.MakeSeed(), entities: make(map[string][]compVersion)}
}

// update records a change of an entity.
func (v *componentVersions) update(id string, e *pb.Entity, change pb.EntityChange) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if change == pb.EntityChange_EntityChangeExpired {
		delete(v.entities, id)
		return
	}
	if e == nil {
		return
	}
	v.seq++
	old := v.entities[id]
	cur := make([]compVersion, 0, len(old)+1)
	// Range has no defined order; an entity has few components, so a scan
	// of old finds each
	e.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, val protoreflect.Value) bool {
		if alwaysSent(fd) {
			return true
		}
		cv := compVersion{n: fd.Number(), hash: v.hash(fd, val), changed: v.seq}
		for _, o := range old {
			if o.n == cv.n {
				if o.hash == cv.hash {
					cv.changed = o.changed
				}
				break
			}
		}
		cur = append(cur, cv)
		return true
	})
	v.entities[id] = cur
}

func (v *componentVersions) hash(fd protoreflect.FieldDescriptor, val protoreflect.Value) uint64 {
	var h maphash.Hash
	h.SetSeed(v.seed)
	switch fd.Kind() {
	case protoreflect.MessageKind:
		v.buf, _ = proto.MarshalOptions{Deterministic: true}.MarshalAppend(v.buf[:0], val.Message().Interface())
		_, _ = h.Write(v.buf)
	case protoreflect.StringKind:
		_, _ = h.WriteString(val.String())
	case protoreflect.BytesKind:
		_, _ = h.Write(val.Bytes())
	case protoreflect.EnumKind:
		v.buf = binary.LittleEndian.AppendUint64(v.buf[:0], uint64(val.Enum())) //nolint:gosec // bits only
		_, _ = h.Write(v.buf)
	case protoreflect.DoubleKind, protoreflect.FloatKind:
		v.buf = binary.LittleEndian.AppendUint64(v.buf[:0], math.Float64bits(val.Float()))
		_, _ = h.Write(v.buf)
	default:
		_, _ = fmt.Fprint(&h, val.Interface())
	}
	return h.Sum64()
}

// changes is what changed of an entity after a version.
type changes struct {
	changed compSet
	seq     uint64 // the version they bring the entity to
	ok      bool   // the entity is tracked
}

// since returns the components of id changed after seq.
func (v *componentVersions) since(id string, seq uint64) changes {
	v.mu.Lock()
	defer v.mu.Unlock()
	cvs, ok := v.entities[id]
	ch := changes{seq: v.seq, ok: ok}
	for _, cv := range cvs {
		if cv.changed > seq {
			ch.changed.add(cv.n)
		}
	}
	return ch
}

func (v *componentVersions) reset() {
	v.mu.Lock()
	clear(v.entities)
	v.mu.Unlock()
}
