package transform

import (
	"math/rand/v2"
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func benchEntity() *pb.Entity {
	return &pb.Entity{
		Id:       "track-1",
		Label:    proto.String("track"),
		Geo:      &pb.GeoSpatialComponent{Latitude: 52.5, Longitude: 13.4},
		Symbol:   &pb.SymbolComponent{MilStd2525C: "SFGPU"},
		Lifetime: &pb.Lifetime{},
		Track:    &pb.TrackComponent{},
	}
}

// populatedComponents reads the struct directly and agrees with the fields
// protoreflect reports as set, on random sets of fields.
func TestPopulatedComponents(t *testing.T) {
	if entityLayout == nil {
		t.Fatal("Entity's shape is not understood: populatedComponents falls back to protoreflect")
	}
	if !populatedComponents(nil).empty() {
		t.Error("nil entity has fields")
	}
	if got, want := populatedComponents(benchEntity()), reflectedComponents(benchEntity()); got != want {
		t.Errorf("got %v, want %v", got, want)
	}

	fields := (&pb.Entity{}).ProtoReflect().Descriptor().Fields()
	rng := rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		e := &pb.Entity{}
		m := e.ProtoReflect()
		for i := range fields.Len() {
			if rng.IntN(3) != 0 {
				continue
			}
			fd := fields.Get(i)
			switch fd.Kind() {
			case protoreflect.MessageKind:
				m.Set(fd, protoreflect.ValueOfMessage(m.NewField(fd).Message()))
			case protoreflect.StringKind:
				m.Set(fd, protoreflect.ValueOfString("x"))
			default:
				m.Set(fd, m.NewField(fd))
			}
		}
		if got, want := populatedComponents(e), reflectedComponents(e); got != want {
			t.Fatalf("got %v, want %v for %v", got, want, e)
		}
	}
}

func BenchmarkPopulatedComponents(b *testing.B) {
	e := benchEntity()
	b.ReportAllocs()
	for b.Loop() {
		_ = populatedComponents(e)
	}
}
