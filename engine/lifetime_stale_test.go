package engine

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func pushLifetime(t *testing.T, w *WorldServer, e *pb.Entity) *pb.Entity {
	t.Helper()
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{e}})); err != nil {
		t.Fatal(err)
	}
	return w.GetHead(e.Id)
}

func TestLifetimeStale(t *testing.T) {
	w := NewWorldServer()
	now := time.Now()
	ts := func(d time.Duration) *timestamppb.Timestamp { return timestamppb.New(now.Add(d)) }

	// kept as written on a new entity
	e := pushLifetime(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{},
		Lifetime: &pb.Lifetime{Fresh: ts(0), Stale: ts(5 * time.Second), Until: ts(60 * time.Second)}})
	if !e.GetLifetime().GetStale().AsTime().Equal(now.Add(5 * time.Second)) {
		t.Fatalf("new entity stale: %v", e.GetLifetime())
	}

	// a fresher write moves it; the entity is stale once its last component is
	e = pushLifetime(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{Latitude: 1},
		Lifetime: &pb.Lifetime{Fresh: ts(time.Second), Stale: ts(8 * time.Second), Until: ts(60 * time.Second)}})
	if !e.GetLifetime().GetStale().AsTime().Equal(now.Add(8 * time.Second)) {
		t.Fatalf("merged stale: %v", e.GetLifetime())
	}

	// a component without stale stays current until its until: the entity's
	// stale is then that until, which says nothing more, so it is dropped
	e = pushLifetime(t, w, &pb.Entity{Id: "a", Symbol: &pb.SymbolComponent{},
		Lifetime: &pb.Lifetime{Fresh: ts(2 * time.Second), Until: ts(30 * time.Second)}})
	if !e.GetLifetime().GetStale().AsTime().Equal(now.Add(30 * time.Second)) {
		t.Fatalf("stale with a component lacking one: %v", e.GetLifetime())
	}
	e = pushLifetime(t, w, &pb.Entity{Id: "a", Symbol: &pb.SymbolComponent{},
		Lifetime: &pb.Lifetime{Fresh: ts(3 * time.Second), Until: ts(90 * time.Second)}})
	if e.GetLifetime().Stale != nil {
		t.Fatalf("stale equal to until should be omitted: %v", e.GetLifetime())
	}

	// no stale anywhere: unset
	pushLifetime(t, w, &pb.Entity{Id: "b", Geo: &pb.GeoSpatialComponent{},
		Lifetime: &pb.Lifetime{Fresh: ts(0), Until: ts(60 * time.Second)}})
	pushLifetime(t, w, &pb.Entity{Id: "b", Geo: &pb.GeoSpatialComponent{Latitude: 2},
		Lifetime: &pb.Lifetime{Fresh: ts(time.Second), Until: ts(60 * time.Second)}})
	if e = w.GetHead("b"); e.GetLifetime().Stale != nil {
		t.Fatalf("stale appeared from nowhere: %v", e.GetLifetime())
	}
}
