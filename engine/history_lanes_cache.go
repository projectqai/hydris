package engine

// The lanes cache: lanes folded over aligned spans of time (tiles), kept
// between requests. A view polls a window that follows now, zooms and pans
// over the past; reading every change in the window again for each answer
// took seconds for a day of a busy recording. A window is answered from the
// tiles that cover it, the largest that fit, and only what is left at its
// edges, and what the recorder has not yet made readable, is read.
//
// The lanes of [a, c] are those of [a, b] and of [b, c] joined: each span
// begins with the state at its start, as a window does, so a version open at
// b ends the first at b and begins the second there, and the two intervals
// touch and are one. A version begins at its from, which may lie before the
// span: a tile keeps that part apart, for the window it joins. What a tiled
// answer draws is what a read of the window draws; a lane alive nowhere in
// it may be there or not, and lanes may come in another order.
//
// A tile is made only of what is readable: it ends by where every row the
// recorder accepted is (Layout.Accepted). Later rows are accepted later, so
// they change no tile on the accepted timeline; on the fresh timeline a late
// one lies where it happened. Each request first reads the rows accepted
// since the last for where they lie, and lets go of every fresh tile that
// reaches there. Tiles are of one layout: a Clear, a recording added or
// deleted, lets go of them all.
//
// The state at a tile's start is the state of the world then (LatestAt),
// where the newer fresh wins. A version accepted after its entity expired but
// of a fresh before the expiry (late, or sent as it expired) loses to the
// expiry there, so the entity stays expired from the next tile on, where a
// read of the whole window takes it back from that row on.
//
// One budget, relative to the memory this process may use, holds them all.
// A quarter of it is kept for the tiles near now, which a view that follows
// now polls; past that, the tiles used least recently go first.

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"
	"unsafe"

	"github.com/projectqai/hydris/engine/history"
	"github.com/projectqai/hydris/pkg/sysmem"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// vars, which tests make small
var (
	// laneTileSizes are the spans tiles are made of, smallest first, each a
	// multiple of the one before; a tile starts at a multiple of its size.
	// The smallest is made only at a window's edges, where no larger fits,
	// and never as a part of the next: a window following now reads no more
	// than it at each edge, without every tile kept as that many more.
	laneTileSizes = []int64{
		int64(10 * time.Second),
		int64(time.Minute), int64(10 * time.Minute), int64(time.Hour),
		int64(6 * time.Hour), int64(24 * time.Hour),
	}
	// laneCacheBudget is how many bytes the tiles kept may take.
	laneCacheBudget = laneBudgetOf(sysmem.Total())
	// laneNearNow: a tile that ends this close to now is near now.
	laneNearNow = int64(24 * time.Hour)
	// laneNow is now, in ns.
	laneNow = func() int64 { return time.Now().UnixNano() }
)

// laneNearShare: the tiles near now keep at least 1/laneNearShare of the
// budget.
const laneNearShare = 4

// laneBudgetOf is the budget for a process that may use mem bytes: a 32nd,
// at least 32 MB; 256 MB when mem is unknown.
func laneBudgetOf(mem uint64) int64 {
	if mem == 0 {
		return 256 << 20
	}
	return max(int64(mem/32), 32<<20) //nolint:gosec // a 32nd fits
}

// laneReader reads the changes a lane is made of.
type laneReader struct {
	r     *history.Recorder
	tl    pb.HistoryTimeline
	whole func(protowire.Number) bool // nil: all
	match func(*pb.Entity, history.Fields) bool
	// other, when set, is called with each change of an entity that does
	// not match (its id and label are read), and whether it expired
	other func(e *pb.Entity, expired bool)
}

// read calls f for each matching change in [from, to] on rd.tl, in time
// order, until f returns false or ctx ends.
func (rd laneReader) read(ctx context.Context, from, to int64, f func(ev *pb.EntityChangeEvent, at int64, expired bool) bool) {
	rd.readOn(ctx, rd.tl, from, to, f)
}

