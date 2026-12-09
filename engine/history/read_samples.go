package history

// Recorded samples, with the detections made from them.

import (
	"context"
	"errors"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// keyframeBefore is the fresh of the newest sample of a topic a reader can
// start at, at or before t in a recording; 0 when there is none.
func (r *Recorder) keyframeBefore(rec *recording, topic string, t uint64) uint64 {
	files := rec.snapshotFiles()
	for i := len(files) - 1; i >= 0; i-- {
		if files[i].start > addSat(t, fileSlack) {
			continue
		}
		ix, err := r.fileIndex(files[i])
		if err != nil {
			continue
		}
		c := ix.byTopic[topic]
		if c == nil {
			continue
		}
		idx, err := r.indexOf(files[i])
		if err != nil {
			continue
		}
		var best uint64
		for _, e := range keyframeEntries(idx, c.id) {
			if et := nsOf(e.GetTime()); et <= t && et > best {
				best = et
			}
		}
		if best > 0 {
			return best
		}
	}
	return 0
}

// scanCiting sends the world rows accepted from from on of a recording
// that cite entity into out, in the order accepted: the chunks the files'
// citations name.
func (r *Recorder) scanCiting(ctx context.Context, rec *recording, entity string, from uint64, out chan<- timed) error {
	files := rec.snapshotFiles()
	for i, f := range files {
		if ctx.Err() != nil {
			break
		}
		if !overlaps(files, i, from, ^uint64(0)) {
			continue
		}
		idx, err := r.indexOf(f)
		if err != nil {
			continue
		}
		offs := citationsOf(idx, entity)
		if len(offs) == 0 {
			continue
		}
		ix, err := r.fileIndex(f)
		if err != nil {
			continue
		}
		more := true
		if err := ix.scanChunks(offs, topicIs(TopicWorld), func(c *chanInfo, m message) bool {
			if m.pubT < from || isKeyframeBatch(m.data) {
				return true
			}
			more = send(ctx, out, timedOf(Accepted, c, m))
			return more
		}); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !more {
			break
		}
	}
	return ctx.Err()
}

// Recorded is a recorded sample and the detections citing it.
type Recorded struct {
	// the entity carrying the sample, as written
	Frame *pb.Entity
	// the entities citing this sample: a Reference of theirs (a
	// detection's frame or references, a track's references) names it
	// exactly, or spans it (citingRefs)
	Detections []*pb.Entity
	// when this node accepted the sample, ns
	Accepted uint64
}

// settleDefault is how long after a sample its detections are waited for
// when the caller knows nothing better (ReadFrames' settle); tests shorten
// it.
var settleDefault = 2 * time.Second

// settleMax bounds how long detections are waited for, however late the
// detections read so far came.
const settleMax = 30 * time.Second

// SettleFor is how long to wait for the detections of a sample, given how
// late after its sample a detection came at most (observed): a quarter
// more, and a little, so that one slightly later than the latest so far
// is still joined.
func SettleFor(observed time.Duration) time.Duration {
	return min(observed+observed/4+250*time.Millisecond, settleMax)
}

// ReadFrames calls f with the recorded samples of a component of an entity
// in [from, to] on a timeline, of every recording, each with the
// detections citing it, until f returns false. With keyframe it starts at
// the last keyframe at or before from instead.
//
// A sample's detections are recorded after it: a sample comes once the
// detections read passed the time it was accepted by settle, and a read
// stops before a sample whose detections may still come. Read again from
// the last sample's time to get it later. settle is how late detections
// come after their sample (the stream's measured latency, settleFor), 0
// when unknown (settleDefault); it grows to how late the detections read
// came, up to settleMax.
func (r *Recorder) ReadFrames(ctx context.Context, entity string, component int32, from, to uint64, keyframe bool, tl Timeline, settle time.Duration, f func(*Recorded) bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	recs := r.snapshotRecs()
	name := ComponentName(component)
	raw := RawTopic(entity, name)
	frames := make(chan timed, aheadFrames)
	go func() {
		defer close(frames)
		merged(ctx, recs, aheadFrames, func(ctx context.Context, rec *recording, out chan<- timed) error {
			start, minFresh := from, uint64(0)
			if keyframe {
				if k := r.keyframeBefore(rec, raw, from); k > 0 {
					start = k
					if tl == Accepted {
						// the keyframe (a fresh) may have been accepted a
						// little before k: read from acceptSlack earlier,
						// but not the samples older than the keyframe
						start, minFresh = k-min(k, acceptSlack), k
					}
				}
			}
			return r.scanRec(ctx, rec, tl, start, to, topicIs(raw), func(c *chanInfo, m message) bool {
				if m.logT < minFresh {
					return true
				}
				return send(ctx, out, timedOf(tl, c, m))
			})
		}, func(m timed) bool {
			return send(ctx, frames, m)
		})
	}()

	if settle <= 0 {
		settle = settleDefault
	}
	j := joiner{entity: entity, component: name, settle: min(settle, settleMax), frames: map[int64]*Recorded{}, spans: map[string][]span{}}
	var dets chan timed
	var readStart, seen uint64 // when the detections read began, and how far it got
	detsDone := false
	for m := range frames {
		ev, fresh, ok := sampleOf(m.data)
		if !ok {
			continue
		}
		t := m.acc
		if dets == nil {
			dets = make(chan timed, aheadMessages)
			readStart = nowNS()
			go func(start uint64) {
				defer close(dets)
				merged(ctx, recs, aheadMessages, func(ctx context.Context, rec *recording, out chan<- timed) error {
					return r.scanCiting(ctx, rec, entity, start, out)
				}, func(m timed) bool {
					return send(ctx, dets, m)
				})
			}(min(t, fresh))
		}
		for !detsDone && seen < t+uint64(j.settle) {
			m, ok := <-dets
			if !ok {
				detsDone = true
				break
			}
			seen = max(seen, m.acc)
			j.apply(m.data, m.acc)
		}
		if detsDone && t+uint64(j.settle) > readStart {
			return ctx.Err() // its detections may still come
		}
		rec := j.take(ev.GetEntity(), fresh, m.acc)
		rec.Accepted = m.acc
		if !f(rec) {
			return nil
		}
	}
	return ctx.Err()
}

// joiner collects the entities citing the samples of one component of an
// entity, by the sample's fresh: those naming one exactly, and those
// spanning several.
type joiner struct {
	entity, component string
	settle            time.Duration
	frames            map[int64]*Recorded // sample fresh → what names it exactly
	spans             map[string][]span   // citing entity → the spans it cites

	// the samples handed out, fresh → when accepted, the latest
	// joinerTaken: a citation of one came too late, by how much
	taken      map[int64]uint64
	takenOrder []int64
}

// span is [from, until] of fresh, ns, that an entity cites.
type span struct {
	from, until int64
	e           *pb.Entity
}

const joinerTaken = 4096

// citingRefs are the References of e that may name samples: a detection's
// frame and references, a track's references.
func citingRefs(e *pb.Entity) []*pb.Reference {
	refs := append([]*pb.Reference{e.GetDetection().GetFrame()}, e.GetDetection().GetReferences()...)
	return append(refs, e.GetTrack().GetReferences()...)
}

func (j *joiner) at(t int64) *Recorded {
	rec := j.frames[t]
	if rec == nil {
		rec = &Recorded{}
		j.frames[t] = rec
	}
	return rec
}

// apply joins the entities of a change accepted at acc to the samples they
// cite, and widens settle to how late after its sample one came. A
// Reference of from alone names the sample of that fresh; one of from and
// until spans the samples whose fresh lies in [from, until]. An entity's
// latest change citing this component replaces what it cited before.
func (j *joiner) apply(data []byte, acc uint64) {
	var b pb.EntityChangeBatch
	if proto.Unmarshal(data, &b) != nil {
		return
	}
	for _, ev := range b.Events {
		e := ev.GetEntity()
		cites := false
		var spans []span
		for _, r := range citingRefs(e) {
			if r.GetEntityId() != j.entity || citedComponent(r) != j.component || !r.GetFrom().IsValid() {
				continue
			}
			cites = true
			from := r.GetFrom().AsTime().UnixNano()
			until := from
			if r.GetUntil().IsValid() {
				until = max(from, r.GetUntil().AsTime().UnixNano())
			}
			if late, ok := j.lateBy(from, until, acc); ok && late > j.settle {
				// its samples went without it: wait that long from now on
				j.settle = SettleFor(late)
			}
			if ev.T != pb.EntityChange_EntityChangeUpdated {
				continue // one that ends stays in the history of its samples
			}
			if until == from {
				rec := j.at(from)
				rec.Detections = slices.DeleteFunc(rec.Detections, func(o *pb.Entity) bool { return o.GetId() == e.GetId() })
				rec.Detections = append(rec.Detections, e)
				continue
			}
			spans = append(spans, span{from, until, e})
		}
		if cites && ev.T == pb.EntityChange_EntityChangeUpdated {
			if len(spans) > 0 {
				j.spans[e.GetId()] = spans
			} else {
				delete(j.spans, e.GetId())
			}
		}
	}
}

// lateBy is how long after the first sample of [from, until] handed out
// already a citation of it came, accepted at acc; ok false when none was.
func (j *joiner) lateBy(from, until int64, acc uint64) (time.Duration, bool) {
	if until == from {
		sacc, ok := j.taken[from]
		if !ok || acc <= sacc {
			return 0, false
		}
		return time.Duration(acc - sacc), true //nolint:gosec // a span
	}
	for _, t := range j.takenOrder {
		if sacc := j.taken[t]; t >= from && t <= until && acc > sacc {
			return time.Duration(acc - sacc), true //nolint:gosec // a span
		}
	}
	return 0, false
}

// take is what was made of the sample of time fresh. Late samples are
// rare: what was collected for a sample is kept until it is taken; a span
// until settleMax past its end.
func (j *joiner) take(e *pb.Entity, fresh, acc uint64) *Recorded {
	out := &Recorded{Frame: e}
	t := int64(fresh) //nolint:gosec // fits until 2262
	j.remember(t, acc)
	if rec := j.frames[t]; rec != nil {
		out.Detections = rec.Detections
		delete(j.frames, t)
	}
	for id, spans := range j.spans {
		gone := true
		for _, sp := range spans {
			if t >= sp.from && t <= sp.until && !slices.ContainsFunc(out.Detections, func(o *pb.Entity) bool { return o.GetId() == id }) {
				out.Detections = append(out.Detections, sp.e)
			}
			if sp.until+int64(settleMax) >= t {
				gone = false
			}
		}
		if gone {
			delete(j.spans, id)
		}
	}
	sort.Slice(out.Detections, func(a, b int) bool { return out.Detections[a].GetId() < out.Detections[b].GetId() })
	return out
}

func (j *joiner) remember(fresh int64, acc uint64) {
	if j.taken == nil {
		j.taken = make(map[int64]uint64, joinerTaken)
	}
	if _, ok := j.taken[fresh]; !ok {
		j.takenOrder = append(j.takenOrder, fresh)
	}
	j.taken[fresh] = acc
	if len(j.takenOrder) > joinerTaken {
		delete(j.taken, j.takenOrder[0])
		j.takenOrder = j.takenOrder[1:]
	}
}

// TopicOfRaw is the entity and component name of a stream channel's topic.
func TopicOfRaw(raw string) (entity, component string, ok bool) {
	rest, ok := strings.CutPrefix(raw, RawTopicPrefix)
	if !ok {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, '/')
	if i <= 0 {
		return "", "", false
	}
	entity, component = rest[:i], rest[i+1:]
	return entity, component, ComponentNumber(component) != 0
}

// isRawTopic says whether a topic is a stream channel's.
func isRawTopic(topic string) bool {
	_, _, ok := TopicOfRaw(topic)
	return ok
}

// ReadSamples calls f with the recorded samples of a component of an
// entity in [from, to] on a timeline, of every recording, in the order of
// that timeline, until f returns false. t is the sample's time on tl. Unlike
// ReadFrames it joins no detections, and so reads up to now.
func (r *Recorder) ReadSamples(ctx context.Context, entity string, component int32, from, to uint64, tl Timeline, f func(e *pb.Entity, t uint64) bool) error {
	raw := RawTopic(entity, ComponentName(component))
	merged(ctx, r.snapshotRecs(), aheadFrames, func(ctx context.Context, rec *recording, out chan<- timed) error {
		return r.scanTo(ctx, rec, tl, from, to, topicIs(raw), out)
	}, func(m timed) bool {
		ev, _, ok := sampleOf(m.data)
		if !ok {
			return true
		}
		return f(ev.GetEntity(), m.t)
	})
	return ctx.Err()
}
