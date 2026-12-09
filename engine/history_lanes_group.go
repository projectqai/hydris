package engine

// What a Lanes answer sends of the lanes folded: in order newest first, a
// page of them, each lane with at most so many children and intervals, as
// the caller asks.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"

	pb "github.com/projectqai/proto/go"
)

// identityRank orders identities most severe first, as the view's
// affiliations do; an unset one ranks last.
func identityRank(i pb.ClassificationIdentity) int {
	switch i {
	case pb.ClassificationIdentity_ClassificationIdentityHostile, pb.ClassificationIdentity_ClassificationIdentitySuspect:
		return 0
	case pb.ClassificationIdentity_ClassificationIdentityUnknown, pb.ClassificationIdentity_ClassificationIdentityPending:
		return 1
	case pb.ClassificationIdentity_ClassificationIdentityNeutral:
		return 2
	case pb.ClassificationIdentity_ClassificationIdentityFriend:
		return 3
	}
	return 4
}

// laneNode is a lane to send: an entity's, a detector's or a taxonomy's.
type laneNode struct {
	head           laneHead
	alive, current []interval // merged, never empty
	// where it is in the order of its siblings: its last alive end, when it
	// appeared (first_seen), and a key apart from theirs
	cursor laneCursor
	kids   []*laneNode
	// its kids are sent with it (an entity's lane has none; a taxonomy's
	// only when its detector is expanded, or it holds one kept)
	showKids bool
	// a group's: how many entities it holds
	entities int
	// it is, or holds, the lane of an entity kept (HistoryLanesRequest.keep)
	kept bool
}

// laneHead is what a lane says but its intervals and children.
type laneHead struct {
	EntityId, Label, DetectorId, Taxonomy string //nolint:revive // as HistoryLane's
	Identity                              pb.ClassificationIdentity
}

// laneCursor is a place in the order newest first.
type laneCursor struct {
	Last  int64  `json:"l"`
	First int64  `json:"f"`
	Key   string `json:"k"`
}

// before reports whether a lane at c comes before one at d.
func (c laneCursor) before(d laneCursor) bool {
	if c.Last != d.Last {
		return c.Last > d.Last
	}
	if c.First != d.First {
		return c.First > d.First
	}
	return c.Key < d.Key
}

// the keys of the lanes: a detector's and an entity's may share an id
func entityKey(id string) string   { return "e" + id }
func detectorKey(id string) string { return "d" + id }
func taxonomyKey(t string) string  { return "t" + t }

func newLaneNode(head laneHead, key string, alive, current []interval, firstSeen int64) *laneNode {
	return &laneNode{head: head, alive: alive, current: current,
		cursor: laneCursor{Last: alive[len(alive)-1][1], First: firstSeen, Key: key}}
}

func sortLanes(ns []*laneNode) {
	sort.Slice(ns, func(i, j int) bool { return ns[i].cursor.before(ns[j].cursor) })
}

// laneGroup is a detector's lane, or one of its taxonomy lanes, as it is
// gathered.
type laneGroup struct {
	identity       pb.ClassificationIdentity
	alive, current []interval
	firstSeen      int64 // its members' earliest
	members        []*laneNode
	kept           bool
}

func (g *laneGroup) add(n *laneNode) {
	if identityRank(n.head.Identity) < identityRank(g.identity) {
		g.identity = n.head.Identity
	}
	g.alive = append(g.alive, n.alive...)
	g.current = append(g.current, n.current...)
	if len(g.members) == 0 || n.cursor.First < g.firstSeen {
		g.firstSeen = n.cursor.First
	}
	g.members = append(g.members, n)
	g.kept = g.kept || n.kept
}

func (g *laneGroup) node(head laneHead, key string, entities int) *laneNode {
	head.Identity = g.identity
	n := newLaneNode(head, key, mergeIntervals(g.alive), mergeIntervals(g.current), g.firstSeen)
	n.entities, n.kept = entities, g.kept
	return n
}

// entityNodes are the lanes of the entities ls folded, finished; those alive
// nowhere in the range are left out. Those of keep are kept.
func (ls *lanes) entityNodes(keep map[string]bool) []*laneNode {
	out := make([]*laneNode, 0, len(ls.order))
	for _, l := range ls.order {
		l.finish(ls.lo, ls.hi)
		if len(l.alive) == 0 {
			continue
		}
		first := l.firstSeen
		if first == 0 {
			first = l.alive[0][0]
		}
		n := newLaneNode(laneHead{EntityId: l.id, Label: l.label, Identity: l.identity,
			DetectorId: l.detector, Taxonomy: l.taxonomy}, entityKey(l.id), l.alive, l.current, first)
		n.kept = keep[l.id]
		out = append(out, n)
	}
	return out
}