// readOn is read of the changes in [from, to] on tl, each placed on rd.tl.
func (rd laneReader) readOn(ctx context.Context, tl pb.HistoryTimeline, from, to int64, f func(ev *pb.EntityChangeEvent, at int64, expired bool) bool) {
	if to < from {
		return
	}
	rd.r.ChangesSomeOf(ctx, uint64(from), uint64(to), tl, rd.whole, func(_ string, ev *pb.EntityChangeEvent, present history.Fields) bool { //nolint:gosec // ns after 1970
		if ctx.Err() != nil {
			return false
		}
		e := ev.GetEntity()
		if e == nil {
			return true
		}
		if !rd.match(e, present) {
			if rd.other != nil {
				rd.other(e, ev.T == pb.EntityChange_EntityChangeExpired)
			}
			return true
		}
		at, expired, ok := laneChange(ev, rd.tl)
		if !ok {
			return true
		}
		return f(ev, at, expired)
	})
}

// laneCacheKey: tiles are kept per filter and timeline (and what decides
// which fields are read follows from the filter).
func laneCacheKey(tl pb.HistoryTimeline, filter *pb.EntityFilter) (string, bool) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(filter)
	if err != nil {
		return "", false
	}
	return string(rune(tl)) + string(b), true
}

// tileLane is one entity's lane within a tile: what laneBuilder holds once
// finished.
type tileLane struct {
	id, label, detector, taxonomy string
	identity                      pb.ClassificationIdentity
	firstSeen                     int64 // 0: no version in the tile
	alive, current                []interval
	// what reaches back before the tile, unclipped (laneBuilder.beforeAlive)
	beforeAlive, beforeCurrent []interval
}

type laneTile struct {
	lanes []tileLane
	end   *laneSeed // what is open at its end
	// the labels of the entities not lanes, as lanes.labelBase and labels
	labelBase, labels map[string]string
	bytes             int64
	used              uint64
	made              uint64 // of the rows accepted until then
}

type laneTileKey struct {
	filter      string // laneCacheKey
	tl          pb.HistoryTimeline
	start, size int64
}

func (k laneTileKey) end() int64 { return k.start + k.size }

// lateMark: the rows accepted until upTo, read for where they lie, had a
// late one at at (on the fresh timeline).
type lateMark struct {
	upTo uint64
	at   int64
}

// laneLateMarks is how many lateMarks are kept, for a tile made while a
// later one was read.
const laneLateMarks = 256

type lanesCache struct {
	off bool // read each time (tests compare with it)

	// one request at a time reads the rows accepted since the last
	sync sync.Mutex

	mu      sync.Mutex
	tiles   map[laneTileKey]*laneTile
	held    int64
	clock   uint64
	layout  history.Layout // what the tiles are of (Gen, Recordings, Local)
	checked uint64         // rows accepted until then are read for late ones
	lates   []lateMark
}

func sameLayout(a, b history.Layout) bool {
	return a.Gen == b.Gen && a.Recordings == b.Recordings && a.Local == b.Local
}

// catchUp reads the rows accepted since the last request for where they lie,
// and lets go of the fresh tiles a late one reaches; it returns until when
// the rows are read, which a tile made now may end by.
func (c *lanesCache) catchUp(ctx context.Context, r *history.Recorder, lay history.Layout) (uint64, error) {
	c.sync.Lock()
	defer c.sync.Unlock()
	upTo := lay.Accepted
	if lay.Local == "" {
		upTo = uint64(laneNow()) //nolint:gosec // nothing is written: all of it is readable
	}

	c.mu.Lock()
	if !sameLayout(c.layout, lay) {
		c.tiles, c.held, c.lates = map[laneTileKey]*laneTile{}, 0, nil
		c.layout, c.checked = lay, upTo
	}
	from := c.checked
	c.mu.Unlock()
	if lay.Local == "" || upTo <= from {
		return max(from, upTo), nil
	}

	// where on the fresh timeline the rows accepted since lie: the earliest
	late := int64(math.MaxInt64)
	rd := laneReader{r: r, tl: history.Fresh, whole: laneFields.Has, match: func(*pb.Entity, history.Fields) bool { return true }}
	rd.readOn(ctx, history.Accepted, int64(from)+1, int64(upTo), func(_ *pb.EntityChangeEvent, at int64, _ bool) bool { //nolint:gosec // ns until 2262
		late = min(late, at)
		return true
	})
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if late != math.MaxInt64 {
		for k, t := range c.tiles {
			if k.tl == history.Fresh && k.end() >= late {
				delete(c.tiles, k)
				c.held -= t.bytes
			}
		}
		c.lates = append(c.lates, lateMark{upTo: upTo, at: late})
		if n := len(c.lates); n > laneLateMarks {
			c.lates = c.lates[n-laneLateMarks:]
		}
	}
	c.checked = upTo
	return upTo, nil
}

