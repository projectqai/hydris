package engine

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func lanesReq(from, to time.Time, tl pb.HistoryTimeline, f *pb.EntityFilter) *connect.Request[pb.HistoryLanesRequest] {
	return connect.NewRequest(&pb.HistoryLanesRequest{From: timestamppb.New(from), Until: timestamppb.New(to), Timeline: tl, Filter: f})
}

// small tiles, as the tests span milliseconds
func smallTiles(t *testing.T, sizes ...time.Duration) {
	old := laneTileSizes
	laneTileSizes = nil
	for _, s := range sizes {
		laneTileSizes = append(laneTileSizes, int64(s))
	}
	t.Cleanup(func() { laneTileSizes = old })
}

// drawn is what an answer draws: the lanes alive somewhere in the window, by
// id (a tiled answer may leave out the others, and order them otherwise).
func drawn(r *pb.HistoryLanesResponse) *pb.HistoryLanesResponse {
	r = proto.Clone(r).(*pb.HistoryLanesResponse)
	var byID func(ls []*pb.HistoryLane) []*pb.HistoryLane
	byID = func(ls []*pb.HistoryLane) []*pb.HistoryLane {
		ls = slices.DeleteFunc(ls, func(l *pb.HistoryLane) bool { return len(l.Alive) == 0 })
		slices.SortFunc(ls, func(a, b *pb.HistoryLane) int {
			return strings.Compare(a.EntityId+"\x00"+a.Taxonomy, b.EntityId+"\x00"+b.Taxonomy)
		})
		for _, l := range ls {
			l.Children = byID(l.Children)
		}
		return ls
	}
	r.Lanes = byID(r.Lanes)
	return r
}

// laneDiff names the first lane where two answers differ.
func laneDiff(want, got *pb.HistoryLanesResponse) string {
	for i := range max(len(want.Lanes), len(got.Lanes)) {
		var w, g *pb.HistoryLane
		if i < len(want.Lanes) {
			w = want.Lanes[i]
		}
		if i < len(got.Lanes) {
			g = got.Lanes[i]
		}
		if !proto.Equal(w, g) {
			return fmt.Sprintf("lane %d:\nread   %v\ncached %v", i, w, g)
		}
	}
	return fmt.Sprintf("total %d, %d; next %q, %q", want.Total, got.Total, want.NextPageToken, got.NextPageToken)
}

// Lanes draws from what it keeps as it does reading the window each time:
// over windows that follow now and that scrub back, on both timelines, with
// late rows, expiries, and requests canceled midway; read from the open
// chunk the recorder writes to. (An entity sent again after it expired, by
// a version of a fresh before the expiry, is not: the state of the world
// keeps it expired, as the expiry is fresher, where the lanes take it back;
// see lanesCache.)
func TestLanesCacheAnswersAsRead(t *testing.T) {
	smallTiles(t, time.Millisecond, 5*time.Millisecond, 25*time.Millisecond)
	budget := laneCacheBudget
	laneCacheBudget = 200_000 // so tiles are let go
	t.Cleanup(func() { laneCacheBudget = budget })
	w := recordingWorld(t, "n")
	ctx := context.Background()
	cached := &HistoryServer{w: w}
	read := &HistoryServer{w: w}
	read.lanes.off = true
	rng := rand.New(rand.NewPCG(9, 10))
	filters := []*pb.EntityFilter{
		{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}},
		{Geo: &pb.GeoFilter{}}, // read whole
		nil,
	}
	t0 := time.Now()
	for round := range 60 {
		for range 1 + rng.IntN(30) {
			id := fmt.Sprintf("e%d", rng.IntN(40))
			switch rng.IntN(8) {
			case 0:
				_, _ = w.ExpireEntity(ctx, connect.NewRequest(&pb.ExpireEntityRequest{Id: id}))
			case 1: // happened a while ago: late on the fresh timeline
				pushTo(t, w, withGeo(ver(id, time.Now().Add(-time.Duration(rng.IntN(200))*time.Millisecond), 0), float64(round)))
			case 2:
				e := withGeo(ver(id, time.Now(), time.Duration(1+rng.IntN(50))*time.Millisecond), float64(round))
				e.Label = proto.String(fmt.Sprintf("L%d", rng.IntN(3)))
				pushTo(t, w, e)
			default:
				pushTo(t, w, withGeo(&pb.Entity{Id: id, Classification: &pb.ClassificationComponent{
					Identity: pb.ClassificationIdentity(rng.IntN(4)).Enum(),
				}}, float64(round)))
			}
		}
		time.Sleep(time.Duration(rng.IntN(3)) * time.Millisecond)
		w.history.Flush()
		now := time.Now()
		from, to := now.Add(-150*time.Millisecond), now // follows now
		switch rng.IntN(6) {
		case 0: // scrubbed back
			from = t0.Add(time.Duration(rng.Int64N(int64(now.Sub(t0)) + 1)))
			to = from.Add(time.Duration(1+rng.IntN(100)) * time.Millisecond)
		case 1: // the whole recording
			from = t0.Add(-time.Second)
		}
		for _, tl := range []pb.HistoryTimeline{pb.HistoryTimeline_HistoryTimelineFresh, pb.HistoryTimeline_HistoryTimelineAccepted} {
			f := filters[rng.IntN(len(filters))]
			if rng.IntN(5) == 0 { // canceled midway
				cctx, cancel := context.WithTimeout(ctx, time.Duration(rng.IntN(2000))*time.Microsecond)
				_, _ = cached.Lanes(cctx, lanesReq(from, to, tl, f))
				cancel()
			}
			got, err := cached.Lanes(ctx, lanesReq(from, to, tl, f))
			if err != nil {
				t.Fatal(err)
			}
			want, err := read.Lanes(ctx, lanesReq(from, to, tl, f))
			if err != nil {
				t.Fatal(err)
			}
			if held := cached.lanes.held; held > laneCacheBudget {
				t.Fatalf("round %d: %d bytes held, budget %d", round, held, laneCacheBudget)
			}
			if w, g := drawn(withoutRevived(t, w, want.Msg, to)), drawn(withoutRevived(t, w, got.Msg, to)); !proto.Equal(w, g) {
				dumpLane(t, cached, w, g, tl, from, to)
				t.Fatalf("round %d %v filter %v: %s", round, tl, f, laneDiff(w, g))
			}
		}
	}
	if len(cached.lanes.tiles) == 0 {
		t.Fatal("no tiles kept")
	}
}

