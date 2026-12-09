package engine

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The limits of a Lanes answer when the request sets none.
const (
	defaultLanes         = 500
	defaultLaneChildren  = 100
	defaultLaneIntervals = 1000
)

func orDefault(v uint32, d int) int {
	if v == 0 {
		return d
	}
	return int(v)
}

// laneVersion is one version of an entity's lifetime, in ns; 0 is unset.
type laneVersion struct {
	at, from, fresh, stale, until int64
	expired                       bool
}

func laneVersionOf(e *pb.Entity, at int64, expired bool) laneVersion {
	lt := e.GetLifetime()
	i := func(n uint64) int64 { return int64(n) } //nolint:gosec // ns until 2262
	return laneVersion{at: at, from: i(ns(lt.GetFrom())), fresh: i(ns(lt.GetFresh())),
		stale: i(ns(lt.GetStale())), until: i(ns(lt.GetUntil())), expired: expired}
}

func (v laneVersion) freshOf() int64 {
	if v.fresh != 0 {
		return v.fresh
	}
	return v.at
}

func (v laneVersion) startOf() int64 {
	f := v.freshOf()
	if v.from != 0 {
		return min(v.from, f)
	}
	return f
}

type interval [2]int64

// laneGap: intervals this close are one
const laneGap = int64(time.Millisecond)

// addInterval appends [a, b] clipped to [lo, hi], extending the last
// interval when it touches it.
func addInterval(out []interval, a, b, lo, hi int64) []interval {
	a, b = max(a, lo), min(b, hi)
	if b <= a {
		return out
	}
	if n := len(out); n > 0 && a >= out[n-1][0] && a <= out[n-1][1]+laneGap {
		out[n-1][1] = max(out[n-1][1], b)
		return out
	}
	return append(out, interval{a, b})
}

// mergeIntervals sorts and joins overlapping intervals.
func mergeIntervals(in []interval) []interval {
	sort.Slice(in, func(i, j int) bool { return in[i][0] < in[j][0] })
	var out []interval
	for _, iv := range in {
		if n := len(out); n > 0 && iv[0] <= out[n-1][1]+laneGap {
			out[n-1][1] = max(out[n-1][1], iv[1])
		} else {
			out = append(out, iv)
		}
	}
	return out
}

// laneBuilder turns an entity's versions, in time order, into its alive
// (from → until) and current (fresh → stale) intervals within [lo, hi]:
// each version holds until the next takes over (a later version may shorten
// it), one without until lasts until then or hi, and an expiry ends it. It
// is the server side of the view's lifetimeIntervals.
type laneBuilder struct {
	id, label      string
	detector       string
	taxonomy       string
	identity       pb.ClassificationIdentity
	prev           *laneVersion
	alive, current []interval
	// when it appeared: its last version's from (else fresh)
	firstSeen int64
	// the last version's own label, detector, taxonomy and identity, as the
	// state of the world holds it (a tile's next begins with them)
	lastLabel, lastDetector, lastTaxonomy string
	lastIdentity                          pb.ClassificationIdentity
	// what alive and current reach back before lo, unclipped: a version
	// begins at its from, which may be long before it; a tile keeps it, as
	// the window it joins may begin earlier
	beforeAlive, beforeCurrent []interval
}

func (l *laneBuilder) emit(v laneVersion, handOver, lo, hi int64) {
	end := handOver
	if v.until != 0 {
		end = min(end, v.until)
	}
	l.alive = addInterval(l.alive, v.startOf(), end, lo, hi)
	cur := end
	if v.stale != 0 {
		cur = min(cur, v.stale)
	}
	l.current = addInterval(l.current, v.freshOf(), cur, lo, hi)
	if s := v.startOf(); s < lo && min(end, lo) > s {
		l.beforeAlive = append(l.beforeAlive, interval{s, min(end, lo)})
	}
	if f := v.freshOf(); f < lo && min(cur, lo) > f {
		l.beforeCurrent = append(l.beforeCurrent, interval{f, min(cur, lo)})
	}
}