// groupedNodes are the lanes by detector: each detector one lane, holding
// a lane a taxonomy of the entities it produced, which shows them when the
// detector is expanded (or holds one kept); a detector that is an entity
// itself is one of its own, and when another produced it, one of that
// one's too. The entities neither produced nor producing are lanes of their
// own. A detector's lane is labeled labelOf(its id).
func groupedNodes(entities []*laneNode, expand map[string]bool, labelOf func(id string) string) []*laneNode {
	type group struct {
		laneGroup
		taxonomies map[string]*laneGroup
		order      []string
	}
	detector := map[string]bool{}
	for _, n := range entities {
		if d := n.head.DetectorId; d != "" {
			detector[d] = true
		}
	}
	groups := map[string]*group{}
	var detectors []string
	join := func(d string, n *laneNode) {
		g := groups[d]
		if g == nil {
			g = &group{taxonomies: map[string]*laneGroup{}}
			groups[d] = g
			detectors = append(detectors, d)
		}
		g.add(n)
		t := g.taxonomies[n.head.Taxonomy]
		if t == nil {
			t = &laneGroup{}
			g.taxonomies[n.head.Taxonomy] = t
			g.order = append(g.order, n.head.Taxonomy)
		}
		t.add(n)
	}
	var tops []*laneNode
	for _, n := range entities {
		id, d := n.head.EntityId, n.head.DetectorId
		if d != "" {
			join(d, n)
		}
		if detector[id] && d != id {
			join(id, n)
		}
		if d == "" && !detector[id] {
			tops = append(tops, n)
		}
	}
	for _, d := range detectors {
		g := groups[d]
		dn := g.node(laneHead{EntityId: d, Label: labelOf(d)}, detectorKey(d), len(g.members))
		dn.showKids = true
		for _, name := range g.order {
			t := g.taxonomies[name]
			tn := t.node(laneHead{DetectorId: d, Taxonomy: name}, taxonomyKey(name), len(t.members))
			tn.kids, tn.showKids = t.members, expand[d] || t.kept
			dn.kids = append(dn.kids, tn)
		}
		tops = append(tops, dn)
	}
	return tops
}

// lanePage is what a page token holds: whose lanes it pages (none: those at
// the top; a detector: its taxonomies; a detector and a taxonomy: its
// entities), and after which of them.
type lanePage struct {
	Detector string     `json:"d,omitempty"`
	Taxonomy *string    `json:"t,omitempty"`
	After    laneCursor `json:"a"`
}

var errPageToken = errors.New("invalid page_token")

func (p lanePage) token() string {
	b, _ := json.Marshal(p) //nolint:errchkjson // of plain fields
	return base64.RawURLEncoding.EncodeToString(b)
}

func parsePageToken(s string) (*lanePage, error) {
	if s == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, errPageToken
	}
	var p lanePage
	if json.Unmarshal(b, &p) != nil || (p.Taxonomy != nil && p.Detector == "") {
		return nil, errPageToken
	}
	return &p, nil
}

// laneLimits are a request's, or the defaults: 0 is none.
type laneLimits struct {
	lanes, children, intervals int
}

// pageOf is the page of ns, sorted, after after (nil: from the first), of
// at most limit lanes, and with them, in their place, those kept that are
// not; and the last of the page but those, when more come after it.
func pageOf(ns []*laneNode, after *laneCursor, limit int) ([]*laneNode, *laneNode) {
	page := ns
	if after != nil {
		page = page[sort.Search(len(page), func(i int) bool { return after.before(page[i].cursor) }):]
	}
	var last *laneNode
	if limit > 0 && len(page) > limit {
		page, last = page[:limit], page[limit-1]
	}
	if len(page) == len(ns) {
		return page, last
	}
	in := make(map[*laneNode]bool, len(page))
	for _, n := range page {
		in[n] = true
	}
	out := append([]*laneNode(nil), page...)
	for _, n := range ns {
		if n.kept && !in[n] {
			out = append(out, n)
		}
	}
	if len(out) > len(page) {
		sortLanes(out)
	}
	return out, last
}

// lane is n as sent: its intervals pruned to the limit, and its newest kids
// up to the limit with the page of the others; parent is where n is, as its
// kids' page token names it.
func (o laneLimits) lane(n *laneNode, parent lanePage) *pb.HistoryLane {
	h := n.head
	alive, current := pruneLane(n.alive, n.current, o.intervals)
	l := &pb.HistoryLane{EntityId: h.EntityId, Label: h.Label, DetectorId: h.DetectorId, Taxonomy: h.Taxonomy,
		Identity: h.Identity, Alive: intervalsPB(alive), Current: intervalsPB(current),
		FirstSeen: ts(uint64(n.cursor.First)), Entities: uint32(n.entities)} //nolint:gosec // after 1970; a count
	if !n.showKids {
		return l
	}
	here := parent
	if here.Detector == "" {
		here.Detector = n.head.EntityId
	} else {
		t := n.head.Taxonomy
		here.Taxonomy = &t
	}
	sortLanes(n.kids)
	kids, last := pageOf(n.kids, nil, o.children)
	l.Children = make([]*pb.HistoryLane, len(kids))
	for i, k := range kids {
		l.Children[i] = o.lane(k, here)
	}
	if last != nil {
		l.ChildrenOmitted = uint32(len(n.kids) - len(kids)) //nolint:gosec // a count of lanes
		here.After = last.cursor
		l.ChildrenPageToken = here.token()
	}
	return l
}