// A window of the past, answered from tiles, draws as a read of it, flat and
// by detector, however the tiles cover it and whichever are kept already:
// also with changes sent out of order, and once a late one lands in tiles
// kept.
func TestLanesCachePast(t *testing.T) {
	smallTiles(t, 10*time.Second, time.Minute, 5*time.Minute)
	w := recordingWorld(t, "n")
	base := time.Now().Add(-time.Hour).Truncate(time.Minute)
	rng := rand.New(rand.NewPCG(1, 2))
	person := &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Person{Person: &pb.PersonTaxonomy{}}}
	push := func(i int, fresh time.Time) {
		if rng.IntN(6) == 0 { // a detector, named anew: not a lane
			d := ver([]string{"cam", "ugs"}[rng.IntN(2)], fresh, 0)
			d.Label = proto.String(fmt.Sprintf("det v%d", i))
			pushTo(t, w, d)
			return
		}
		e := ver(fmt.Sprintf("d%d", rng.IntN(30)), fresh, time.Duration(rng.IntN(4))*20*time.Second)
		e.Label = proto.String(fmt.Sprintf("v%d", i))
		e.Detection = &pb.DetectionComponent{DetectorEntityId: proto.String([]string{"cam", "ugs", ""}[rng.IntN(3)])}
		if rng.IntN(2) == 0 {
			e.Classification = &pb.ClassificationComponent{Taxonomy: []*pb.ClassificationTaxonomy{person}}
		}
		pushTo(t, w, withGeo(e, float64(i)))
	}

	// in turn, as a live node sends them, a few late
	freshes := make([]time.Time, 120)
	for i := range freshes {
		freshes[i] = base.Add(time.Duration(rng.IntN(20*60)) * time.Second)
	}
	slices.SortFunc(freshes, time.Time.Compare)
	for i := 0; i < len(freshes)-10; i += 9 {
		freshes[i], freshes[i+7] = freshes[i+7], freshes[i]
	}
	for i, fresh := range freshes {
		push(i, fresh)
	}
	w.history.Flush()

	cached, read := &HistoryServer{w: w}, &HistoryServer{w: w}
	read.lanes.off = true
	lanes := func(h *HistoryServer, from, to time.Time, byDetector bool) *pb.HistoryLanesResponse {
		res, err := h.Lanes(context.Background(), connect.NewRequest(&pb.HistoryLanesRequest{
			From: timestamppb.New(from), Until: timestamppb.New(to), ByDetector: byDetector, Expand: []string{"cam"},
			Filter: &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}},
		}))
		if err != nil {
			t.Fatal(err)
		}
		return drawn(res.Msg)
	}
	named := 0 // detector lanes named as the detector was
	check := func(round int) {
		for i := range 30 {
			a := base.Add(time.Duration(rng.Int64N(int64(22 * time.Minute))))
			b := a.Add(time.Duration(rng.Int64N(int64(15*time.Minute))) + time.Second)
			for _, byDetector := range []bool{false, true} {
				want, got := lanes(read, a, b, byDetector), lanes(cached, a, b, byDetector)
				if !proto.Equal(want, got) {
					t.Fatalf("round %d window %d [%v, %v] by detector %v: %s", round, i, a.Sub(base), b.Sub(base), byDetector, laneDiff(want, got))
				}
				for _, l := range got.Lanes {
					if strings.HasPrefix(l.Label, "det v") {
						named++
					}
				}
			}
		}
	}
	check(0)
	if len(cached.lanes.tiles) == 0 {
		t.Fatal("no tiles kept")
	}
	if named == 0 {
		t.Fatal("no detector lane named as the detector was")
	}
	// late, into what tiles hold
	for i := range 10 {
		push(200+i, base.Add(time.Duration(rng.IntN(20*60))*time.Second))
	}
	w.history.Flush()
	check(1)
}