func (c *lanesCache) get(k laneTileKey) *laneTile {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.tiles[k]
	if t != nil {
		c.clock++
		t.used = c.clock
	}
	return t
}

// put keeps t, a tile of k made of the rows accepted until made, unless a
// late row read since reaches it; then it lets go of what is over the budget.
func (c *lanesCache) put(k laneTileKey, t *laneTile, made uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tiles == nil || t.bytes > laneCacheBudget/laneNearShare {
		return
	}
	if k.tl == history.Fresh && made < c.checked {
		if len(c.lates) == laneLateMarks && c.lates[0].upTo > made {
			return // marks of that time are let go: cannot tell
		}
		for _, m := range c.lates {
			if m.upTo > made && k.end() >= m.at {
				return
			}
		}
	}
	if old := c.tiles[k]; old != nil {
		c.held -= old.bytes
	}
	c.clock++
	t.used, t.made = c.clock, made
	c.tiles[k] = t
	c.held += t.bytes
	c.evict()
}

// evict lets go of the tiles used least recently until the budget holds
// them, those near now only once they take more than their share.
func (c *lanesCache) evict() {
	for c.held > laneCacheBudget {
		near := laneNow() - laneNearNow
		var nearHeld int64
		for k, t := range c.tiles {
			if k.end() >= near {
				nearHeld += t.bytes
			}
		}
		spareNear := nearHeld <= laneCacheBudget/laneNearShare
		var victim laneTileKey
		var v *laneTile
		for k, t := range c.tiles {
			if spareNear && k.end() >= near {
				continue
			}
			if v == nil || t.used < v.used {
				victim, v = k, t
			}
		}
		if v == nil { // all near now, within their share: the oldest of them
			for k, t := range c.tiles {
				if v == nil || t.used < v.used {
					victim, v = k, t
				}
			}
		}
		delete(c.tiles, victim)
		c.held -= v.bytes
	}
}

// laneSpan is a part of a window: a tile of size, or read as it is (size 0).
type laneSpan struct{ from, to, size int64 }

// tileCover covers [from, to) with the largest tiles that fit, those ending
// after safe read as they are, as is what no tile fits at the edges.
func tileCover(from, to, safe int64) []laneSpan {
	var out []laneSpan
	direct := func(a, b int64) {
		if n := len(out); n > 0 && out[n-1].size == 0 && out[n-1].to == a {
			out[n-1].to = b
			return
		}
		out = append(out, laneSpan{a, b, 0})
	}
	for t := from; t < to; {
		size := int64(0)
		for _, s := range laneTileSizes {
			if t%s == 0 && t+s <= to && t+s <= safe {
				size = s
			}
		}
		if size == 0 {
			// to the next start of the smallest tile, or the end
			small := laneTileSizes[0]
			next := min(to, (t/small+1)*small)
			direct(t, next)
			t = next
			continue
		}
		out = append(out, laneSpan{t, t + size, size})
		t += size
	}
	return out
}

func newLanes(a, b int64) *lanes {
	return &lanes{lo: a, hi: b, byID: map[string]*laneBuilder{}}
}

// openVersion is a version open where a span ends, with what the entity had
// then, as the next span begins with it.
type openVersion struct {
	id, label, detector, taxonomy string
	identity                      pb.ClassificationIdentity
	v                             laneVersion
}

// laneSeed is the state at an instant as the lanes fold it: the versions open
// there, in the order of the state of the world (by id), and the labels of
// the entities alive there that are not lanes (not to be changed: tiles
// share it).
type laneSeed struct {
	open   []openVersion
	labels map[string]string
}

