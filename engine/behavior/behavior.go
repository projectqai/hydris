// Package behavior is how the engine treats each Entity component, read once
// from the options on the Entity message's fields (see proto/behavior.proto).
package behavior

import (
	"bytes"
	"cmp"
	"slices"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Component is what the schema says about one Entity field.
type Component struct {
	Sampled  bool
	Managed  bool
	Local    bool
	Volatile bool

	// MergeKeys maps a repeated field of the component to the field of its
	// elements that the list is merged by.
	MergeKeys map[protoreflect.FieldNumber]protoreflect.FieldDescriptor
}

var table = build((&pb.Entity{}).ProtoReflect().Descriptor())

func build(md protoreflect.MessageDescriptor) map[protoreflect.FieldNumber]Component {
	t := make(map[protoreflect.FieldNumber]Component)
	fields := md.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		var c Component
		if b, _ := proto.GetExtension(fd.Options(), pb.E_Behavior).(*pb.ComponentBehavior); b != nil {
			c.Sampled, c.Managed, c.Local, c.Volatile = b.GetSampled(), b.GetManaged(), b.GetLocal(), b.GetVolatile()
		}
		if sub := fd.Message(); sub != nil && !fd.IsList() && !fd.IsMap() {
			c.MergeKeys = mergeKeys(sub)
		}
		t[fd.Number()] = c
	}
	return t
}

func mergeKeys(md protoreflect.MessageDescriptor) map[protoreflect.FieldNumber]protoreflect.FieldDescriptor {
	var keys map[protoreflect.FieldNumber]protoreflect.FieldDescriptor
	fields := md.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		name, _ := proto.GetExtension(fd.Options(), pb.E_MergeKey).(string)
		if name == "" || !fd.IsList() || fd.Message() == nil {
			continue
		}
		kfd := fd.Message().Fields().ByName(protoreflect.Name(name))
		if kfd == nil || kfd.Cardinality() == protoreflect.Repeated || kfd.Message() != nil {
			panic("behavior: merge_key " + name + " on " + string(fd.FullName()) + " is not a scalar field")
		}
		if keys == nil {
			keys = make(map[protoreflect.FieldNumber]protoreflect.FieldDescriptor)
		}
		keys[fd.Number()] = kfd
	}
	return keys
}

// Of returns the behaviour of the Entity field with this number.
func Of(n int32) Component { return table[protoreflect.FieldNumber(n)] }

// IsSampled reports whether the component's values may bypass the reconciler.
func IsSampled(n int32) bool { return Of(n).Sampled }

// IsManaged reports whether only the engine produces the component.
func IsManaged(n int32) bool { return Of(n).Managed }

// IsLocal reports whether the component never leaves the node.
func IsLocal(n int32) bool { return Of(n).Local }

// IsVolatile reports whether the component is never persisted.
func IsVolatile(n int32) bool { return Of(n).Volatile }

// ClearLocal clears every local component of e.
func ClearLocal(e *pb.Entity) {
	m := e.ProtoReflect()
	for n, c := range table {
		if c.Local {
			m.Clear(m.Descriptor().Fields().ByNumber(n))
		}
	}
}

// Merge merges the keyed lists of component n of merged with those of
// existing. merged already holds the incoming component; its elements win,
// existing elements with other keys are kept, existing elements without a
// key are dropped, and the result is sorted by key. The incoming component
// is not modified: merged gets a shallow copy of it.
func Merge(n int32, merged, existing *pb.Entity) {
	keys := Of(n).MergeKeys
	if len(keys) == 0 {
		return
	}
	mm, em := merged.ProtoReflect(), existing.ProtoReflect()
	fd := mm.Descriptor().Fields().ByNumber(protoreflect.FieldNumber(n))
	if !em.Has(fd) || !mm.Has(fd) {
		return
	}
	in, old := mm.Get(fd).Message(), em.Get(fd).Message()
	out := in.New()
	in.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		out.Set(f, v)
		return true
	})
	for ln, kfd := range keys {
		lfd := in.Descriptor().Fields().ByNumber(ln)
		inList, oldList := in.Get(lfd).List(), old.Get(lfd).List()
		seen := make(map[any]struct{}, inList.Len())
		kept := make([]protoreflect.Value, 0, inList.Len()+oldList.Len())
		for i := 0; i < inList.Len(); i++ {
			v := inList.Get(i)
			if el := v.Message(); el.Has(kfd) {
				seen[mapKey(el.Get(kfd))] = struct{}{}
			}
			kept = append(kept, v)
		}
		for i := 0; i < oldList.Len(); i++ {
			v := oldList.Get(i)
			el := v.Message()
			if !el.Has(kfd) {
				continue
			}
			if _, ok := seen[mapKey(el.Get(kfd))]; ok {
				continue
			}
			kept = append(kept, v)
		}
		slices.SortFunc(kept, func(a, b protoreflect.Value) int {
			return compare(a.Message().Get(kfd), b.Message().Get(kfd))
		})
		list := out.NewField(lfd).List()
		for _, v := range kept {
			list.Append(v)
		}
		out.Set(lfd, protoreflect.ValueOfList(list))
	}
	mm.Set(fd, protoreflect.ValueOfMessage(out))
}

func mapKey(v protoreflect.Value) any {
	if b, ok := v.Interface().([]byte); ok {
		return string(b)
	}
	return v.Interface()
}

func compare(a, b protoreflect.Value) int {
	switch x := a.Interface().(type) {
	case int32:
		return cmp.Compare(x, b.Interface().(int32))
	case int64:
		return cmp.Compare(x, b.Interface().(int64))
	case uint32:
		return cmp.Compare(x, b.Interface().(uint32))
	case uint64:
		return cmp.Compare(x, b.Interface().(uint64))
	case float32:
		return cmp.Compare(x, b.Interface().(float32))
	case float64:
		return cmp.Compare(x, b.Interface().(float64))
	case string:
		return cmp.Compare(x, b.Interface().(string))
	case []byte:
		return bytes.Compare(x, b.Interface().([]byte))
	case bool:
		return cmp.Compare(boolInt(x), boolInt(b.Interface().(bool)))
	case protoreflect.EnumNumber:
		return cmp.Compare(x, b.Interface().(protoreflect.EnumNumber))
	}
	return 0
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// volatileFields are the entity's components that are never persisted.
var volatileFields = func() []protoreflect.FieldDescriptor {
	var out []protoreflect.FieldDescriptor
	fds := (&pb.Entity{}).ProtoReflect().Descriptor().Fields()
	for i := 0; i < fds.Len(); i++ {
		if fd := fds.Get(i); IsVolatile(int32(fd.Number())) {
			out = append(out, fd)
		}
	}
	return out
}()

// WithoutVolatile returns e without its volatile components (such as its
// lease and stream state): what is kept of it. e itself when it has none.
func WithoutVolatile(e *pb.Entity) *pb.Entity {
	if e == nil {
		return nil
	}
	m := e.ProtoReflect()
	var out *pb.Entity
	for _, fd := range volatileFields {
		if !m.Has(fd) {
			continue
		}
		if out == nil {
			out = proto.Clone(e).(*pb.Entity)
		}
		out.ProtoReflect().Clear(fd)
	}
	if out == nil {
		return e
	}
	return out
}