// A Clear takes away what was kept.
func TestLanesCacheCleared(t *testing.T) {
	smallTiles(t, time.Millisecond, 10*time.Millisecond)
	w := recordingWorld(t, "n")
	h := &HistoryServer{w: w}
	t0 := time.Now()
	pushTo(t, w, withGeo(&pb.Entity{Id: "a"}, 1))
	time.Sleep(30 * time.Millisecond)
	w.history.Flush()
	req := func() *pb.HistoryLanesResponse {
		res, err := h.Lanes(context.Background(), lanesReq(t0.Add(-time.Second), time.Now(), pb.HistoryTimeline_HistoryTimelineAccepted, nil))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg
	}
	if laneByID(req(), "a") == nil {
		t.Fatal("no lane a")
	}
	w.history.Clear()
	w.history.Flush()
	if l := laneByID(req(), "a"); l != nil && len(l.Alive) > 0 && l.Alive[0].From.AsTime().Before(time.Now().Add(-500*time.Millisecond)) {
		t.Fatalf("lane a from before Clear: %v", l)
	}
}

// Over the budget, the tiles used least recently go first, but those near
// now keep a quarter of it.
func TestLanesCacheNearNow(t *testing.T) {
	budget, now := laneCacheBudget, laneNow
	laneCacheBudget = 1000
	laneNow = func() int64 { return 1_000_000 }
	t.Cleanup(func() { laneCacheBudget, laneNow = budget, now })
	near := laneNearNow
	laneNearNow = 1000
	t.Cleanup(func() { laneNearNow = near })

	c := &lanesCache{tiles: map[laneTileKey]*laneTile{}}
	key := func(start int64) laneTileKey {
		return laneTileKey{tl: pb.HistoryTimeline_HistoryTimelineAccepted, start: start, size: 10}
	}
	// near now first, so it is used least recently of all
	c.put(key(999_500), &laneTile{bytes: 200}, 0)
	for i := range 20 {
		c.put(key(int64(i)*10), &laneTile{bytes: 100}, 0)
	}
	if c.tiles[key(999_500)] == nil {
		t.Fatal("near now let go within its share")
	}
	if c.held > laneCacheBudget {
		t.Fatalf("%d held, budget %d", c.held, laneCacheBudget)
	}
	if c.tiles[key(0)] != nil || c.tiles[key(190)] == nil {
		t.Fatal("not the least recently used let go")
	}
}

// A window is covered by the largest tiles that fit, and read where none
// does or past what is readable.
func TestTileCover(t *testing.T) {
	sizes := laneTileSizes
	laneTileSizes = []int64{10, 100}
	t.Cleanup(func() { laneTileSizes = sizes })

	got := fmt.Sprint(tileCover(5, 335, 310))
	if want := "[{5 10 0} {10 20 10} {20 30 10} {30 40 10} {40 50 10} {50 60 10} {60 70 10} {70 80 10} {80 90 10} {90 100 10} {100 200 100} {200 300 100} {300 310 10} {310 335 0}]"; got != want {
		t.Fatalf("cover %s", got)
	}
}

