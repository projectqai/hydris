package engine

import (
	"context"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
)

// setHead puts e in head and notifies the bus, as a write does.
func setHead(w *WorldServer, e *pb.Entity) {
	w.l.Lock()
	w.head[e.Id].entity = e
	w.l.Unlock()
	w.bus.Dirty(context.Background(), e.Id, e, pb.EntityChange_EntityChangeUpdated)
}

// diffStep marks "a" dirty, runs the loop until one event arrives, and returns it.
func diffStep(t *testing.T, c *Consumer, change pb.EntityChange, full bool) *pb.EntityChangeEvent {
	t.Helper()
	c.mark("a", pb.Priority_PriorityRoutine, change, nil, trace.SpanContext{}, full, time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var got *pb.EntityChangeEvent
	_ = c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
		if ev.T == pb.EntityChange_EntityChangeHeartbeat {
			return nil
		}
		got = ev
		cancel()
		return nil
	})
	if got == nil {
		t.Fatal("no event")
	}
	return got
}

func diffBase() *pb.Entity {
	return &pb.Entity{
		Id:         "a",
		Lifetime:   &pb.Lifetime{},
		Controller: &pb.Controller{},
		Geo:        &pb.GeoSpatialComponent{Latitude: 1, Longitude: 2},
		Symbol:     &pb.SymbolComponent{MilStd2525C: "SFGP"},
	}
}

// diffWorld is a world with diffBase in head, a diff consumer and a plain
// one registered, and the entity's versions recorded.
func diffWorld(t *testing.T) (w *WorldServer, c, plain *Consumer) {
	t.Helper()
	w = testWorld(map[string]*pb.Entity{"a": diffBase()})
	c = NewConsumer(w, &pb.WatchBehavior{Diff: proto.Bool(true)}, nil)
	plain = NewConsumer(w, nil, nil)
	w.bus.Register(c)
	w.bus.Register(plain)
	t.Cleanup(func() { w.bus.Unregister(c); w.bus.Unregister(plain) })
	setHead(w, diffBase())
	return w, c, plain
}

const (
	upd  = pb.EntityChange_EntityChangeUpdated
	repl = pb.EntityChange_EntityChangeReplaced
)

func TestConsumer_Diff(t *testing.T) {
	w, c, plain := diffWorld(t)

	if ev := diffStep(t, c, upd, false); ev.T != repl || !proto.Equal(ev.Entity, diffBase()) {
		t.Fatalf("first send not a replace: %v", ev)
	}
	if ev := diffStep(t, plain, upd, false); ev.T != upd {
		t.Fatalf("non-diff consumer got %v", ev.T)
	}

	moved := diffBase()
	moved.Geo.Latitude = 5
	setHead(w, moved)
	ev := diffStep(t, c, upd, false)
	if ev.T != upd || ev.Entity.Symbol != nil || ev.Entity.Geo.GetLatitude() != 5 || ev.Entity.Lifetime == nil || ev.Entity.Controller == nil {
		t.Fatalf("expected geo-only diff, got %v", ev)
	}
	if ev := diffStep(t, plain, upd, false); ev.T != upd || !proto.Equal(ev.Entity, moved) {
		t.Fatalf("non-diff consumer got %v", ev)
	}

	// nothing changed: still sent, with only id/lifetime/controller
	setHead(w, moved)
	ev = diffStep(t, c, upd, false)
	if ev.T != upd || ev.Entity.Geo != nil || ev.Entity.Symbol != nil || ev.Entity.Lifetime == nil {
		t.Fatalf("expected empty diff, got %v", ev)
	}

	// keepalive: replace
	if ev := diffStep(t, c, upd, true); ev.T != repl || !proto.Equal(ev.Entity, moved) {
		t.Fatalf("keepalive not a replace: %v", ev)
	}

	// removal: replace, so the client drops the symbol
	noSym := diffBase()
	noSym.Geo.Latitude = 5
	noSym.Symbol = nil
	setHead(w, noSym)
	if ev := diffStep(t, c, upd, false); ev.T != repl || !proto.Equal(ev.Entity, noSym) {
		t.Fatalf("removal not a replace: %v", ev)
	}

	// expiry forgets: the next update is a replace again
	if ev := diffStep(t, c, pb.EntityChange_EntityChangeExpired, false); ev.T != pb.EntityChange_EntityChangeExpired {
		t.Fatalf("expiry sent as %v", ev.T)
	}
	if _, ok := c.sent["a"]; ok {
		t.Fatal("expired entity not forgotten")
	}
	if ev := diffStep(t, c, upd, false); ev.T != repl || !proto.Equal(ev.Entity, noSym) {
		t.Fatalf("after expiry not a replace: %v", ev)
	}
}

// Components changed in place, as transformers do, and added ones are in
// the diff.
func TestConsumer_DiffInPlaceAndAdded(t *testing.T) {
	w, c, _ := diffWorld(t)
	diffStep(t, c, upd, false)

	head := w.GetHead("a")
	w.l.Lock()
	head.Geo.Latitude = 7
	w.l.Unlock()
	w.bus.Dirty(context.Background(), "a", head, upd)
	if ev := diffStep(t, c, upd, false); ev.T != upd || ev.Entity.Geo.GetLatitude() != 7 || ev.Entity.Symbol != nil {
		t.Fatalf("in-place change: %v", ev)
	}

	added := proto.Clone(head).(*pb.Entity)
	added.Label = proto.String("x")
	added.Bearing = &pb.BearingComponent{Azimuth: proto.Float64(90)}
	setHead(w, added)
	ev := diffStep(t, c, upd, false)
	if ev.T != upd || ev.Entity.GetLabel() != "x" || ev.Entity.Bearing.GetAzimuth() != 90 || ev.Entity.Geo != nil {
		t.Fatalf("added: %v", ev)
	}

	// a change of a scalar field
	relabeled := proto.Clone(added).(*pb.Entity)
	relabeled.Label = proto.String("y")
	setHead(w, relabeled)
	if ev := diffStep(t, c, upd, false); ev.T != upd || ev.Entity.GetLabel() != "y" || ev.Entity.Bearing != nil {
		t.Fatalf("relabel: %v", ev)
	}
}

// The versions are kept only while a diff consumer is registered.
func TestConsumer_DiffVersionsDropped(t *testing.T) {
	w := testWorld(map[string]*pb.Entity{"a": diffBase()})
	c := NewConsumer(w, &pb.WatchBehavior{Diff: proto.Bool(true)}, nil)
	w.bus.Register(c)
	setHead(w, diffBase())
	if !w.bus.versions.since("a", 0).ok {
		t.Fatal("not tracked with a diff consumer")
	}
	w.bus.Unregister(c)
	w.bus.Unregister(c) // twice: no underflow
	if w.bus.versions.since("a", 0).ok || w.bus.diffWatchers != 0 {
		t.Fatal("versions kept without a diff consumer")
	}
	setHead(w, diffBase())
	if w.bus.versions.since("a", 0).ok {
		t.Fatal("tracked without a diff consumer")
	}
}

// An entity's versions go when it expires, so the table holds at most what
// is in head.
func TestConsumer_DiffVersionsExpire(t *testing.T) {
	w, _, _ := diffWorld(t)
	if !w.bus.versions.since("a", 0).ok {
		t.Fatal("not tracked")
	}
	w.l.Lock()
	es := w.head["a"]
	w.expireEntity(context.Background(), "a", es)
	w.l.Unlock()
	if w.bus.versions.since("a", 0).ok || len(w.bus.versions.entities) != 0 {
		t.Fatal("versions kept after expiry")
	}
}
