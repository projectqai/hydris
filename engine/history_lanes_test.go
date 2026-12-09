package engine

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func lanesOf(t *testing.T, w *WorldServer, from, to time.Time, tl pb.HistoryTimeline, limit uint32) *pb.HistoryLanesResponse {
	t.Helper()
	w.history.Flush()
	res, err := (&HistoryServer{w: w}).Lanes(context.Background(), connect.NewRequest(&pb.HistoryLanesRequest{
		From: timestamppb.New(from), Until: timestamppb.New(to), Timeline: tl, Limit: limit,
		Filter: &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

func laneByID(r *pb.HistoryLanesResponse, id string) *pb.HistoryLane {
	for _, l := range r.Lanes {
		if l.EntityId == id {
			return l
		}
	}
	return nil
}

// An entity alive, expired and back is two alive intervals; a change
// accepted late lies where it happened as happened, and not before it was
// accepted as known.
func TestHistoryLanes(t *testing.T) {
	w := recordingWorld(t, "n")
	ctx := context.Background()
	t0 := step()
	pushTo(t, w, withGeo(&pb.Entity{Id: "a", Label: proto.String("Alpha")}, 1))
	t1 := step()
	if _, err := w.ExpireEntity(ctx, connect.NewRequest(&pb.ExpireEntityRequest{Id: "a"})); err != nil {
		t.Fatal(err)
	}
	t2 := step()
	pushTo(t, w, withGeo(&pb.Entity{Id: "a", Label: proto.String("Alpha")}, 2))
	// happened at t1, accepted now
	pushTo(t, w, withGeo(ver("late", t1, 0), 3))
	t3 := step()

	for _, tl := range []pb.HistoryTimeline{pb.HistoryTimeline_HistoryTimelineFresh, pb.HistoryTimeline_HistoryTimelineAccepted} {
		r := lanesOf(t, w, t0, t3, tl, 0)
		a := laneByID(r, "a")
		if a == nil || a.Label != "Alpha" || len(a.Alive) != 2 || r.NextPageToken != "" {
			t.Fatalf("%v: lane a %v", tl, a)
		}
		if a.Alive[0].From.AsTime().Before(t0) || a.Alive[0].Until.AsTime().After(t2) || a.Alive[1].From.AsTime().Before(t1) || !a.Alive[1].Until.AsTime().Equal(t3) {
			t.Fatalf("%v: alive %v", tl, a.Alive)
		}
		if len(a.Current) != 2 {
			t.Fatalf("%v: current %v", tl, a.Current)
		}
	}
	// up to t2 the late one happened (from t1), but was not yet known
	fresh := lanesOf(t, w, t0, t2, pb.HistoryTimeline_HistoryTimelineFresh, 0)
	if l := laneByID(fresh, "late"); l == nil || len(l.Alive) != 1 || !l.Alive[0].From.AsTime().Equal(t1) {
		t.Fatalf("as happened: late lane %v", l)
	}
	if l := laneByID(lanesOf(t, w, t0, t2, pb.HistoryTimeline_HistoryTimelineAccepted, 0), "late"); l != nil {
		t.Fatalf("as known: late lane %v", l)
	}
}

func laneIDs(ls []*pb.HistoryLane) string {
	var ids []string
	for _, l := range ls {
		id := l.EntityId
		if id == "" {
			id = l.Taxonomy
		}
		ids = append(ids, id)
	}
	return fmt.Sprint(ids)
}

// Lanes come newest first: the latest alive, then the latest to appear;
// past the limit, the others are on the next page.
func TestHistoryLanesPages(t *testing.T) {
	w := recordingWorld(t, "n")
	ctx := context.Background()
	t0 := step()
	for i := range 5 {
		pushTo(t, w, withGeo(&pb.Entity{Id: fmt.Sprintf("e%d", i)}, float64(i)))
	}
	step()
	// e4 ends first: oldest
	if _, err := w.ExpireEntity(ctx, connect.NewRequest(&pb.ExpireEntityRequest{Id: "e4"})); err != nil {
		t.Fatal(err)
	}
	t1 := step()
	page := func(limit uint32, token string) *pb.HistoryLanesResponse {
		t.Helper()
		w.history.Flush()
		res, err := (&HistoryServer{w: w}).Lanes(ctx, connect.NewRequest(&pb.HistoryLanesRequest{
			From: timestamppb.New(t0), Until: timestamppb.New(t1), Limit: limit, PageToken: token,
			Filter: &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}},
		}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg
	}
	r := page(3, "")
	if laneIDs(r.Lanes) != "[e3 e2 e1]" || r.Total != 5 || r.NextPageToken == "" {
		t.Fatalf("first page %s, total %d, next %q", laneIDs(r.Lanes), r.Total, r.NextPageToken)
	}
	if r = page(3, r.NextPageToken); laneIDs(r.Lanes) != "[e0 e4]" || r.Total != 5 || r.NextPageToken != "" {
		t.Fatalf("second page %s, total %d, next %q", laneIDs(r.Lanes), r.Total, r.NextPageToken)
	}
	if r = page(0, ""); len(r.Lanes) != 5 || r.NextPageToken != "" {
		t.Fatalf("default limit: %s, next %q", laneIDs(r.Lanes), r.NextPageToken)
	}
	if _, err := (&HistoryServer{w: w}).Lanes(ctx, connect.NewRequest(&pb.HistoryLanesRequest{
		From: timestamppb.New(t0), Until: timestamppb.New(t1), PageToken: "!"})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("bad token: %v", err)
	}
}

// Past the interval limit, the shortest gaps close first; current closes
// only within alive.
func TestPruneLane(t *testing.T) {
	ivs := []interval{{0, 10}, {12, 20}, {30, 40}, {41, 50}, {100, 110}}
	if got := fmt.Sprint(closeGaps(ivs, 3, nil)); got != "[[0 20] [30 50] [100 110]]" {
		t.Fatalf("3: %s", got)
	}
	if got := fmt.Sprint(closeGaps(ivs, 1, nil)); got != "[[0 110]]" {
		t.Fatalf("1: %s", got)
	}
	if got := fmt.Sprint(ivs); got != "[[0 10] [12 20] [30 40] [41 50] [100 110]]" {
		t.Fatalf("changed: %s", got)
	}
	// the current gap across alive's (25) is shortest, but stays open
	alive := []interval{{0, 20}, {25, 60}}
	current := []interval{{0, 5}, {15, 20}, {25, 30}, {50, 60}}
	a, c := pruneLane(alive, current, 2)
	if fmt.Sprint(a) != "[[0 20] [25 60]]" || fmt.Sprint(c) != "[[0 20] [25 60]]" {
		t.Fatalf("alive %v current %v", a, c)
	}
	if a, c = pruneLane(alive, current, 0); len(a) != 2 || len(c) != 4 {
		t.Fatalf("no limit: alive %v current %v", a, c)
	}
}

// A lane says what produced it: a detection's detector, a track's tracker.
func TestHistoryLanesDetector(t *testing.T) {
	w := recordingWorld(t, "n")
	t0 := step()
	pushTo(t, w, withGeo(&pb.Entity{Id: "d", Detection: &pb.DetectionComponent{DetectorEntityId: proto.String("cam")},
		Classification: &pb.ClassificationComponent{Taxonomy: []*pb.ClassificationTaxonomy{
			{Confidence: &pb.ClassificationConfidence{Confidence: 0.5}},
			{Kind: &pb.ClassificationTaxonomy_Vehicle{Vehicle: &pb.VehicleTaxonomy{Unmanned: &pb.VehicleTaxonomyUnmanned{},
				Domain: &pb.VehicleTaxonomy_Air{Air: &pb.VehicleTaxonomyAir{}}}}},
		}}}, 1))
	pushTo(t, w, withGeo(&pb.Entity{Id: "k", Track: &pb.TrackComponent{Tracker: proto.String("fuser")}}, 2))
	pushTo(t, w, withGeo(&pb.Entity{Id: "x"}, 3))
	t1 := step()

	r := lanesOf(t, w, t0, t1, pb.HistoryTimeline_HistoryTimelineFresh, 0)
	for id, want := range map[string]string{"d": "cam", "k": "fuser", "x": ""} {
		if l := laneByID(r, id); l == nil || l.DetectorId != want {
			t.Fatalf("lane %s: %v, want detector %q", id, l, want)
		}
	}
	if l := laneByID(r, "d"); l.Taxonomy != "vehicle.unmanned.air" {
		t.Fatalf("lane d taxonomy %q", l.Taxonomy)
	}
}

// By detector, a detector's entities are one lane of it with a lane a
// taxonomy, which holds its entities only when the detector is expanded; the
// limit counts lanes, children_limit each lane's children, with a page of
// the others.
func TestHistoryLanesByDetector(t *testing.T) {
	w := recordingWorld(t, "n")
	t0 := step()
	det := func(id, detector string, kind *pb.ClassificationTaxonomy, identity pb.ClassificationIdentity, v float64) *pb.Entity {
		e := &pb.Entity{Id: id, Detection: &pb.DetectionComponent{DetectorEntityId: proto.String(detector)}}
		c := &pb.ClassificationComponent{Identity: identity.Enum()} //nolint:staticcheck
		if kind != nil {
			c.Taxonomy = []*pb.ClassificationTaxonomy{kind}
		}
		e.Classification = c
		return withGeo(e, v)
	}
	person := &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Person{Person: &pb.PersonTaxonomy{}}}
	unknown := pb.ClassificationIdentity_ClassificationIdentityUnknown
	pushTo(t, w, det("a", "ugs", person, unknown, 1))
	pushTo(t, w, det("b", "ugs", nil, pb.ClassificationIdentity_ClassificationIdentityHostile, 2))
	pushTo(t, w, det("c", "ugs", person, unknown, 3))
	pushTo(t, w, withGeo(&pb.Entity{Id: "x"}, 4))
	pushTo(t, w, det("d", "cam", nil, unknown, 5))
	// the detector itself, not a lane (no geo): its lane is named after it,
	// as it was then, though it is gone now
	pushTo(t, w, &pb.Entity{Id: "ugs", Label: proto.String("UGS North")})
	if _, err := w.ExpireEntity(context.Background(), connect.NewRequest(&pb.ExpireEntityRequest{Id: "ugs"})); err != nil {
		t.Fatal(err)
	}
	t1 := step()

	paged := func(limit, children uint32, token string, expand ...string) *pb.HistoryLanesResponse {
		t.Helper()
		w.history.Flush()
		res, err := (&HistoryServer{w: w}).Lanes(context.Background(), connect.NewRequest(&pb.HistoryLanesRequest{
			From: timestamppb.New(t0), Until: timestamppb.New(t1), Limit: limit, ByDetector: true, Expand: expand,
			ChildrenLimit: children, PageToken: token,
			Filter: &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}},
		}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg
	}
	lanes := func(limit uint32, expand ...string) *pb.HistoryLanesResponse {
		t.Helper()
		return paged(limit, 0, "", expand...)
	}

	// all alive to t1: the latest to appear first
	r := lanes(0)
	if ids := laneIDs(r.Lanes); ids != "[cam x ugs]" || r.NextPageToken != "" || r.Total != 3 {
		t.Fatalf("lanes %v next %q", ids, r.NextPageToken)
	}
	ugs := r.Lanes[2]
	if ugs.Identity != pb.ClassificationIdentity_ClassificationIdentityHostile || len(ugs.Alive) != 1 || ugs.Label != "UGS North" {
		t.Fatalf("ugs lane %v", ugs)
	}
	if r.Lanes[0].Label != "cam" { // no such entity
		t.Fatalf("cam lane label %q", r.Lanes[0].Label)
	}
	// unclassified (b) appeared after person (a)
	if len(ugs.Children) != 2 || ugs.Children[0].Taxonomy != "" || ugs.Children[1].Taxonomy != "person" ||
		ugs.Children[1].DetectorId != "ugs" || len(ugs.Children[1].Children) != 0 || ugs.ChildrenOmitted != 0 {
		t.Fatalf("ugs taxonomies %v", ugs.Children)
	}

	open := lanes(0, "ugs").Lanes[2].Children[1]
	if laneIDs(open.Children) != "[c a]" {
		t.Fatalf("expanded person lane %v", open.Children)
	}

	if r := lanes(2); laneIDs(r.Lanes) != "[cam x]" || r.Total != 3 || r.NextPageToken == "" {
		t.Fatalf("limit 2: %s, next %q", laneIDs(r.Lanes), r.NextPageToken)
	} else if r = paged(2, 0, r.NextPageToken); laneIDs(r.Lanes) != "[ugs]" || r.NextPageToken != "" {
		t.Fatalf("limit 2, page 2: %s, next %q", laneIDs(r.Lanes), r.NextPageToken)
	}

	// one child each, the others a page away
	ugs = paged(0, 1, "", "ugs").Lanes[2]
	if len(ugs.Children) != 1 || ugs.Children[0].Taxonomy != "" || ugs.ChildrenOmitted != 1 || len(ugs.Children[0].Children) != 1 {
		t.Fatalf("children 1: %v", ugs)
	}
	if ugs.Identity != pb.ClassificationIdentity_ClassificationIdentityHostile {
		t.Fatalf("children 1: group identity %v", ugs.Identity)
	}
	r = paged(0, 1, ugs.ChildrenPageToken, "ugs")
	if len(r.Lanes) != 1 || r.Lanes[0].Taxonomy != "person" || r.Total != 2 || r.NextPageToken != "" {
		t.Fatalf("ugs children page: %v", r)
	}
	personLane := r.Lanes[0]
	if laneIDs(personLane.Children) != "[c]" || personLane.ChildrenOmitted != 1 {
		t.Fatalf("person, children 1: %v", personLane)
	}
	if r = paged(0, 1, personLane.ChildrenPageToken, "ugs"); laneIDs(r.Lanes) != "[a]" || r.Total != 2 {
		t.Fatalf("person children page: %v", r)
	}
}

// A detector's lane is named as the detector was in the range when it is a
// lane too, else as it is now, else by its id.
func TestDetectorLabel(t *testing.T) {
	ls := newLanes(0, 10)
	ls.addVersion("cam", "Cam (then)", "", "", 0, laneVersion{at: 1})
	ls.addVersion("radar", "", "", "", 0, laneVersion{at: 1})
	now := map[string]string{"cam": "Cam (now)", "radar": "Radar (now)"}
	head := func(id string) string { return now[id] }
	for id, want := range map[string]string{"cam": "Cam (then)", "radar": "Radar (now)", "ugs": "ugs"} {
		if got := detectorLabel(ls, head, id); got != want {
			t.Fatalf("%s: %q, want %q", id, got, want)
		}
	}
}

// Lanes alive at the end come in order of when they appeared (first_seen,
// their Lifetime.from), not of where the range clips them; past the limit,
// the oldest go first.
func TestHistoryLanesFirstSeen(t *testing.T) {
	w := recordingWorld(t, "n")
	now := time.Now()
	t0 := step()
	for id, ago := range map[string]time.Duration{"a": time.Hour, "b": 30 * time.Minute, "c": 0} {
		e := withGeo(&pb.Entity{Id: id}, 1)
		e.Lifetime = &pb.Lifetime{From: timestamppb.New(now.Add(-ago))}
		pushTo(t, w, e)
	}
	t1 := step()
	r := lanesOf(t, w, t0, t1, pb.HistoryTimeline_HistoryTimelineFresh, 2)
	if laneIDs(r.Lanes) != "[c b]" || r.NextPageToken == "" {
		t.Fatalf("lanes %s next %q", laneIDs(r.Lanes), r.NextPageToken)
	}
	if got := r.Lanes[1].FirstSeen.AsTime(); !got.Equal(now.Add(-30 * time.Minute)) {
		t.Fatalf("b first seen %v, want %v", got, now.Add(-30*time.Minute))
	}
	if !r.Lanes[1].Alive[0].From.AsTime().Equal(t0) {
		t.Fatalf("b alive %v: not clipped to %v", r.Lanes[1].Alive, t0)
	}
}

// A detector that is an entity too is one of its own lane's; one another
// produced is in that one's lane as well. Groups count their entities, and
// an entity kept is sent whatever the limits, its place said.
func TestHistoryLanesDetectorGroups(t *testing.T) {
	w := recordingWorld(t, "n")
	t0 := step()
	det := func(id, detector string, v float64) *pb.Entity {
		return withGeo(&pb.Entity{Id: id, Detection: &pb.DetectionComponent{DetectorEntityId: proto.String(detector)}}, v)
	}
	pushTo(t, w, withGeo(&pb.Entity{Id: "node"}, 1))
	pushTo(t, w, det("cam", "node", 2)) // a detector node produced
	pushTo(t, w, det("d1", "cam", 3))
	pushTo(t, w, det("d2", "cam", 4))
	pushTo(t, w, det("d3", "cam", 5))
	pushTo(t, w, withGeo(&pb.Entity{Id: "x"}, 6))
	t1 := step()

	req := func(m *pb.HistoryLanesRequest) *pb.HistoryLanesResponse {
		t.Helper()
		w.history.Flush()
		m.From, m.Until, m.ByDetector = timestamppb.New(t0), timestamppb.New(t1), true
		m.Filter = &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentGeo)}}
		res, err := (&HistoryServer{w: w}).Lanes(context.Background(), connect.NewRequest(m))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg
	}
	members := func(l *pb.HistoryLane) string {
		var ids []string
		for _, tax := range l.Children {
			for _, e := range tax.Children {
				ids = append(ids, e.EntityId)
			}
		}
		slices.Sort(ids)
		return fmt.Sprint(ids)
	}

	r := req(&pb.HistoryLanesRequest{Expand: []string{"cam", "node"}})
	// each id once at the top: cam and node are groups, not lanes of their own too
	if ids := laneIDs(r.Lanes); ids != "[x cam node]" {
		t.Fatalf("top %s", ids)
	}
	cam, node := r.Lanes[1], r.Lanes[2]
	if members(cam) != "[cam d1 d2 d3]" || cam.Entities != 4 || cam.Children[0].Entities != 4 {
		t.Fatalf("cam group %s, %d entities", members(cam), cam.Entities)
	}
	if members(node) != "[cam node]" || node.Entities != 2 {
		t.Fatalf("node group %s, %d entities", members(node), node.Entities)
	}

	// d1 is kept: past the limit and children_limit, unexpanded, it is sent
	r = req(&pb.HistoryLanesRequest{Limit: 1, ChildrenLimit: 1, Keep: []string{"d1"}})
	if ids := laneIDs(r.Lanes); ids != "[x cam]" || r.NextPageToken == "" {
		t.Fatalf("kept: top %s, next %q", ids, r.NextPageToken)
	}
	tax := r.Lanes[1].Children[0]
	if ids := laneIDs(tax.Children); ids != "[d3 d1]" || tax.ChildrenOmitted != 2 {
		t.Fatalf("kept: cam's lanes %s, %d omitted", ids, tax.ChildrenOmitted)
	}
	if len(r.Kept) != 1 || r.Kept[0].EntityId != "d1" || r.Kept[0].DetectorId != "cam" || r.Kept[0].Taxonomy != "" {
		t.Fatalf("kept places %v", r.Kept)
	}

	// cam is in two lanes
	r = req(&pb.HistoryLanesRequest{Keep: []string{"cam"}})
	if len(r.Kept) != 2 || r.Kept[0].DetectorId != "cam" || r.Kept[1].DetectorId != "node" {
		t.Fatalf("cam places %v", r.Kept)
	}
}
