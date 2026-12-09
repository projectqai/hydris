package history

// Reading, on either timeline:
//
//   - as known at t (accepted): the newest keyframe accepted at or before t,
//     plus the rows accepted up to t;
//   - as happened at t (fresh): that keyframe, plus every row accepted
//     after it, in any later file, with fresh at or before t: the late
//     chunks of later files are found by their time ranges in the MCAP
//     chunk index.
//
// Both merge rows by fresh, last writer wins, as the engine does.

import (
	"context"
	"errors"
	"os"
	"sync"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
)

// snapshotCache keeps the last reconstructed state of a recording on a
// timeline, so dragging the cursor forward from one keyframe only applies
// the rows in between.
type snapshotCache struct {
	mu    sync.Mutex
	kf    uint64 // the start of the file whose keyframe it starts from
	at    uint64 // the time it is the state at
	state worldState
	valid bool
}

func (c *snapshotCache) invalidate() {
	c.mu.Lock()
	c.valid = false
	c.mu.Unlock()
}

// lateAt: a row written now lies at t. The state goes on from where it is to
// a later time, applying only what lies after: one past t would never apply
// the row, so it is built again.
func (c *snapshotCache) lateAt(t uint64) {
	c.mu.Lock()
	if c.valid && t <= c.at {
		c.valid = false
	}
	c.mu.Unlock()
}

// forEachChange calls f with each event of an encoded EntityChangeBatch
// that has an entity: its change, the entity's id and its encoding. A
// batch that does not parse ends where it stops parsing.
func forEachChange(data []byte, f func(change pb.EntityChange, id string, entity []byte)) {
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return
		}
		data = data[n:]
		if num != 1 || typ != protowire.BytesType { // EntityChangeBatch.events
			if n = protowire.ConsumeFieldValue(num, typ, data); n < 0 {
				return
			}
			data = data[n:]
			continue
		}
		ev, n := protowire.ConsumeBytes(data)
		if n < 0 {
			return
		}
		data = data[n:]
		var change pb.EntityChange
		var entity []byte
		for len(ev) > 0 {
			num, typ, n := protowire.ConsumeTag(ev)
			if n < 0 {
				return
			}
			ev = ev[n:]
			switch {
			case num == 1 && typ == protowire.BytesType: // EntityChangeEvent.entity
				entity, n = protowire.ConsumeBytes(ev)
			case num == 2 && typ == protowire.VarintType: // EntityChangeEvent.t
				var v uint64
				v, n = protowire.ConsumeVarint(ev)
				change = pb.EntityChange(v) //nolint:gosec // an enum
			default:
				n = protowire.ConsumeFieldValue(num, typ, ev)
			}
			if n < 0 {
				return
			}
			ev = ev[n:]
		}
		if entity == nil {
			continue
		}
		if id, ok := entityID(entity); ok {
			f(change, id, entity)
		}
	}
}

// entityID is the id of an encoded Entity.
func entityID(b []byte) (string, bool) {
	id := ""
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", false
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType { // Entity.id; the last one wins
			v, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return "", false
			}
			id, b = string(v), b[n:]
			continue
		}
		if n = protowire.ConsumeFieldValue(num, typ, b); n < 0 {
			return "", false
		}
		b = b[n:]
	}
	return id, true
}

// lapsed reports whether e's lifetime ended before t.
func lapsed(e *pb.Entity, t uint64) bool {
	u := e.GetLifetime().GetUntil()
	return u.IsValid() && uint64(u.AsTime().UnixNano()) < t //nolint:gosec // after 1970
}

func (r *Recorder) snapshotRecs() []*recording {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]*recording(nil), r.recs...)
}

// overlaps says whether file i of files may hold messages accepted in
// [from, to]: its messages are from its start to the next one's, give or
// take fileSlack.
func overlaps(files []*segFile, i int, from, to uint64) bool {
	if files[i].start > addSat(to, fileSlack) {
		return false
	}
	if i+1 < len(files) && addSat(files[i+1].start, fileSlack) < from {
		return false
	}
	return true
}

// fileMay says whether file i of files may hold messages of [from, to] on
// a timeline.
func (r *Recorder) fileMay(files []*segFile, i int, tl Timeline, from, to uint64) bool {
	if tl == Accepted {
		return overlaps(files, i, from, to)
	}
	a, b, ok := r.freshSpan(files[i])
	return ok && a <= to && b >= from
}

// addSat is a+b, or the largest time when that overflows.
func addSat(a, b uint64) uint64 {
	if a > ^uint64(0)-b {
		return ^uint64(0)
	}
	return a + b
}

// scanRec calls f with the messages of the channels want selects of one
// recording whose time on tl is in [from, to], file by file, until f
// returns false.
func (r *Recorder) scanRec(ctx context.Context, rec *recording, tl Timeline, from, to uint64, want func(*chanInfo) bool, f func(*chanInfo, message) bool) error {
	return r.scanFiles(ctx, rec.snapshotFiles(), 0, tl, from, to, want, f)
}

// scanFiles is scanRec of files, from the one at first on.
func (r *Recorder) scanFiles(ctx context.Context, files []*segFile, first int, tl Timeline, from, to uint64, want func(*chanInfo) bool, f func(*chanInfo, message) bool) error {
	more := true
	for i := first; i < len(files); i++ {
		if !more || ctx.Err() != nil {
			break
		}
		if !r.fileMay(files, i, tl, from, to) {
			continue
		}
		ix, err := r.fileIndex(files[i])
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // deleted over budget meanwhile
			}
			return err
		}
		if err := ix.scanT(tl, from, to, want, func(c *chanInfo, m message) bool {
			more = f(c, m) && ctx.Err() == nil
			return more
		}); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return ctx.Err()
}

func topicIs(topic string) func(*chanInfo) bool {
	return func(c *chanInfo) bool { return c.topic == topic }
}

// readKeyframe is the keyframe a file starts with.
func (r *Recorder) readKeyframe(f *segFile) ([]byte, error) {
	if f.view != nil {
		return f.view.s.keyframe(f.view.k)
	}
	ix, err := r.fileIndex(f)
	if err != nil {
		return nil, err
	}
	var out []byte
	err = ix.scan(0, ^uint64(0), topicIs(TopicWorld), func(_ *chanInfo, m message) bool {
		if isKeyframeBatch(m.data) {
			out = m.data
		}
		return false
	})
	return out, err
}