// openAt is what ls holds open at c, before it is finished.
func openAt(ls *lanes, c int64) *laneSeed {
	s := &laneSeed{}
	for _, l := range ls.order {
		// one whose until has passed draws nothing after
		if l.prev != nil && (l.prev.until == 0 || l.prev.until > c) {
			s.open = append(s.open, openVersion{id: l.id, label: l.lastLabel, detector: l.lastDetector,
				taxonomy: l.lastTaxonomy, identity: l.lastIdentity, v: *l.prev})
		}
	}
	sort.Slice(s.open, func(i, j int) bool { return s.open[i].id < s.open[j].id })
	s.labels = ls.labelBase
	if len(ls.labels) > 0 || len(ls.gone) > 0 {
		s.labels = make(map[string]string, len(ls.labelBase)+len(ls.labels))
		for id, label := range ls.labelBase {
			s.labels[id] = label
		}
		for id, label := range ls.labels {
			s.labels[id] = label
		}
		for id := range ls.gone {
			delete(s.labels, id)
		}
	}
	return s
}

// seededLanes begins lanes over [a, b] with what seed holds open.
func seededLanes(seed *laneSeed, a, b int64) *lanes {
	ls := newLanes(a, b)
	ls.labelBase = seed.labels
	for _, o := range seed.open {
		v := o.v
		v.at = a
		ls.addVersion(o.id, o.label, o.detector, o.taxonomy, o.identity, v)
	}
	return ls
}

// tileOf is ls, folded over [ls.lo, ls.hi], as a tile.
func tileOf(ls *lanes) *laneTile {
	t := &laneTile{lanes: make([]tileLane, 0, len(ls.order)), end: openAt(ls, ls.hi), labelBase: ls.labelBase, labels: ls.labels}
	// the base is the seed's, held by the tile it is the end of
	for id, label := range ls.labels {
		t.bytes += laneLabelBytes + int64(len(id)+len(label))
	}
	if len(t.end.labels) > 0 && len(ls.labels)+len(ls.gone) > 0 {
		t.bytes += int64(len(t.end.labels)) * laneLabelBytes
	}
	for _, o := range t.end.open {
		t.bytes += int64(unsafe.Sizeof(o)) + int64(len(o.id)+len(o.label)+len(o.detector)+len(o.taxonomy))
	}
	for _, l := range ls.order {
		// one alive nowhere in it is kept too: its label and identity are a
		// window's that it begins
		l.finish(ls.lo, ls.hi)
		label := l.label
		if label == l.id {
			label = "" // none seen in the span
		}
		before, beforeCur := mergeIntervals(l.beforeAlive), mergeIntervals(l.beforeCurrent)
		t.lanes = append(t.lanes, tileLane{id: l.id, label: label, detector: l.detector, taxonomy: l.taxonomy,
			identity: l.identity, firstSeen: l.firstSeen, alive: l.alive, current: l.current, beforeAlive: before, beforeCurrent: beforeCur})
		t.bytes += int64(unsafe.Sizeof(tileLane{})) + int64(len(l.id)+len(l.label)+len(l.detector)+len(l.taxonomy)) +
			int64(len(l.alive)+len(l.current)+len(before)+len(beforeCur))*int64(unsafe.Sizeof(interval{}))
	}
	return t
}

