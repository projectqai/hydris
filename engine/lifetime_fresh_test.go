package engine

import (
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Every accepted write is a new version: the entity's fresh advances also
// when the writes carry no lifetime, as a driver updating a pose does. Else
// the history sees each change as arriving late, at the entity's creation.
func TestFreshAdvancesWithoutLifetime(t *testing.T) {
	w := NewWorldServer()
	created := time.Now().Add(-time.Minute)
	first := pushLifetime(t, w, &pb.Entity{Id: "drone", Label: new("ISR1"),
		Lifetime: &pb.Lifetime{From: timestamppb.New(created), Fresh: timestamppb.New(created)}})
	if !first.GetLifetime().GetFresh().AsTime().Equal(created) {
		t.Fatalf("created: %v", first.GetLifetime())
	}

	before := time.Now()
	e := pushLifetime(t, w, &pb.Entity{Id: "drone", Geo: &pb.GeoSpatialComponent{Latitude: 52.4}})
	if f := e.GetLifetime().GetFresh().AsTime(); f.Before(before) {
		t.Fatalf("fresh %v after a write without lifetime at %v: not advanced", f, before)
	}

	// a write that says when it happened is that version
	at := time.Now().Add(time.Second)
	e = pushLifetime(t, w, &pb.Entity{Id: "drone", Geo: &pb.GeoSpatialComponent{Latitude: 52.5},
		Lifetime: &pb.Lifetime{Fresh: timestamppb.New(at)}})
	if f := e.GetLifetime().GetFresh().AsTime(); !f.Equal(at) {
		t.Fatalf("fresh %v, want %v", f, at)
	}
}
