package history

// The state of the world at a time: what each recording holds, merged.

import (
	"context"
	"fmt"
	"sort"
	"time"

	pb "github.com/projectqai/proto/go"
)

// version is an entity as a recording has it, and when it was accepted.
type version struct {
	e *pb.Entity
	t uint64
}

// stateAt reconstructs a recording's world at t on a timeline; nil when it
// has nothing then.
func (r *Recorder) stateAt(ctx context.Context, rec *recording, t uint64, tl Timeline) (map[string]version, error) {
	// past its last message a recording stays as it ended: one state,
	// whatever instant after it is asked for
	if _, last := r.span([]*recording{rec}, tl); last > 0 {
		t = min(t, last)
	}
	files := rec.snapshotFiles()
	k := -1
	for i := len(files) - 1; i >= 0; i-- {
		if files[i].start <= t {
			k = i
			break
		}
	}
	if k < 0 && tl == Accepted {
		return nil, nil
	}
	var kstart uint64
	if k >= 0 {
		kstart = files[k].start
	}
	c := rec.cache(tl)
	c.mu.Lock()
	defer c.mu.Unlock()
	var from uint64
	if c.valid && c.kf == kstart && c.at <= t {
		from = c.at + 1 // on from the state in hand
	} else {
		c.state, c.kf, c.at, c.valid = worldState{}, kstart, kstart, false
		if k >= 0 {
			kf, err := r.readKeyframe(files[k])
			if err != nil {
				return nil, err
			}
			c.state.applyKeyframe(kf, kstart)
		}
		if tl == Accepted {
			// from the keyframe's own instant: a file the writer opens for
			// a row (the first after Clear) has that row at its start, after
			// a keyframe that does not hold it. The scan skips keyframes.
			from = kstart
		}
	}
	if from <= t {
		// changed in part, until the scan is through: a scan ended early
		// (ctx) leaves a state of no instant
		c.valid = false
		if err := r.scanFiles(ctx, files, max(k, 0), tl, from, t, topicIs(TopicWorld), func(_ *chanInfo, m message) bool {
			if !isKeyframeBatch(m.data) {
				c.state.applyRow(m.data, m.logT, m.pubT)
			}
			return true
		}); err != nil {
			return nil, err
		}
	}
	c.at, c.valid = t, true
	out := make(map[string]version, len(c.state))
	for id, e := range c.state {
		if e.gone {
			continue
		}
		if ent := e.entity(); ent != nil {
			out[id] = version{ent, e.acc}
		}
	}
	return out, nil
}

// LatestAt reconstructs the world at time t on a timeline: of every
// recording its state at t, the states of several folded by Merge.
// The returned entities must not be modified. It ends early with ctx (a
// seek the caller no longer waits for). served is the instant the state is
// for: t, moved into the recorded range, or up to now past the last record.
func (r *Recorder) LatestAt(ctx context.Context, t uint64, tl Timeline) (ents []*pb.Entity, served uint64, err error) {
	versions, served, err := r.VersionsAt(ctx, t, tl)
	if err != nil || len(versions) == 0 {
		return nil, served, err
	}
	order := make([]string, 0, len(versions))
	for id := range versions {
		order = append(order, id)
	}
	sort.Strings(order)
	for _, id := range order {
		ents = append(ents, r.Merge(versions[id]))
	}
	return ents, served, nil
}

// Version is what one recording holds of an entity at an instant: the
// entity, accepted at T.
type Version struct {
	Recording string
	Entity    *pb.Entity
	T         uint64
}

// VersionsAt is LatestAt before the fold: of every entity alive at t, each
// recording's version of it. served as for LatestAt.
func (r *Recorder) VersionsAt(ctx context.Context, t uint64, tl Timeline) (versions map[string][]Version, served uint64, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	recs := r.snapshotRecs()
	first, last := r.span(recs, tl)
	if last == 0 {
		return nil, 0, nil
	}
	served = max(t, first)
	if served > last {
		served = max(last, min(served, nowNS()))
	}
	versions = map[string][]Version{}
	for _, rec := range recs {
		state, err := r.stateAt(ctx, rec, served, tl)
		if err != nil {
			return nil, served, fmt.Errorf("history %s: %w", rec.id, err)
		}
		for id, v := range state {
			if !lapsed(v.e, served) {
				versions[id] = append(versions[id], Version{Recording: rec.id, Entity: v.e, T: v.t})
			}
		}
	}
	return versions, served, nil
}

// Merge folds what several recordings hold of one entity, oldest first, as
// the engine would have been sent them (Options.Merger; else the newest).
// vs is reordered.
func (r *Recorder) Merge(vs []Version) *pb.Entity {
	if len(vs) == 1 {
		return vs[0].Entity
	}
	sort.SliceStable(vs, func(i, j int) bool { return vs[i].T < vs[j].T })
	if r.o.Merger == nil {
		return vs[len(vs)-1].Entity
	}
	es := make([]*pb.Entity, len(vs))
	for i, v := range vs {
		es[i] = v.Entity
	}
	return r.o.Merger.Merge(es)
}