// foldBounds folds [bounds[0], bounds[n]] in one read into a tile each of
// [bounds[i], bounds[i+1]], each beginning with what the fold holds open
// there. The first begins with seed, or when nil, with the state of the world
// then: what is costly, a keyframe and every change from it read, so a span
// next to a tile begins with the tile's end.
func foldBounds(ctx context.Context, rd laneReader, match func(*pb.Entity) bool, bounds []int64, seed *laneSeed) ([]*laneTile, error) {
	a, b := bounds[0], bounds[len(bounds)-1]
	var ls *lanes
	if seed != nil {
		ls = seededLanes(seed, a, bounds[1])
	} else {
		start, _, err := rd.r.LatestAt(ctx, uint64(a), rd.tl) //nolint:gosec // after 1970
		if err != nil {
			return nil, err
		}
		ls = newLanes(a, bounds[1])
		for _, e := range start {
			if match(e) {
				ls.add(e, a, false)
			} else {
				ls.noteLabel(e.GetId(), e.GetLabel())
			}
		}
	}
	rd.other = func(e *pb.Entity, expired bool) { ls.noteOther(e, expired) }
	next := 2
	var out []*laneTile
	// ends the piece at ls.hi and begins the next with what is open there
	cut := func() {
		t := tileOf(ls)
		out = append(out, t)
		ls = seededLanes(t.end, ls.hi, bounds[next])
		next++
	}
	rd.read(ctx, a, b, func(ev *pb.EntityChangeEvent, at int64, expired bool) bool {
		for at > ls.hi && ls.hi < b {
			cut()
		}
		ls.add(ev.GetEntity(), at, expired)
		return true
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for ls.hi < b {
		cut()
	}
	return append(out, tileOf(ls)), nil
}

// foldSpan folds the lanes of the matching entities over [a, b], beginning
// with seed (see foldBounds).
func foldSpan(ctx context.Context, rd laneReader, match func(*pb.Entity) bool, a, b int64, seed *laneSeed) (*laneTile, error) {
	tiles, err := foldBounds(ctx, rd, match, []int64{a, b}, seed)
	if err != nil {
		return nil, err
	}
	return tiles[0], nil
}

// foldCut folds [a, b] in one read into a tile each size of it (see
// foldBounds).
func foldCut(ctx context.Context, rd laneReader, match func(*pb.Entity) bool, a, b, size int64, seed *laneSeed) ([]*laneTile, error) {
	bounds := []int64{a}
	for t := a + size; t < b; t += size {
		bounds = append(bounds, t)
	}
	return foldBounds(ctx, rd, match, append(bounds, b), seed)
}

// composeTile joins the tiles that cover [a, b], in order, into one of it.
func composeTile(parts []*laneTile, a, b int64) *laneTile {
	ls := newLanes(a, b)
	for _, p := range parts {
		ls.joinLabels(p)
		for i := range p.lanes {
			ls.join(&p.lanes[i])
		}
	}
	t := tileOf(ls)
	t.end = parts[len(parts)-1].end
	return t
}

// tileReader makes and keeps the tiles of one request.
type tileReader struct {
	c     *lanesCache
	rd    laneReader
	match func(*pb.Entity) bool
	key   string
	made  uint64 // rows accepted until then are readable
}

func (tr tileReader) k(start, size int64) laneTileKey {
	return laneTileKey{filter: tr.key, tl: tr.rd.tl, start: start, size: size}
}

func (tr tileReader) put(start, size int64, t *laneTile) { tr.c.put(tr.k(start, size), t, tr.made) }

// seedAt is the end of a tile kept that ends at t, nil when none.
func (tr tileReader) seedAt(t int64) *laneSeed {
	for _, s := range laneTileSizes {
		if tile := tr.c.get(tr.k(t-s, s)); tile != nil {
			return tile.end
		}
	}
	return nil
}

func smaller(size int64) int64 {
	for i, s := range laneTileSizes {
		if s == size && i > 0 {
			return laneTileSizes[i-1]
		}
	}
	return 0
}

// kept is the tile of size at start when kept, or made of smaller ones kept;
// nil when neither.
func (tr tileReader) kept(start, size int64) *laneTile {
	if t := tr.c.get(tr.k(start, size)); t != nil {
		return t
	}
	child := smaller(size)
	if child == 0 {
		return nil
	}
	parts := make([]*laneTile, size/child)
	for i := range parts {
		if parts[i] = tr.kept(start+int64(i)*child, child); parts[i] == nil {
			return nil
		}
	}
	t := composeTile(parts, start, start+size)
	tr.put(start, size, t)
	return t
}

// tile is the tile of size at start: kept, made of smaller ones kept, or
// read, beginning with seed (else the end of a tile kept before it). With
// most of the smaller ones kept, only the others are read; else one read
// makes it and the smaller ones, kept as well, so that zooming in reads
// nothing again.
func (tr tileReader) tile(ctx context.Context, start, size int64, seed *laneSeed) (*laneTile, error) {
	if t := tr.kept(start, size); t != nil {
		return t, nil
	}
	if seed == nil {
		seed = tr.seedAt(start)
	}
	child := smaller(size)
	if child == laneTileSizes[0] {
		child = 0 // edge tiles only: read whole
	}
	if child == 0 {
		t, err := foldSpan(ctx, tr.rd, tr.match, start, start+size, seed)
		if err == nil {
			tr.put(start, size, t)
		}
		return t, err
	}
	n := int(size / child)
	parts := make([]*laneTile, n)
	have := 0
	for i := range parts {
		if parts[i] = tr.kept(start+int64(i)*child, child); parts[i] != nil {
			have++
		}
	}
	if 2*have >= n {
		prev := seed
		for i := range parts {
			if parts[i] == nil {
				var err error
				if parts[i], err = tr.tile(ctx, start+int64(i)*child, child, prev); err != nil {
					return nil, err
				}
			}
			prev = parts[i].end
		}
	} else {
		var err error
		if parts, err = foldCut(ctx, tr.rd, tr.match, start, start+size, child, seed); err != nil {
			return nil, err
		}
		for i, p := range parts {
			tr.put(start+int64(i)*child, child, p)
		}
	}
	t := composeTile(parts, start, start+size)
	tr.put(start, size, t)
	return t, nil
}

// edge reads [a, b], a window's part no tile fits, beginning with seed; at
// the window's start, with the end of a tile kept that ends at the start of
// the smallest tile under a, else of the next size's (read no more than one
// of those), folded on to a, else the state of the world at a.
func (tr tileReader) edge(ctx context.Context, a, b int64, seed *laneSeed) (*laneTile, error) {
	if seed == nil {
		seed = tr.seedAt(a)
	}
	if seed == nil {
		for _, size := range laneTileSizes[:min(2, len(laneTileSizes))] {
			floor := a - a%size
			if floor == a {
				continue
			}
			if s := tr.seedAt(floor); s != nil {
				pieces, err := foldBounds(ctx, tr.rd, tr.match, []int64{floor, a, b}, s)
				if err != nil {
					return nil, err
				}
				return pieces[1], nil
			}
		}
	}
	return foldSpan(ctx, tr.rd, tr.match, a, b, seed)
}

// fold fills ls, an empty lanes over [from, to], from the tiles that cover
// it, making and keeping those not kept, and reading the rest, each span
// beginning with the end of the one before.
func (c *lanesCache) fold(ctx context.Context, rd laneReader, filter *pb.EntityFilter, match func(*pb.Entity) bool, from, to int64, ls *lanes) (ok bool, err error) {
	lay := rd.r.Layout()
	key, keyed := laneCacheKey(rd.tl, filter)
	if c.off || !lay.Recovered || !keyed {
		return false, nil
	}
	made, err := c.catchUp(ctx, rd.r, lay)
	if err != nil {
		return true, err
	}
	tr := tileReader{c: c, rd: rd, match: match, key: key, made: made}
	var prev *laneSeed
	for _, s := range tileCover(from, to, int64(min(made, math.MaxInt64))) { //nolint:gosec // checked
		var t *laneTile
		if s.size != 0 {
			t, err = tr.tile(ctx, s.from, s.size, prev)
		} else {
			t, err = tr.edge(ctx, s.from, s.to, prev)
		}
		if err != nil {
			return true, err
		}
		prev = t.end
		ls.joinLabels(t)
		for i := range t.lanes {
			ls.join(&t.lanes[i])
		}
	}
	return true, nil
}

// join adds a span's lane of an entity to ls: its intervals, and its label,
// detector, taxonomy and identity when it has them, as later spans' win.
func (ls *lanes) join(t *tileLane) {
	l := ls.byID[t.id]
	if l == nil {
		l = &laneBuilder{id: t.id, label: t.id}
		ls.byID[t.id] = l
		ls.order = append(ls.order, l)
	}
	if t.label != "" {
		l.label = t.label
	}
	if t.detector != "" {
		l.detector = t.detector
	}
	if t.taxonomy != "" {
		l.taxonomy = t.taxonomy
	}
	if t.identity != pb.ClassificationIdentity_ClassificationIdentityInvalid { //nolint:staticcheck
		l.identity = t.identity
	}
	if t.firstSeen != 0 {
		l.firstSeen = t.firstSeen
	}
	l.alive = append(l.alive, t.alive...)
	l.current = append(l.current, t.current...)
	// what began before the tile, from the window's start on, and what
	// reaches before that still, for a tile that joins these
	for _, iv := range t.beforeAlive {
		l.alive = addInterval(l.alive, iv[0], iv[1], ls.lo, ls.hi)
		if iv[0] < ls.lo {
			l.beforeAlive = append(l.beforeAlive, interval{iv[0], min(iv[1], ls.lo)})
		}
	}
	for _, iv := range t.beforeCurrent {
		l.current = addInterval(l.current, iv[0], iv[1], ls.lo, ls.hi)
		if iv[0] < ls.lo {
			l.beforeCurrent = append(l.beforeCurrent, interval{iv[0], min(iv[1], ls.lo)})
		}
	}
}
