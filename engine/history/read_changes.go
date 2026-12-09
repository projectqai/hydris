package history

// Recorded changes, and the histogram of them.

import (
	"context"
	"sort"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// Changes calls f for every recorded change in [from, to] on a timeline,
// of every recording in the order of that time, until f returns false or
// ctx ends.
func (r *Recorder) Changes(ctx context.Context, from, to uint64, tl Timeline, f func(ev *pb.EntityChangeEvent) bool) {
	r.ChangesOf(ctx, from, to, tl, func(_ string, ev *pb.EntityChangeEvent) bool { return f(ev) })
}

// ChangesOf is Changes, each with the recording it was read from.
func (r *Recorder) ChangesOf(ctx context.Context, from, to uint64, tl Timeline, f func(recording string, ev *pb.EntityChangeEvent) bool) {
	r.changes(ctx, from, to, tl, nil, func(rec string, ev *pb.EntityChangeEvent, _ Fields) bool { return f(rec, ev) })
}

// ChangesSome is Changes with only some of each entity decoded: the fields
// whole reports true for; f is also given every field the entity had.
// Decoding every component of every change, only to read a few of them, was
// most of what reading a range of changes cost.
func (r *Recorder) ChangesSome(ctx context.Context, from, to uint64, tl Timeline, whole func(protowire.Number) bool, f func(ev *pb.EntityChangeEvent, present Fields) bool) {
	r.changes(ctx, from, to, tl, whole, func(_ string, ev *pb.EntityChangeEvent, present Fields) bool { return f(ev, present) })
}

// ChangesSomeOf is ChangesSome, each with the recording it was read from;
// a nil whole decodes every field (and present is empty).
func (r *Recorder) ChangesSomeOf(ctx context.Context, from, to uint64, tl Timeline, whole func(protowire.Number) bool, f func(recording string, ev *pb.EntityChangeEvent, present Fields) bool) {
	r.changes(ctx, from, to, tl, whole, f)
}

// Layout is what a reader that keeps rows it read checks they still are.
type Layout struct {
	// Gen changes when rows are taken away or files recovered: by Clear,
	// a file or an older recording deleted over budget.
	Gen uint64
	// Recordings is how many recordings are read; Local the one written to.
	Recordings int
	Local      string
	// Accepted: every row of Local accepted until then is readable; rows
	// written later were accepted after it.
	Accepted uint64
	// Recovered: no file a crash left open is still being completed.
	Recovered bool
}

// LocalFrom is where the recording written to begins on tl: what is written
// from now on lies after it, but for a late change on the fresh timeline.
// ok is false when there is no such recording or it holds nothing yet.
func (r *Recorder) LocalFrom(tl Timeline) (from uint64, ok bool) {
	r.mu.RLock()
	local := r.local
	r.mu.RUnlock()
	if local == nil {
		return 0, false
	}
	from, _ = r.span([]*recording{local}, tl)
	return from, from != 0
}

// Layout returns the recordings' Layout now.
func (r *Recorder) Layout() Layout {
	gen := r.gen.Load()
	r.mu.RLock()
	l := Layout{Gen: gen, Recordings: len(r.recs)}
	local := r.local
	r.mu.RUnlock()
	select {
	case <-r.recovered:
		l.Recovered = true
	default:
	}
	if local != nil {
		l.Local = local.id
		_, l.Accepted = r.span([]*recording{local}, Accepted)
	}
	return l
}

func (r *Recorder) changes(ctx context.Context, from, to uint64, tl Timeline, whole func(protowire.Number) bool, f func(recording string, ev *pb.EntityChangeEvent, present Fields) bool) {
	var buf []byte
	var present []Fields
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	recs := r.snapshotRecs()
	merged(ctx, recs, aheadMessages, func(ctx context.Context, rec *recording, out chan<- timed) error {
		if tl == Fresh {
			return r.sortedRows(ctx, rec, from, to, out)
		}
		return r.scanRec(ctx, rec, tl, from, to, topicIs(TopicWorld), func(c *chanInfo, m message) bool {
			return isKeyframeBatch(m.data) || send(ctx, out, timedOf(tl, c, m))
		})
	}, func(m timed) bool {
		data := m.data
		if whole != nil {
			var ok bool
			if buf, present, ok = partialBatch(buf[:0], data, whole, present[:0]); !ok {
				return true
			}
			data = buf
		}
		var b pb.EntityChangeBatch
		if proto.Unmarshal(data, &b) != nil {
			return true
		}
		for i, ev := range b.Events {
			var fields Fields
			if whole != nil && i < len(present) {
				fields = present[i]
			}
			if !f(recs[m.rec].id, ev, fields) {
				return false
			}
		}
		return true
	})
}

// maxBuckets bounds a histogram; a wider range gets wider buckets.
const maxBuckets = 2000

// Histogram counts the changes in [from, to) on a timeline into buckets of
// at least width, a multiple of BucketWidth, with the markers in that
// range, and returns the width used. The files' buckets are by fresh; on
// the accepted timeline a late change counts where it arrived.
func (r *Recorder) Histogram(from, to, width uint64, tl Timeline) ([]Bucket, []Event, uint64) {
	bw := uint64(BucketWidth)
	width = max(width, bw, (to-from)/maxBuckets)
	width = (width + bw - 1) / bw * bw
	from -= from % width
	n := (to - from + width - 1) / width
	out := make([]Bucket, n)
	for i := range out {
		out[i].Start = from + uint64(i)*width
	}
	at := func(t uint64) *Bucket {
		if t < from || t >= to {
			return nil
		}
		return &out[(t-from)/width] // < n, as t < to
	}
	var events []Event
	for _, rec := range r.snapshotRecs() {
		files := rec.snapshotFiles()
		for i := range files {
			// a bucket may start up to its width before the file's start
			if !r.fileMay(files, i, tl, from, addSat(to, bw)) {
				continue
			}
			idx, err := r.indexOf(files[i])
			if err != nil {
				continue
			}
			for _, b := range idx.GetBuckets() {
				if o := at(nsOf(b.GetFrom())); o != nil {
					o.Changes += b.GetChanges()
					o.Detections += b.GetDetections()
					if a := b.GetAffiliation(); a != nil {
						if o.Affiliation == nil {
							o.Affiliation = &pb.HistoryAffiliationCounts{}
						}
						addAffiliations(o.Affiliation, a)
					}
					if tl == Fresh {
						o.Late += b.GetLate()
					} else {
						o.Changes -= min(o.Changes, b.GetLate())
					}
				}
			}
			evs := idx.GetEvents()
			for j := 0; j < len(evs); j++ {
				e := evs[j]
				if e.GetKind() == pb.HistoryEventKind_HistoryEventKindLate && j+1 < len(evs) {
					// a late change: at its fresh, then where it arrived
					if tl == Accepted {
						e = evs[j+1]
						if o := at(nsOf(e.GetAt())); o != nil {
							o.Changes++
							o.Late++
						}
					}
					j++
				}
				if t := nsOf(e.GetAt()); t >= from && t < to {
					events = append(events, Event{T: t, Kind: e.GetKind(), ID: e.GetEntityId(), Label: e.GetLabel(), Identity: e.GetIdentity()})
				}
			}
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].T < events[j].T })
	return out, thinEvents(events, maxEvents), width
}

// maxEvents keeps a histogram's markers readable.
const maxEvents = 600

// thinEvents keeps at most about n of events (in time order), evenly
// thinned, but always the first marker of each kind of each entity: one
// entity's flood of markers must not hide another's single one.
func thinEvents(events []Event, n int) []Event {
	if len(events) <= n {
		return events
	}
	type key struct {
		kind pb.HistoryEventKind
		id   string
	}
	keep := make([]bool, len(events))
	seen := map[key]bool{}
	for i, e := range events {
		if k := (key{e.Kind, e.ID}); !seen[k] {
			seen[k], keep[i] = true, true
		}
	}
	step := float64(len(events)) / float64(max(n-len(seen), 1))
	for i := 0.0; int(i) < len(events); i += step {
		keep[int(i)] = true
	}
	thin := make([]Event, 0, n)
	for i, e := range events {
		if keep[i] {
			thin = append(thin, e)
		}
	}
	return thin
}
