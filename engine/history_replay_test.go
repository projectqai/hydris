package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A replay sends the world at its start once, then only what changed, each
// change when the replay's clock reaches it, and ends at the present.
func TestReplaySendsChangesPaced(t *testing.T) {
	w := recordingWorld(t, "replaynode")
	base := time.Now().Add(-30 * time.Second)
	at := func(s int) *timestamppb.Timestamp { return timestamppb.New(base.Add(time.Duration(s) * time.Second)) }
	pushTo(t, w, &pb.Entity{Id: "before", Geo: &pb.GeoSpatialComponent{}, Lifetime: &pb.Lifetime{Fresh: at(0)}})
	for i := 1; i <= 3; i++ {
		pushTo(t, w, &pb.Entity{Id: "track1", Label: proto.String("t"), Geo: &pb.GeoSpatialComponent{Latitude: float64(i)}, Lifetime: &pb.Lifetime{Fresh: at(5 * i)}})
	}
	// alive from 6s to 8s; nothing is recorded when it ends
	pushTo(t, w, &pb.Entity{Id: "brief", Geo: &pb.GeoSpatialComponent{}, Lifetime: &pb.Lifetime{Fresh: at(6), Until: at(8)}})
	// not drawn: left out by the filter
	pushTo(t, w, &pb.Entity{Id: "nogeo", Label: proto.String("x"), Lifetime: &pb.Lifetime{Fresh: at(7)}})
	w.history.Flush()

	srv := httptest.NewServer(NewAPIMux(w, nil, nil, nil))
	defer srv.Close()
	hc := _goconnect.NewHistoryServiceClient(srv.Client(), srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := hc.Replay(ctx, connect.NewRequest(&pb.HistoryReplayRequest{
		At:     at(2),
		Speed:  proto.Float64(30), // the 28s to the present in about a second
		Filter: &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	type change struct {
		id  string
		t   pb.EntityChange
		lat float64
	}
	var (
		first   *pb.HistoryReplayResponse
		changes []change
		last    time.Time
		started = time.Now()
		live    bool
	)
	for s.Receive() {
		m := s.Msg()
		if first == nil {
			first = m
			continue
		}
		if live {
			t.Fatal("a response after live")
		}
		if a := m.GetAt().AsTime(); a.Before(last) {
			t.Fatalf("at went back: %v after %v", a, last)
		}
		last = m.GetAt().AsTime()
		if len(m.Entities) > 0 {
			t.Fatal("entities after the first response")
		}
		for _, ev := range m.Changes {
			changes = append(changes, change{ev.Entity.Id, ev.T, ev.Entity.GetGeo().GetLatitude()})
			// sent once the replay's clock passed it
			if f := ev.Entity.GetLifetime().GetFresh(); ev.T == pb.EntityChange_EntityChangeUpdated && f.AsTime().After(last) {
				t.Fatalf("%s at %v sent at %v", ev.Entity.Id, f.AsTime(), last)
			}
		}
		live = m.Live
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if !live {
		t.Fatal("did not end live")
	}
	if d := time.Since(started); d < 500*time.Millisecond {
		t.Fatalf("not paced: done in %v", d)
	}
	if len(first.Entities) != 1 || first.Entities[0].Id != "before" || !first.At.AsTime().Equal(base.Add(2*time.Second)) {
		t.Fatalf("first response: %v", first)
	}
	// a tick is 7.5s of the replay: changes within one are sent as their last
	world := map[string]float64{}
	lat := 0.0
	for _, c := range changes {
		switch {
		case c.id == "nogeo" || c.id == "before":
			t.Fatalf("%s sent as a change", c.id)
		case c.t == pb.EntityChange_EntityChangeUpdated:
			if c.id == "track1" && c.lat < lat {
				t.Fatalf("track1 back to %v after %v", c.lat, lat)
			}
			lat = max(lat, c.lat)
			world[c.id] = c.lat
		default:
			delete(world, c.id)
		}
	}
	if len(world) != 1 || world["track1"] != 3 {
		t.Fatalf("replayed to %v (changes %v), want track1 at 3", world, changes)
	}
}

// A viewer that stops waiting (a scrub, a pause) ends the replay on the
// node: the handler returns while it is pacing, not when it would have
// reached the present.
func TestReplayEndsWhenCancelled(t *testing.T) {
	w := recordingWorld(t, "replaycancel")
	base := time.Now().Add(-60 * time.Second)
	pushTo(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{}, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(base)}})
	pushTo(t, w, &pb.Entity{Id: "a", Geo: &pb.GeoSpatialComponent{Latitude: 1}, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(base.Add(30 * time.Second))}})
	w.history.Flush()

	// the real handler, telling when Replay returned and with what
	returned := make(chan error, 1)
	watch := connect.WithInterceptors(streamWatch(func(proc string, err error) {
		if proc == _goconnect.HistoryServiceReplayProcedure {
			returned <- err
		}
	}))
	mux := http.NewServeMux()
	mux.Handle(_goconnect.NewHistoryServiceHandler(&HistoryServer{w: w}, watch))
	// what the browser speaks: HTTP/1.1 (dev server), HTTP/2 (TLS)
	h1 := httptest.NewServer(mux)
	defer h1.Close()
	h2 := httptest.NewUnstartedServer(mux)
	h2.EnableHTTP2 = true
	h2.StartTLS()
	defer h2.Close()

	for name, srv := range map[string]*httptest.Server{"http1": h1, "http2": h2} {
		t.Run(name, func(t *testing.T) {
			c := srv.Client()
			hc := _goconnect.NewHistoryServiceClient(c, srv.URL)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// at real time the next change is 30s away, the present a minute
			s, err := hc.Replay(ctx, connect.NewRequest(&pb.HistoryReplayRequest{At: timestamppb.New(base), Speed: proto.Float64(1)}))
			if err != nil {
				t.Fatal(err)
			}
			for range 2 { // the world, then a tick: the replay is pacing
				if !s.Receive() {
					t.Fatalf("stream ended: %v", s.Err())
				}
			}
			cancel()
			_ = s.Close()
			select {
			case err := <-returned:
				if !errors.Is(err, context.Canceled) && connect.CodeOf(err) != connect.CodeCanceled {
					t.Fatalf("Replay returned %v, want canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Replay still running after the viewer cancelled")
			}
		})
	}
}

// streamWatch calls done with each streaming handler's procedure and
// result once it returned.
type streamWatch func(proc string, err error)

func (f streamWatch) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc { return next }

func (f streamWatch) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (f streamWatch) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		err := next(ctx, conn)
		f(conn.Spec().Procedure, err)
		return err
	}
}

// With an import beside the recording, a replay sends each entity as the
// recordings' versions merged, as LatestAt does: a change of one recording
// does not take away what another holds.
func TestReplayMergesRecordings(t *testing.T) {
	a, b := recordingWorld(t, "a"), recordingWorld(t, "b")
	base := time.Now().Add(-20 * time.Second)
	pushTo(t, a, withGeo(ver("s", base, time.Hour), 1))
	label := "named by B"
	s := ver("s", base.Add(5*time.Second), time.Hour)
	s.Label = &label
	pushTo(t, b, s)
	pushTo(t, a, withGeo(ver("s", base.Add(10*time.Second), time.Hour), 3))
	importHistoryTo(t, a, exportHistoryOf(t, b))
	a.history.Flush()

	srv := httptest.NewServer(NewAPIMux(a, nil, nil, nil))
	defer srv.Close()
	hc := _goconnect.NewHistoryServiceClient(srv.Client(), srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// 2.5s of the replay a tick: each change in its own
	st, err := hc.Replay(ctx, connect.NewRequest(&pb.HistoryReplayRequest{At: timestamppb.New(base.Add(time.Second)), Speed: proto.Float64(10)}))
	if err != nil {
		t.Fatal(err)
	}
	var seen []*pb.Entity
	for st.Receive() {
		for _, e := range st.Msg().Entities {
			if e.Id == "s" {
				seen = append(seen, e)
			}
		}
		for _, ev := range st.Msg().Changes {
			if ev.Entity.Id == "s" {
				if ev.T != pb.EntityChange_EntityChangeUpdated {
					t.Fatalf("s %v", ev.T)
				}
				seen = append(seen, ev.Entity)
			}
		}
	}
	if err := st.Err(); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 {
		t.Fatalf("s sent %d times, want the start and 2 changes: %v", len(seen), seen)
	}
	for i, want := range []struct {
		lat   float64
		label string
	}{{1, ""}, {1, label}, {3, label}} {
		if e := seen[i]; e.GetGeo() == nil || e.GetGeo().GetLatitude() != want.lat || e.GetLabel() != want.label {
			t.Fatalf("s %d: geo %v label %q, want lat %v label %q", i, e.GetGeo(), e.GetLabel(), want.lat, want.label)
		}
	}
}

// A paused replay (speed 0) is the world at its instant alone: one
// response, then the stream ends. Its entities are capped at the limit,
// and it says so.
func TestReplayPausedIsASnapshot(t *testing.T) {
	w := recordingWorld(t, "replaypaused")
	base := time.Now().Add(-30 * time.Second)
	at := func(s int) *timestamppb.Timestamp { return timestamppb.New(base.Add(time.Duration(s) * time.Second)) }
	for _, id := range []string{"a", "b", "c"} {
		pushTo(t, w, &pb.Entity{Id: id, Geo: &pb.GeoSpatialComponent{}, Lifetime: &pb.Lifetime{Fresh: at(0)}})
	}
	pushTo(t, w, &pb.Entity{Id: "later", Geo: &pb.GeoSpatialComponent{}, Lifetime: &pb.Lifetime{Fresh: at(10)}})
	w.history.Flush()

	srv := httptest.NewServer(NewAPIMux(w, nil, nil, nil))
	defer srv.Close()
	hc := _goconnect.NewHistoryServiceClient(srv.Client(), srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snapshot := func(limit uint32) *pb.HistoryReplayResponse {
		t.Helper()
		s, err := hc.Replay(ctx, connect.NewRequest(&pb.HistoryReplayRequest{
			At: at(2), Speed: proto.Float64(0), Limit: limit,
			Filter: &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}},
		}))
		if err != nil {
			t.Fatal(err)
		}
		var got []*pb.HistoryReplayResponse
		for s.Receive() {
			got = append(got, proto.Clone(s.Msg()).(*pb.HistoryReplayResponse))
		}
		if err := s.Err(); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Live || len(got[0].Changes) != 0 {
			t.Fatalf("a paused replay sent %d responses: %v", len(got), got)
		}
		return got[0]
	}
	all := snapshot(0)
	if len(all.Entities) != 3 || all.Capped || !all.At.AsTime().Equal(base.Add(2*time.Second)) {
		t.Fatalf("snapshot: %v", all)
	}
	capped := snapshot(2)
	if len(capped.Entities) != 2 || !capped.Capped || capped.Entities[0].Id != "a" || capped.Entities[1].Id != "b" {
		t.Fatalf("capped snapshot: %v", capped)
	}
}
