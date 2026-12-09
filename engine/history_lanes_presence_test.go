package engine

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// matchesPresence decides a presence filter as matchesEntityFilter does, from
// an entity's id, label and which fields it has.
func TestMatchesPresence(t *testing.T) {
	w := NewWorldServer()
	rng := rand.New(rand.NewPCG(7, 8))
	comps := make([]uint32, 0, len(pb.EntityComponent_value))
	for _, v := range pb.EntityComponent_value {
		comps = append(comps, uint32(v)) //nolint:gosec // small
	}
	if len(componentField) < 10 {
		t.Fatalf("only %d components found as fields", len(componentField))
	}
	var leaf func(depth int) *pb.EntityFilter
	leaf = func(depth int) *pb.EntityFilter {
		f := &pb.EntityFilter{}
		switch rng.IntN(6) {
		case 0:
			f.Id = proto.String([]string{"a", "b"}[rng.IntN(2)])
		case 1:
			f.Label = proto.String([]string{"x", "y"}[rng.IntN(2)])
		case 2:
			f.Config = &pb.ConfigurationFilter{}
		case 3:
			if depth < 2 {
				f.Not = leaf(depth + 1)
				break
			}
			fallthrough
		case 4:
			if depth < 2 {
				f.Or = []*pb.EntityFilter{leaf(depth + 1), leaf(depth + 1)}
				break
			}
			fallthrough
		default:
			for range 1 + rng.IntN(2) {
				f.Component = append(f.Component, comps[rng.IntN(len(comps))])
			}
		}
		return f
	}
	fields := entityFields
	for range 5000 {
		e := &pb.Entity{Id: []string{"a", "b"}[rng.IntN(2)]}
		if rng.IntN(2) == 0 {
			e.Label = proto.String([]string{"x", "y"}[rng.IntN(2)])
		}
		m := e.ProtoReflect()
		var present history.Fields
		for i := range fields.Len() {
			fd := fields.Get(i)
			if fd.Name() == "id" || fd.Name() == "label" || rng.IntN(4) != 0 {
				continue
			}
			if fd.Kind() == protoreflect.MessageKind {
				m.Set(fd, protoreflect.ValueOfMessage(m.NewField(fd).Message()))
			} else {
				m.Set(fd, m.NewField(fd))
			}
		}
		m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			n := fd.Number()
			present[n/64] |= 1 << (n % 64)
			return true
		})
		f := leaf(0)
		if !presenceFilter(f) {
			t.Fatalf("%v not a presence filter", f)
		}
		cut := &pb.Entity{Id: e.Id, Label: e.Label}
		if got, want := matchesPresence(f, cut, present), w.matchesEntityFilter(e, f); got != want {
			t.Fatalf("filter %v on %v: %v, want %v", f, e, got, want)
		}
	}
	for _, f := range []*pb.EntityFilter{
		{Geo: &pb.GeoFilter{}},
		{Or: []*pb.EntityFilter{{Component: []uint32{11}}, {Controller: &pb.ControllerFilter{}}}},
		{Not: &pb.EntityFilter{Track: &pb.TrackFilter{}}},
	} {
		if presenceFilter(f) {
			t.Errorf("%v taken for a presence filter", f)
		}
	}
}

// Lanes over 2000 tracks with their usual components, each changed 10 times:
// a component filter reads only what lanes are made of; a filter on other
// content decodes every change whole.
func BenchmarkLanes(b *testing.B) {
	w := recordingWorld(b, "n")
	from := time.Now()
	for round := range 10 {
		batch := make([]*pb.Entity, 0, 2000)
		for i := range 2000 {
			batch = append(batch, &pb.Entity{
				Id:     fmt.Sprintf("track-%d", i),
				Label:  proto.String(fmt.Sprintf("Track %d", i)),
				Geo:    &pb.GeoSpatialComponent{Latitude: 52 + float64(round)/1000, Longitude: 13, Altitude: proto.Float64(100)},
				Symbol: &pb.SymbolComponent{MilStd2525C: "SHAPMF----*****"},
				Track:  &pb.TrackComponent{},
				Classification: &pb.ClassificationComponent{
					Identity: pb.ClassificationIdentity_ClassificationIdentityHostile.Enum(),
				},
				Kinematics: &pb.KinematicsComponent{
					VelocityEnu: &pb.KinematicsEnu{East: proto.Float64(10), North: proto.Float64(5), Up: proto.Float64(0)},
				},
				Bearing: &pb.BearingComponent{Azimuth: proto.Float64(45), Elevation: proto.Float64(2)},
			})
		}
		pushTo(b, w, batch...)
	}
	w.history.Flush()
	until := time.Now()
	h := &HistoryServer{w: w}
	for _, c := range []struct {
		name   string
		filter *pb.EntityFilter
	}{
		{"components", &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentTrack)}}},
		{"whole", &pb.EntityFilter{Track: &pb.TrackFilter{}}},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				res, err := h.Lanes(context.Background(), connect.NewRequest(&pb.HistoryLanesRequest{
					From: timestamppb.New(from), Until: timestamppb.New(until), Filter: c.filter, Limit: 500,
				}))
				if err != nil || len(res.Msg.Lanes) != 500 {
					b.Fatal(err, len(res.Msg.GetLanes()))
				}
			}
		})
	}
}