func (l *laneBuilder) add(v laneVersion, lo, hi int64) {
	if l.prev != nil {
		h := v.at
		if !v.expired {
			h = max(v.at, v.startOf())
		}
		l.emit(*l.prev, h, lo, hi)
		l.prev = nil
	}
	if !v.expired {
		l.prev = &v
		l.firstSeen = v.startOf()
	}
}

// finish ends the version still open at hi and merges the intervals.
func (l *laneBuilder) finish(lo, hi int64) {
	if l.prev != nil {
		l.emit(*l.prev, hi, lo, hi)
		l.prev = nil
	}
	l.alive, l.current = mergeIntervals(l.alive), mergeIntervals(l.current)
}

func intervalsPB(ivs []interval) []*pb.HistoryInterval {
	out := make([]*pb.HistoryInterval, len(ivs))
	for i, iv := range ivs {
		out[i] = &pb.HistoryInterval{From: ts(uint64(iv[0])), Until: ts(uint64(iv[1]))} //nolint:gosec // after 1970
	}
	return out
}

// lanes collects the lanes of the entities.
type lanes struct {
	lo, hi int64
	byID   map[string]*laneBuilder
	order  []*laneBuilder

	// The labels of the entities that are not lanes, which name the lanes of
	// the detectors among them: at the start (labelBase, of a seed, not
	// changed), and seen since (labels), and those that expired since.
	labelBase, labels map[string]string
	gone              map[string]bool
}

// laneLabels bounds the labels lanes keep of entities that are not lanes:
// past it, a detector's lane may be named otherwise (detectorLabel).
const laneLabels = 2048

// laneLabelBytes is about what a label kept takes but its strings.
const laneLabelBytes = 64

// noteLabel keeps the label of id, an entity that is not a lane.
func (ls *lanes) noteLabel(id, label string) {
	if label == "" {
		return
	}
	if _, ok := ls.labels[id]; !ok {
		if len(ls.labels)+len(ls.labelBase) >= laneLabels {
			return
		}
		if ls.labels == nil {
			ls.labels = map[string]string{}
		}
	}
	ls.labels[id] = label
	delete(ls.gone, id)
}

// noteOther is what lanes keep of a change of an entity that is not a lane.
func (ls *lanes) noteOther(e *pb.Entity, expired bool) {
	if !expired {
		ls.noteLabel(e.GetId(), e.GetLabel())
		return
	}
	if ls.gone == nil {
		ls.gone = map[string]bool{}
	}
	ls.gone[e.GetId()] = true
}

// joinLabels adds the labels t saw to ls, later tiles' winning.
func (ls *lanes) joinLabels(t *laneTile) {
	for _, m := range []map[string]string{t.labelBase, t.labels} {
		for id, label := range m {
			ls.noteLabel(id, label)
		}
	}
}

// labelOf is the label ls saw of id, an entity that is not a lane.
func (ls *lanes) labelOf(id string) string {
	if label, ok := ls.labels[id]; ok {
		return label
	}
	return ls.labelBase[id]
}

func (ls *lanes) add(e *pb.Entity, at int64, expired bool) {
	ls.addVersion(e.GetId(), e.GetLabel(), detectorOf(e), taxonomyOf(e), e.GetClassification().GetIdentity(), laneVersionOf(e, at, expired))
}

// detectorOf is what produced e: its detector, else its tracker.
func detectorOf(e *pb.Entity) string {
	if d := e.GetDetection().GetDetectorEntityId(); d != "" {
		return d
	}
	return e.GetTrack().GetTracker()
}

// taxonomyOf is e's first classification taxonomy with a kind, as the names
// of the fields set from it down, joined by dots (as the view's
// toTaxonomyPath walks it); empty when it has none.
func taxonomyOf(e *pb.Entity) string {
	for _, t := range e.GetClassification().GetTaxonomy() {
		if p := taxonomyPath(t.ProtoReflect(), nil); len(p) > 0 {
			return strings.Join(p, ".")
		}
	}
	return ""
}

var confidenceName = (&pb.ClassificationConfidence{}).ProtoReflect().Descriptor().FullName()

// taxonomyPath appends, in field order, each message field set in m but its
// confidence, each followed by its own.
func taxonomyPath(m protoreflect.Message, out []string) []string {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() ||
			fd.Message().FullName() == confidenceName || !m.Has(fd) {
			continue
		}
		out = taxonomyPath(m.Get(fd).Message(), append(out, string(fd.Name())))
	}
	return out
}

