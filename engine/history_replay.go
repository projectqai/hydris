package engine

import (
	"context"
	"math"
	"sort"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
)

const (
	// how often a replay sends where it is, with what changed since
	replayTick = 250 * time.Millisecond
	// a replay this close to now has reached the present
	replayLiveEdge = time.Second
	replayMaxSpeed = 3600
	// a replay's first response holds at most this many entities
	replayMaxEntities = 10000
)

func nowNS() uint64 { return uint64(time.Now().UnixNano()) } //nolint:gosec // after 1970

// replay is one viewer's playback: what each recording holds of each
// entity, what it has been sent (their merge), and the changes to send with
// the next tick.
type replay struct {
	w        *WorldServer
	r        *history.Recorder
	filter   *pb.EntityFilter
	versions map[string]map[string]history.Version // id → recording →
	shown    map[string]*pb.Entity
	// the changes since the last send, one per entity, in order
	pending []*pb.EntityChangeEvent
	index   map[string]int
}

func (p *replay) queue(ev *pb.EntityChangeEvent) {
	id := ev.GetEntity().GetId()
	if i, ok := p.index[id]; ok {
		p.pending[i] = ev
		return
	}
	p.index[id] = len(p.pending)
	p.pending = append(p.pending, ev)
}

// merge is the entity as the recordings hold it at t, as the recorder folds
// them; nil when none does. Versions lapsed by t are dropped.
func (p *replay) merge(id string, t uint64) *pb.Entity {
	byRec := p.versions[id]
	vs := make([]history.Version, 0, len(byRec))
	for rec, v := range byRec {
		if lapsedAt(v.Entity, t) {
			delete(byRec, rec)
			continue
		}
		vs = append(vs, v)
	}
	if len(vs) == 0 {
		delete(p.versions, id)
		return nil
	}
	// the same order, whatever the map's: equal times by recording
	sort.Slice(vs, func(i, j int) bool {
		if vs[i].T != vs[j].T {
			return vs[i].T < vs[j].T
		}
		return vs[i].Recording < vs[j].Recording
	})
	return p.r.Merge(vs)
}

// settle sends what changed of an entity at t: shown as merged if that
// matches the filter, else taken away if it was shown.
func (p *replay) settle(id string, t uint64) {
	e := p.merge(id, t)
	if e != nil && p.w.matchesEntityFilter(e, p.filter) {
		if p.shown[id] != e {
			p.shown[id] = e
			p.queue(&pb.EntityChangeEvent{Entity: e, T: pb.EntityChange_EntityChangeUpdated})
		}
		return
	}
	if old := p.shown[id]; old != nil {
		delete(p.shown, id)
		p.queue(&pb.EntityChangeEvent{Entity: old, T: pb.EntityChange_EntityChangeExpired})
	}
}

// add takes a change one recording made at t.
func (p *replay) add(rec string, ev *pb.EntityChangeEvent, t uint64) {
	e := ev.GetEntity()
	id := e.GetId()
	if id == "" {
		return
	}
	if ev.T == pb.EntityChange_EntityChangeUpdated {
		if p.versions[id] == nil {
			p.versions[id] = map[string]history.Version{}
		}
		acc := ns(ev.Now)
		if acc == 0 {
			acc = t
		}
		p.versions[id][rec] = history.Version{Recording: rec, Entity: e, T: acc}
	} else {
		delete(p.versions[id], rec)
	}
	p.settle(id, t)
}

// take returns the response for the instant at: the pending changes, and
// what changed as lifetimes ended by then (nothing is recorded for that).
func (p *replay) take(at uint64) *pb.HistoryReplayResponse {
	for id, byRec := range p.versions {
		for _, v := range byRec {
			if lapsedAt(v.Entity, at) {
				p.settle(id, at)
				break
			}
		}
	}
	out := &pb.HistoryReplayResponse{At: ts(at), Changes: p.pending}
	p.pending, p.index = nil, map[string]int{}
	return out
}

func lapsedAt(e *pb.Entity, t uint64) bool {
	u := e.GetLifetime().GetUntil()
	return u.IsValid() && ns(u) < t
}