// laneResponse is the page p asks (nil: the first at the top) of tops.
func laneResponse(tops []*laneNode, p *lanePage, o laneLimits) *pb.HistoryLanesResponse {
	var parent lanePage
	var after *laneCursor
	level := tops
	if p != nil {
		parent, after = lanePage{Detector: p.Detector, Taxonomy: p.Taxonomy}, &p.After
		level = childrenAt(tops, p)
	}
	sortLanes(level)
	page, last := pageOf(level, after, o.lanes)
	out := &pb.HistoryLanesResponse{Total: uint32(len(level)), Lanes: make([]*pb.HistoryLane, len(page))} //nolint:gosec // a count of lanes
	for i, n := range page {
		out.Lanes[i] = o.lane(n, parent)
	}
	if last != nil {
		parent.After = last.cursor
		out.NextPageToken = parent.token()
	}
	return out
}

// keptPlaces are where the lanes of the entities of keep are among tops, in
// the order of keep: at the top, or in a detector's taxonomy lane, one place
// each (an entity is in the lane of each detector it is one of).
func keptPlaces(tops []*laneNode, keep []string) []*pb.HistoryLanePlace {
	at := map[string][]*pb.HistoryLanePlace{}
	for _, top := range tops {
		if !top.kept {
			continue
		}
		if top.cursor.Key == entityKey(top.head.EntityId) {
			at[top.head.EntityId] = append(at[top.head.EntityId], &pb.HistoryLanePlace{EntityId: top.head.EntityId})
			continue
		}
		for _, t := range top.kids {
			if !t.kept {
				continue
			}
			for _, e := range t.kids {
				if e.kept {
					at[e.head.EntityId] = append(at[e.head.EntityId], &pb.HistoryLanePlace{EntityId: e.head.EntityId,
						DetectorId: top.head.EntityId, Taxonomy: t.head.Taxonomy})
				}
			}
		}
	}
	var out []*pb.HistoryLanePlace
	seen := map[string]bool{}
	for _, id := range keep {
		if !seen[id] {
			seen[id] = true
			ps := at[id]
			sort.Slice(ps, func(i, j int) bool {
				if ps[i].DetectorId != ps[j].DetectorId {
					return ps[i].DetectorId < ps[j].DetectorId
				}
				return ps[i].Taxonomy < ps[j].Taxonomy
			})
			out = append(out, ps...)
		}
	}
	return out
}

// childrenAt are the lanes p pages: none when they are gone.
func childrenAt(tops []*laneNode, p *lanePage) []*laneNode {
	if p.Detector == "" {
		return tops
	}
	for _, d := range tops {
		if d.cursor.Key != detectorKey(p.Detector) {
			continue
		}
		if p.Taxonomy == nil {
			return d.kids
		}
		for _, t := range d.kids {
			if t.head.Taxonomy == *p.Taxonomy {
				return t.kids
			}
		}
	}
	return nil
}

// closeGaps closes the shortest gaps between ivs (sorted, apart), the
// earlier of equal ones first, until at most k intervals are left (0: all
// are), of the gaps after the intervals i for which may(i) holds (nil: all).
// ivs is not changed.
func closeGaps(ivs []interval, k int, may func(i int) bool) []interval {
	if k <= 0 || len(ivs) <= k {
		return ivs
	}
	gaps := make([]int, 0, len(ivs)-1)
	for i := range len(ivs) - 1 {
		if may == nil || may(i) {
			gaps = append(gaps, i)
		}
	}
	gap := func(i int) int64 { return ivs[i+1][0] - ivs[i][1] }
	sort.Slice(gaps, func(a, b int) bool {
		if ga, gb := gap(gaps[a]), gap(gaps[b]); ga != gb {
			return ga < gb
		}
		return gaps[a] < gaps[b]
	})
	closed := make([]bool, len(ivs))
	n := len(ivs)
	for _, g := range gaps {
		if n <= k {
			break
		}
		closed[g] = true
		n--
	}
	out := make([]interval, 0, n)
	for i, iv := range ivs {
		if i > 0 && closed[i-1] {
			out[len(out)-1][1] = iv[1]
		} else {
			out = append(out, iv)
		}
	}
	return out
}

// pruneLane is alive and current with at most k intervals each, their
// shortest gaps closed: current's only within one interval of alive, so it
// stays within alive (each interval of alive holding current needs no more
// than one of it).
func pruneLane(alive, current []interval, k int) ([]interval, []interval) {
	alive = closeGaps(alive, k, nil)
	if k <= 0 || len(current) <= k {
		return alive, current
	}
	in := func(t int64) int {
		i := sort.Search(len(alive), func(i int) bool { return alive[i][1] >= t })
		if i < len(alive) && alive[i][0] <= t {
			return i
		}
		return -1
	}
	current = closeGaps(current, k, func(i int) bool {
		a := in(current[i][0])
		return a >= 0 && a == in(current[i+1][0])
	})
	// what lay outside alive, which a lane never has
	return alive, closeGaps(current, k, nil)
}
