package transform

import (
	"context"
	"fmt"
	"iter"
	"math/bits"
	"reflect"
	"strings"
	"time"
	"unsafe"

	"github.com/projectqai/hydris/engine/meta"
	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Transformer is a callback-based interface for managing derived entities.
// Transformers watch pushes and GC events to maintain generated entities
// that are derived from source entities (e.g. sensor coverage from sensor range).
type Transformer interface {
	// Name returns a stable identifier (e.g. "pose", "aou"), recorded as the
	// generator of any component the transformer produces.
	Name() string

	// Validate is called BEFORE merge. Return error to reject the push.
	Validate(head map[string]*pb.Entity, incoming *pb.Entity) error

	// Reindex registers a loaded entity in internal indexes without
	// computing or mutating any components.
	// this is called by engine when loading a cold entity into hot
	Reindex(head map[string]*pb.Entity, id string)

	// Resolve is called AFTER an entity is merged into head.
	// components contains per-component metadata for the changed entity,
	// keyed by proto field number. Transformers can check Generated to know
	// whether a component was set by another transformer or externally pushed.
	// Returns entities to upsert and entity IDs to delete.
	Resolve(head map[string]*pb.Entity, changedID string, components map[int32]meta.Component) (upsert []*pb.Entity, remove []string)
}

// noopSpan stands in for transformers that produced nothing.
var noopSpan = trace.SpanFromContext(context.Background())

// Bus is an interface for the subset of engine.Bus that transformers need.
// ctx carries the span of the change being processed, so watchers can
// continue its trace.
type Bus interface {
	Dirty(ctx context.Context, id string, entity *pb.Entity, changeType pb.EntityChange)
}

// ReindexTransformers lets all transformers register a loaded entity in their
// internal indexes without computing or mutating any components.
func ReindexTransformers(transformers []Transformer, head map[string]*pb.Entity, id string) {
	for _, t := range transformers {
		t.Reindex(head, id)
	}
}

// RunTransformers runs all transformers for a changed entity, applying upserts and
// removes to head and notifying the bus. Returns the IDs of upserted and removed
// entities so callers can sync secondary stores, plus generatedBy: per entity, the
// proto field number of each component a transformer produced mapped to that
// transformer's Name(). Attribution is by first producer — the transformer that
// first populated the field; later transformers that only adjust its value do not
// override it.
//
// ctx carries the trace of the change being processed: every transformer run
// becomes a child span of it, and derived entities are notified under that
// span so the trace continues through them.
func RunTransformers(ctx context.Context, transformers []Transformer, head map[string]*pb.Entity, bus Bus, changedID string, components map[int32]meta.Component) (upserted, removed []string, generatedBy map[string]map[int32]string) {
	generatedBy = map[string]map[int32]string{}
	attributeTo := func(id string, num int32, name string) {
		m := generatedBy[id]
		if m == nil {
			m = map[int32]string{}
			generatedBy[id] = m
		}
		if _, seen := m[num]; !seen {
			m[num] = name
		}
	}

	ctx, all := tracing.Tracer().Start(ctx, "transform",
		trace.WithAttributes(tracing.AttrEntityID.String(changedID), attribute.Int("hydris.transformers", len(transformers))))
	defer func() {
		if all.IsRecording() {
			all.SetAttributes(
				attribute.Int("hydris.transform.upserted", len(upserted)),
				attribute.Int("hydris.transform.removed", len(removed)),
			)
		}
		all.End()
	}()

	changedIDs := []string{changedID}
	for _, t := range transformers {
		name := t.Name()
		var newIDs []string
		for _, id := range changedIDs {
			before := populatedComponents(head[id])
			// Each transformer's time is an attribute on the step span; a
			// transformer only gets a span of its own when it changed
			// something, so a trace shows what happened rather than every
			// no-op.
			started := time.Now()
			upsert, remove := t.Resolve(head, id, components)
			tctx := ctx
			span := noopSpan
			if len(upsert) > 0 || len(remove) > 0 {
				tctx, span = tracing.Tracer().Start(ctx, "transform."+name,
					trace.WithTimestamp(started),
					trace.WithAttributes(
						tracing.AttrTransformer.String(name), tracing.AttrEntityID.String(id),
						attribute.Int("hydris.transform.upserted", len(upsert)),
						attribute.Int("hydris.transform.removed", len(remove)),
					))
			} else if all.IsRecording() {
				all.SetAttributes(attribute.Int64("hydris.transform."+name+"_us", time.Since(started).Microseconds()))
			}
			// Fields newly populated in place on the source entity.
			for num := range populatedComponents(head[id]).minus(before).all() {
				attributeTo(id, num, name)
			}
			for _, e := range upsert {
				head[e.Id] = e
				bus.Dirty(tctx, e.Id, e, pb.EntityChange_EntityChangeUpdated)
				for num := range populatedComponents(e).all() {
					attributeTo(e.Id, num, name)
				}
				newIDs = append(newIDs, e.Id)
				upserted = append(upserted, e.Id)
			}
			for _, rid := range remove {
				if e, ok := head[rid]; ok {
					delete(head, rid)
					bus.Dirty(tctx, rid, e, pb.EntityChange_EntityChangeExpired)
					removed = append(removed, rid)
					newIDs = append(newIDs, rid)
				}
			}
			span.End()
		}
		changedIDs = append(changedIDs, newIDs...)
	}
	return upserted, removed, generatedBy
}

// fieldSet is a set of Entity field numbers.
type fieldSet [2]uint64

func (s fieldSet) minus(o fieldSet) fieldSet { return fieldSet{s[0] &^ o[0], s[1] &^ o[1]} }

func (s fieldSet) empty() bool { return s[0] == 0 && s[1] == 0 }

// all yields the field numbers in s, in ascending order.
func (s fieldSet) all() iter.Seq[int32] {
	return func(yield func(int32) bool) {
		for w, word := range s {
			for word != 0 {
				b := bits.TrailingZeros64(word)
				if !yield(int32(w*64 + b)) {
					return
				}
				word &= word - 1
			}
		}
	}
}

// entityLayout says where each Entity field is in the generated struct, so
// populatedComponents can test them directly: asking protoreflect walks every
// field of Entity through its accessors, and it ran several times per
// transformer per change. Nil when the struct has a shape this does not
// expect (a field that is not a pointer, other than id), and protoreflect is
// used instead.
var entityLayout = layoutEntity()

type entityField struct {
	num    int32
	offset uintptr
}

type layout struct {
	idNum    int32
	idOffset uintptr
	ptrs     []entityField
}

func layoutEntity() *layout {
	fields := (&pb.Entity{}).ProtoReflect().Descriptor().Fields()
	typ := reflect.TypeFor[pb.Entity]()
	byName := map[string]reflect.StructField{}
	for i := range typ.NumField() {
		f := typ.Field(i)
		if tag := f.Tag.Get("protobuf"); tag != "" {
			for part := range strings.SplitSeq(tag, ",") {
				if name, ok := strings.CutPrefix(part, "name="); ok {
					byName[name] = f
				}
			}
		}
	}
	if len(byName) != fields.Len() {
		return nil
	}
	l := &layout{}
	for i := range fields.Len() {
		fd := fields.Get(i)
		f, ok := byName[string(fd.Name())]
		switch {
		case !ok || fd.IsList() || fd.IsMap() || (fd.ContainingOneof() != nil && !fd.ContainingOneof().IsSynthetic()):
			return nil
		case fd.Name() == "id" && f.Type.Kind() == reflect.String && !fd.HasPresence():
			l.idNum, l.idOffset = int32(fd.Number()), f.Offset
		case f.Type.Kind() == reflect.Pointer && fd.HasPresence():
			l.ptrs = append(l.ptrs, entityField{num: int32(fd.Number()), offset: f.Offset})
		default:
			return nil
		}
	}
	return l
}

func init() {
	fields := (&pb.Entity{}).ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		if n := fields.Get(i).Number(); n >= 128 {
			panic(fmt.Sprintf("Entity field %d does not fit fieldSet", n))
		}
	}
}

// populatedComponents returns the set of proto field numbers currently set on
// the entity (lifetime included; the caller skips it when stamping). It runs
// several times per transformer per change, so it allocates nothing.
func populatedComponents(e *pb.Entity) fieldSet {
	var s fieldSet
	if e == nil {
		return s
	}
	if l := entityLayout; l != nil {
		base := unsafe.Pointer(e)
		if *(*string)(unsafe.Add(base, l.idOffset)) != "" {
			s[l.idNum/64] |= 1 << (l.idNum % 64)
		}
		for _, f := range l.ptrs {
			if *(*unsafe.Pointer)(unsafe.Add(base, f.offset)) != nil {
				s[f.num/64] |= 1 << (f.num % 64)
			}
		}
		return s
	}
	return reflectedComponents(e)
}

func reflectedComponents(e *pb.Entity) fieldSet {
	var s fieldSet
	e.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		n := fd.Number()
		s[n/64] |= 1 << (n % 64)
		return true
	})
	return s
}