// Replay sends the world at an instant, then what changed after it as the
// replay's clock reaches it, until that clock reaches the present; paused
// (speed 0), the world at that instant only. The
// changes are read in spans up to what was the present when the span was
// started, so changes recorded while the replay runs are played too.
func (h *HistoryServer) Replay(ctx context.Context, req *connect.Request[pb.HistoryReplayRequest], stream *connect.ServerStream[pb.HistoryReplayResponse]) error {
	r := h.w.history
	if r == nil {
		return errNoHistory
	}
	m := req.Msg
	tl := timelineOf(m.GetTimeline())
	speed := 1.0
	paused := m.Speed != nil && m.GetSpeed() == 0
	if m.GetSpeed() > 0 { // not NaN
		speed = math.Min(m.GetSpeed(), replayMaxSpeed)
	}
	limit := int(m.GetLimit())
	if limit == 0 || limit > replayMaxEntities {
		limit = replayMaxEntities
	}

	versions, at, err := r.VersionsAt(ctx, ns(m.At), tl)
	if err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}
	if at == 0 { // nothing recorded
		return stream.Send(&pb.HistoryReplayResponse{Live: !paused})
	}
	p := &replay{
		w: h.w, r: r, filter: m.Filter, index: map[string]int{},
		versions: make(map[string]map[string]history.Version, len(versions)),
		shown:    make(map[string]*pb.Entity, len(versions)),
	}
	// the world at that instant: the merge of every recording's
	ids := make([]string, 0, len(versions))
	for id, vs := range versions {
		ids = append(ids, id)
		byRec := make(map[string]history.Version, len(vs))
		for _, v := range vs {
			byRec[v.Recording] = v
		}
		p.versions[id] = byRec
	}
	sort.Strings(ids)
	first := &pb.HistoryReplayResponse{At: ts(at), Entities: make([]*pb.Entity, 0, min(len(ids), limit))}
	for _, id := range ids {
		if e := p.merge(id, at); e != nil && p.w.matchesEntityFilter(e, p.filter) {
			// one past the limit is not shown: its next change brings it
			if len(first.Entities) == limit {
				first.Capped = true
				continue
			}
			p.shown[id] = e
			first.Entities = append(first.Entities, e)
		}
	}
	if err := stream.Send(first); err != nil || paused {
		return err
	}

	start := time.Now()
	instant := func() uint64 { return at + uint64(float64(time.Since(start))*speed) }
	edge := func() uint64 { return nowNS() - uint64(replayLiveEdge) }
	ticker := time.NewTicker(replayTick)
	defer ticker.Stop()

	sent := at // the world up to it has been sent
	read := at // the changes up to it have been read
	var serr error
	live := false
	send := func(upto uint64) bool {
		sent = max(sent, upto)
		serr = stream.Send(p.take(sent))
		return serr == nil
	}
	// wait plays until the replay's clock reaches t, the next change not
	// yet taken, sending a tick at a time; false once the stream is over
	wait := func(t uint64) bool {
		for {
			now := instant()
			if now >= edge() {
				live = true
				return false
			}
			select {
			case <-ticker.C:
				// also while reading falls behind the clock
				if !send(min(now, t-1)) {
					return false
				}
				continue
			default:
			}
			if now >= t {
				return true
			}
			select {
			case <-ctx.Done():
				return false
			case <-ticker.C:
				if !send(min(instant(), t-1)) {
					return false
				}
			}
		}
	}
	for !live && serr == nil && ctx.Err() == nil {
		to := edge()
		if to <= read { // the clock stepped back
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
			continue
		}
		done := true
		r.ChangesOf(ctx, read+1, to, tl, func(rec string, ev *pb.EntityChangeEvent) bool {
			t := max(changeTime(ev, tl), read+1)
			if !wait(t) {
				done = false
				return false
			}
			p.add(rec, ev, t)
			return true
		})
		if !done || ctx.Err() != nil {
			break
		}
		read = to
		// the span is read: played to its end before the next one
		if !wait(to + 1) {
			break
		}
	}
	if serr != nil {
		return serr
	}
	if live {
		res := p.take(max(sent, edge()))
		res.Live = true
		return stream.Send(res)
	}
	return ctx.Err()
}