// addVersion is add of what a lane reads of an entity.
func (ls *lanes) addVersion(id, label, detector, taxonomy string, identity pb.ClassificationIdentity, v laneVersion) {
	l := ls.byID[id]
	if l == nil {
		l = &laneBuilder{id: id, label: id}
		ls.byID[id] = l
		ls.order = append(ls.order, l)
	}
	l.lastLabel, l.lastDetector, l.lastTaxonomy, l.lastIdentity = label, detector, taxonomy, identity
	if label != "" {
		l.label = label
	}
	if detector != "" {
		l.detector = detector
	}
	if taxonomy != "" {
		l.taxonomy = taxonomy
	}
	if identity != pb.ClassificationIdentity_ClassificationIdentityInvalid { //nolint:staticcheck
		l.identity = identity
	}
	l.add(v, ls.lo, ls.hi)
}

// laneChange is when a recorded change is placed in a lane on tl, and
// whether it ends the entity; ok is false for a change lanes skip.
func laneChange(ev *pb.EntityChangeEvent, tl pb.HistoryTimeline) (at int64, expired, ok bool) {
	switch ev.T {
	case pb.EntityChange_EntityChangeUpdated:
		return int64(changeTime(ev, tl)), false, true //nolint:gosec // ns until 2262
	case pb.EntityChange_EntityChangeExpired:
		// the entity's fresh is its last version's: it ended when expired
		t := ns(ev.Now)
		if t == 0 {
			t = changeTime(ev, tl)
		}
		return int64(t), true, true //nolint:gosec // ns until 2262
	}
	return 0, false, false
}

// Lanes answers when each entity matching the filter was alive within
// [from, to]: its state at from, then every recorded change, folded into
// intervals here rather than sent.
func (h *HistoryServer) Lanes(ctx context.Context, req *connect.Request[pb.HistoryLanesRequest]) (*connect.Response[pb.HistoryLanesResponse], error) {
	r := h.w.history
	if r == nil {
		return nil, errNoHistory
	}
	m := req.Msg
	from, to := ns(m.From), ns(m.Until)
	if to == 0 {
		to = uint64(time.Now().UnixNano()) //nolint:gosec // after 1970
	}
	if to <= from || to > math.MaxInt64 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("to must be after from"))
	}
	page, err := parsePageToken(m.GetPageToken())
	if err == nil && page != nil && page.Detector != "" && !m.GetByDetector() {
		err = errPageToken // only lanes by detector have children
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	limits := laneLimits{lanes: orDefault(m.GetLimit(), defaultLanes), children: orDefault(m.GetChildrenLimit(), defaultLaneChildren),
		intervals: orDefault(m.GetIntervalLimit(), defaultLaneIntervals)}
	tl := timelineOf(m.GetTimeline())
	match := func(e *pb.Entity) bool { return m.Filter == nil || h.w.matchesEntityFilter(e, m.Filter) }
	ls := newLanes(int64(from), int64(to)) //nolint:gosec // checked above

	// Lanes reads little of each change: when the filter asks only which
	// components an entity has, only those few fields are decoded.
	matchSome := func(e *pb.Entity, _ history.Fields) bool { return match(e) }
	var whole func(protowire.Number) bool // all
	if presenceFilter(m.Filter) {
		matchSome = func(e *pb.Entity, present history.Fields) bool { return matchesPresence(m.Filter, e, present) }
		whole = laneFields.Has
	}
	rd := laneReader{r: r, tl: tl, whole: whole, match: matchSome}
	cached, err := h.lanes.fold(ctx, rd, m.Filter, match, int64(from), int64(to), ls) //nolint:gosec // checked above
	if err != nil && ctx.Err() == nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if !cached {
		start, _, err := r.LatestAt(ctx, from, tl)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		for _, e := range start {
			if match(e) {
				ls.add(e, int64(from), false) //nolint:gosec // checked above
			} else {
				ls.noteLabel(e.GetId(), e.GetLabel())
			}
		}
		rd.other = ls.noteOther
		rd.read(ctx, int64(from), int64(to), func(ev *pb.EntityChangeEvent, at int64, expired bool) bool { //nolint:gosec // checked above
			ls.add(ev.GetEntity(), at, expired)
			return true
		})
	}
	if err := ctx.Err(); err != nil {
		return nil, connect.NewError(connect.CodeCanceled, err)
	}
	keep := make(map[string]bool, len(m.GetKeep()))
	for _, id := range m.GetKeep() {
		keep[id] = true
	}
	tops := ls.entityNodes(keep)
	if m.GetByDetector() {
		expand := make(map[string]bool, len(m.GetExpand()))
		for _, id := range m.GetExpand() {
			expand[id] = true
		}
		tops = groupedNodes(tops, expand, func(id string) string {
			return detectorLabel(ls, h.w.HeadLabel, id)
		})
	}
	out := laneResponse(tops, page, limits)
	out.Kept = keptPlaces(tops, m.GetKeep())
	return connect.NewResponse(out), nil
}

