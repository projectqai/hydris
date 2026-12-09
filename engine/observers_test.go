package engine

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"google.golang.org/protobuf/proto"
)

// watchFrom opens WatchEntities on w and returns the events after the
// initial Invalid one, one at a time.
func watchFrom(t *testing.T, w *WorldServer, req *pb.ListEntitiesRequest) func() *pb.EntityChangeEvent {
	t.Helper()
	srv := httptest.NewServer(NewAPIMux(w, nil, nil, nil))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	s, err := _goconnect.NewWorldServiceClient(srv.Client(), srv.URL).WatchEntities(ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	return func() *pb.EntityChangeEvent {
		t.Helper()
		for s.Receive() {
			switch ev := s.Msg(); ev.T {
			case pb.EntityChange_EntityChangeInvalid, pb.EntityChange_EntityChangeHeartbeat:
			default:
				return ev
			}
		}
		t.Fatalf("stream ended: %v", s.Err())
		return nil
	}
}

// A diff watcher's snapshot sends each entity as EntityChangeReplaced, and
// the changes after it as diffs.
func TestWatchSnapshotDiff(t *testing.T) {
	w := recordingWorld(t, "snapnode")
	pushTo(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{Latitude: 1}, Symbol: &pb.SymbolComponent{MilStd2525C: "SFGP"}})
	next := watchFrom(t, w, &pb.ListEntitiesRequest{Behaviour: &pb.WatchBehavior{Diff: proto.Bool(true)}})

	if ev := next(); ev.T != pb.EntityChange_EntityChangeReplaced || ev.Entity.GetId() != "a" || ev.Entity.Symbol == nil {
		t.Fatalf("snapshot: %v", ev)
	}
	// versions are kept only while a diff watcher is registered: the first
	// change after the snapshot may carry components unchanged since (sent
	// twice, never missed), but is a diff, not a replace
	pushTo(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{Latitude: 2}})
	if ev := next(); ev.T != pb.EntityChange_EntityChangeUpdated || ev.Entity.GetGeo().GetLatitude() != 2 {
		t.Fatalf("after the snapshot, want a diff: %v", ev)
	}
	pushTo(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{Latitude: 3}})
	if ev := next(); ev.T != pb.EntityChange_EntityChangeUpdated || ev.Entity.GetGeo().GetLatitude() != 3 || ev.Entity.Symbol != nil {
		t.Fatalf("want a geo-only diff: %v", ev)
	}
}

// An entity sent in the snapshot that stops matching the filter becomes
// EntityChangeUnobserved.
func TestWatchSnapshotUnobserved(t *testing.T) {
	w := recordingWorld(t, "snapnode")
	pushTo(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{Latitude: 1}, Symbol: &pb.SymbolComponent{MilStd2525C: "SFGP"}})
	next := watchFrom(t, w, &pb.ListEntitiesRequest{Filter: &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentSymbol)}}})

	if ev := next(); ev.T != pb.EntityChange_EntityChangeUpdated || ev.Entity.GetId() != "a" {
		t.Fatalf("snapshot: %v", ev)
	}
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{
		Replacements: []*pb.Entity{{Id: "a", Geo: &pb.GeoSpatialComponent{Latitude: 2}}},
	})); err != nil {
		t.Fatal(err)
	}
	if ev := next(); ev.T != pb.EntityChange_EntityChangeUnobserved || ev.Entity.GetId() != "a" {
		t.Fatalf("want unobserved: %v", ev)
	}
}
