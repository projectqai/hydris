package history

import (
	"math/rand/v2"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func randomBatch(rng *rand.Rand) *pb.EntityChangeBatch {
	fields := (&pb.Entity{}).ProtoReflect().Descriptor().Fields()
	b := &pb.EntityChangeBatch{}
	for i := range 1 + rng.IntN(4) {
		e := &pb.Entity{Id: "e" + string(rune('a'+i))}
		m := e.ProtoReflect()
		for j := range fields.Len() {
			fd := fields.Get(j)
			if fd.Name() == "id" || rng.IntN(3) != 0 {
				continue
			}
			switch fd.Kind() {
			case protoreflect.MessageKind:
				v := m.NewField(fd)
				// some content, so cutting it is seen
				sub := v.Message()
				if sf := sub.Descriptor().Fields(); sf.Len() > 0 {
					f0 := sf.Get(0)
					if f0.Kind() == protoreflect.StringKind && !f0.IsList() && !f0.IsMap() {
						sub.Set(f0, protoreflect.ValueOfString("x"))
					}
				}
				m.Set(fd, v)
			case protoreflect.StringKind:
				m.Set(fd, protoreflect.ValueOfString("label"))
			case protoreflect.EnumKind:
				m.Set(fd, protoreflect.ValueOfEnum(1))
			default:
				m.Set(fd, m.NewField(fd))
			}
		}
		b.Events = append(b.Events, &pb.EntityChangeEvent{Entity: e, T: pb.EntityChange_EntityChangeUpdated, Now: timestamppb.New(time.Unix(int64(i), 7))})
	}
	return b
}

// A partial batch has the whole fields as they were, no other field of the
// entity, the rest of each event as it was, and each entity's fields.
func TestPartialBatch(t *testing.T) {
	whole := func(n protowire.Number) bool { return n == 1 || n == 2 || n == 4 } // id, label, lifetime
	fields := (&pb.Entity{}).ProtoReflect().Descriptor().Fields()
	rng := rand.New(rand.NewPCG(3, 4))
	var buf []byte
	var present []Fields
	for range 500 {
		src := randomBatch(rng)
		data, err := proto.Marshal(src)
		if err != nil {
			t.Fatal(err)
		}
		var ok bool
		buf, present, ok = partialBatch(buf[:0], data, whole, present[:0])
		if !ok {
			t.Fatal("not a batch")
		}
		var got pb.EntityChangeBatch
		if err := proto.Unmarshal(buf, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Events) != len(src.Events) || len(present) != len(src.Events) {
			t.Fatalf("%d events, %d presences, want %d", len(got.Events), len(present), len(src.Events))
		}
		for i, ev := range got.Events {
			want := src.Events[i]
			if ev.T != want.T || !proto.Equal(ev.Now, want.Now) {
				t.Fatalf("event %d: %v, want %v", i, ev, want)
			}
			gm, wm := ev.Entity.ProtoReflect(), want.Entity.ProtoReflect()
			for j := range fields.Len() {
				fd := fields.Get(j)
				had := wm.Has(fd) || (fd.Name() == "id" && want.Entity.Id != "")
				if present[i].Has(fd.Number()) != had {
					t.Fatalf("event %d field %s: reported %v, want %v", i, fd.Name(), present[i].Has(fd.Number()), had)
				}
				if whole(fd.Number()) {
					if gm.Has(fd) != wm.Has(fd) || !gm.Get(fd).Equal(wm.Get(fd)) {
						t.Fatalf("event %d field %s changed", i, fd.Name())
					}
				} else if gm.Has(fd) {
					t.Fatalf("event %d field %s not cut", i, fd.Name())
				}
			}
		}
	}
	if _, _, ok := partialBatch(nil, []byte{0xff}, whole, nil); ok {
		t.Error("garbage taken for a batch")
	}
}

func BenchmarkDecodeBatch(b *testing.B) {
	rng := rand.New(rand.NewPCG(5, 6))
	src := &pb.EntityChangeBatch{}
	for range 50 {
		src.Events = append(src.Events, randomBatch(rng).Events...)
	}
	data, _ := proto.Marshal(src)
	whole := func(n protowire.Number) bool { return n == 1 || n == 2 || n == 4 }
	b.Run("full", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var out pb.EntityChangeBatch
			_ = proto.Unmarshal(data, &out)
		}
	})
	b.Run("partial", func(b *testing.B) {
		b.ReportAllocs()
		var buf []byte
		var present []Fields
		for b.Loop() {
			buf, present, _ = partialBatch(buf[:0], data, whole, present[:0])
			var out pb.EntityChangeBatch
			_ = proto.Unmarshal(buf, &out)
		}
	})
}