// detectorLabel is the label of the detector id: its last in the range (of
// its lane, or as an entity that is not one), else its label now (head),
// else its id.
func detectorLabel(ls *lanes, head func(string) string, id string) string {
	if l := ls.byID[id]; l != nil && l.label != id {
		return l.label
	}
	if label := ls.labelOf(id); label != "" {
		return label
	}
	if label := head(id); label != "" {
		return label
	}
	return id
}

// laneFields are the fields of an entity a lane is made of.
var laneFields = entityFieldSet("id", "label", "lifetime", "classification", "detection", "track")

// componentField is the Entity field each EntityComponent is, as
// entityHasComponent decides it; found once by trying each field.
var componentField = func() map[uint32]protowire.Number {
	out := map[uint32]protowire.Number{}
	fields := entityFields
	for _, c := range pb.EntityComponent_name {
		comp := uint32(pb.EntityComponent_value[c]) //nolint:gosec // enum values are small
		for i := range fields.Len() {
			fd := fields.Get(i)
			e := &pb.Entity{}
			m := e.ProtoReflect()
			if fd.Kind() == protoreflect.MessageKind {
				m.Set(fd, protoreflect.ValueOfMessage(m.NewField(fd).Message()))
			} else {
				m.Set(fd, m.NewField(fd))
			}
			if entityHasComponent(e, comp) {
				out[comp] = fd.Number()
				break
			}
		}
	}
	return out
}()

func entityFieldSet(names ...string) history.Fields {
	var s history.Fields
	for _, n := range names {
		fd := entityFields.ByName(protoreflect.Name(n))
		if fd == nil {
			panic("no Entity field " + n)
		}
		num := fd.Number()
		s[num/64] |= 1 << (num % 64)
	}
	return s
}

var entityConfigField = entityFields.ByName("config").Number()

// presenceFilter reports whether a filter asks only an entity's id, label and
// which components it has, so that matchesPresence decides it.
func presenceFilter(f *pb.EntityFilter) bool {
	if f == nil {
		return true
	}
	ok := true
	f.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch fd.Name() {
		case "id", "label", "component", "config":
		case "or":
			for _, o := range f.Or {
				ok = ok && presenceFilter(o)
			}
		case "not":
			ok = ok && presenceFilter(f.Not)
		default:
			ok = false
		}
		return ok
	})
	return ok
}

// matchesPresence is matchesEntityFilter for a presenceFilter, of an entity
// of which only id and label need be decoded, and which has the fields in
// present.
func matchesPresence(f *pb.EntityFilter, e *pb.Entity, present history.Fields) bool {
	if f == nil {
		return true
	}
	if len(f.Or) > 0 {
		for _, o := range f.Or {
			if matchesPresence(o, e, present) {
				return true
			}
		}
		return false
	}
	if f.Not != nil {
		return !matchesPresence(f.Not, e, present)
	}
	if f.Id != nil && e.Id != *f.Id {
		return false
	}
	if f.Label != nil && (e.Label == nil || *e.Label != *f.Label) {
		return false
	}
	for _, c := range f.Component {
		if n, ok := componentField[c]; !ok || !present.Has(n) {
			return false
		}
	}
	if f.Config != nil && !present.Has(entityConfigField) {
		return false
	}
	return true
}