// dumpLane logs, of the first lane two answers differ in, the rows it is made
// of and the tiles kept of it.
func dumpLane(t *testing.T, h *HistoryServer, want, got *pb.HistoryLanesResponse, tl pb.HistoryTimeline, from, to time.Time) {
	t.Helper()
	ivs := func(l *pb.HistoryLane) (s string) {
		if l == nil {
			return "none"
		}
		for _, a := range l.Alive {
			s += fmt.Sprintf("[%d %d] ", a.From.AsTime().UnixNano(), a.Until.AsTime().UnixNano())
		}
		return s
	}
	for _, w := range want.Lanes {
		g := laneByID(got, w.EntityId)
		if proto.Equal(w, g) {
			continue
		}
		t.Logf("%v %s: read %s cached %s", tl, w.EntityId, ivs(w), ivs(g))
		t.Logf("window %d..%d checked %d lates %v", from.UnixNano(), to.UnixNano(), h.lanes.checked, h.lanes.lates)
		h.w.history.ChangesOf(context.Background(), 0, uint64(to.UnixNano()), tl, func(_ string, ev *pb.EntityChangeEvent) bool { //nolint:gosec // after 1970
			if ev.GetEntity().GetId() == w.EntityId {
				at, _, _ := laneChange(ev, tl)
				lt := ev.GetEntity().GetLifetime()
				t.Logf("row %v at %d acc %d from %d fresh %d until %d", ev.T, at, ns(ev.Now), ns(lt.GetFrom()), ns(lt.GetFresh()), ns(lt.GetUntil()))
			}
			return true
		})
		for k, tile := range h.lanes.tiles {
			if k.tl != tl || k.end() < from.UnixNano() || k.start > to.UnixNano() {
				continue
			}
			for _, x := range tile.lanes {
				if x.id == w.EntityId {
					t.Logf("tile %d+%d made %d alive %v", k.start, k.size, tile.made, x.alive)
				}
			}
		}
		return
	}
}

// withoutRevived leaves out the lanes of the entities sent again after they
// expired by a version of a fresh before the expiry (see lanesCache).
func withoutRevived(t *testing.T, w *WorldServer, r *pb.HistoryLanesResponse, to time.Time) *pb.HistoryLanesResponse {
	t.Helper()
	expiredAt := map[string]uint64{}
	revived := map[string]bool{}
	w.history.ChangesOf(context.Background(), 0, uint64(to.UnixNano()), pb.HistoryTimeline_HistoryTimelineAccepted, func(_ string, ev *pb.EntityChangeEvent) bool { //nolint:gosec // after 1970
		id := ev.GetEntity().GetId()
		switch ev.T {
		case pb.EntityChange_EntityChangeExpired:
			expiredAt[id] = ns(ev.Now)
		case pb.EntityChange_EntityChangeUpdated:
			if at, ok := expiredAt[id]; ok {
				if fresh := ns(ev.GetEntity().GetLifetime().GetFresh()); fresh != 0 && fresh <= at {
					revived[id] = true
				}
				delete(expiredAt, id)
			}
		}
		return true
	})
	r = proto.Clone(r).(*pb.HistoryLanesResponse)
	n := len(r.Lanes)
	r.Lanes = slices.DeleteFunc(r.Lanes, func(l *pb.HistoryLane) bool { return revived[l.EntityId] })
	r.Total -= uint32(n - len(r.Lanes)) //nolint:gosec // a count of lanes
	return r
}

// The smallest tiles are made only where no larger fits, at a window's
// edges: never as the parts of a larger one read.
func TestLanesCacheEdgeTiles(t *testing.T) {
	smallTiles(t, time.Millisecond, 5*time.Millisecond, 25*time.Millisecond)
	w := recordingWorld(t, "n")
	h := &HistoryServer{w: w}
	t0 := time.Now()
	for i := range 40 {
		pushTo(t, w, withGeo(&pb.Entity{Id: fmt.Sprintf("e%d", i%7)}, float64(i)))
		time.Sleep(time.Millisecond)
	}
	w.history.Flush()
	time.Sleep(5 * time.Millisecond)
	// edges of 1.7 and 3.7 ms outside the 5 ms tiles: smallest tiles at both
	grid := int64(5 * time.Millisecond)
	base := (t0.UnixNano()/grid + 1) * grid
	from, to := time.Unix(0, base+3300*int64(time.Microsecond)), time.Unix(0, base+5*grid+3700*int64(time.Microsecond))
	if _, err := h.Lanes(context.Background(), lanesReq(from, to, pb.HistoryTimeline_HistoryTimelineFresh, nil)); err != nil {
		t.Fatal(err)
	}
	small, next := laneTileSizes[0], laneTileSizes[1]
	a, b := from.UnixNano(), to.UnixNano()
	inner, outer := (a+next-1)/next*next, b/next*next
	edges := 0
	for k := range h.lanes.tiles {
		if k.size != small {
			continue
		}
		if k.start >= inner && k.end() <= outer {
			t.Fatalf("a smallest tile %d+%d inside the window's larger ones [%d, %d]", k.start, k.size, inner, outer)
		}
		edges++
	}
	if edges == 0 {
		t.Fatalf("no edge tiles kept, %d tiles", len(h.lanes.tiles))
	}
}
