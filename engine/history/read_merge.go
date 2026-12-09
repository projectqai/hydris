package history

// Reading several recordings as one, in time order.

import (
	"context"
	"errors"
	"hash/maphash"
	"log/slog"
	"os"
	"slices"
	"sort"
)

// timed is a message of one of several recordings being merged in time
// order: t its time on the timeline read.
type timed struct {
	t, fresh, acc uint64
	rec           int // its recording, of those merged
	topic         string
	meta          map[string]string
	data          []byte
}

// Read-ahead of merged: how many messages each recording's reader may be
// ahead of what f took. Frames are large (a second of video is megabytes)
// and a seek drops what was read ahead of it: few are read ahead.
const (
	aheadMessages = 256
	aheadFrames   = 4
)

// merged reads messages of several recordings at once and hands them to f
// in time order, until f returns false. read fills one recording's
// channel, of capacity ahead.
func merged(ctx context.Context, recs []*recording, ahead int, read func(ctx context.Context, rec *recording, out chan<- timed) error, f func(timed) bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	chans := make([]chan timed, len(recs))
	heads := make([]*timed, len(recs))
	for i, rec := range recs {
		chans[i] = make(chan timed, ahead)
		go func() {
			defer close(chans[i])
			if err := read(ctx, rec, chans[i]); err != nil && ctx.Err() == nil {
				slog.Warn("history: read", "recording", rec.id, "error", err)
			}
		}()
	}
	next := func(i int) {
		if m, ok := <-chans[i]; ok {
			heads[i] = &m
		} else {
			heads[i] = nil
		}
	}
	for i := range chans {
		next(i)
	}
	defer func() {
		cancel()
		for _, c := range chans {
			for range c {
			}
		}
	}()
	var d dupes
	for {
		best := -1
		for i, h := range heads {
			if h != nil && (best < 0 || h.t < heads[best].t) {
				best = i
			}
		}
		if best < 0 {
			return
		}
		if len(recs) == 1 || !d.dup(best, heads[best]) {
			m := *heads[best]
			m.rec = best
			if !f(m) {
				return
			}
		}
		next(best)
	}
}

// dupes finds what several recordings hold the same (an export imported
// beside what it was made of): a message at the same time on the same
// topic, of the same fresh and bytes, or a sample of the same fresh. The
// last of them reads, as with any two writers.
type dupes struct {
	t    uint64
	seen map[dupKey]int // → the recording it was read from
}

type dupKey struct {
	topic string
	fresh uint64
	sum   uint64
}

var dupSeed = maphash.MakeSeed()

// dup says whether m, read from recording rec, was read already from
// another at the same time.
func (d *dupes) dup(rec int, m *timed) bool {
	if d.seen == nil || m.t != d.t {
		d.t = m.t
		if d.seen == nil {
			d.seen = map[dupKey]int{}
		}
		clear(d.seen)
	}
	k := dupKey{topic: m.topic, fresh: m.fresh}
	if !isRawTopic(m.topic) {
		k.sum = maphash.Bytes(dupSeed, m.data)
	}
	if was, ok := d.seen[k]; ok && was != rec {
		return true
	}
	d.seen[k] = rec
	return false
}

func timedOf(tl Timeline, c *chanInfo, m message) timed {
	return timed{t: timeOf(tl, m), fresh: m.logT, acc: m.pubT, topic: c.topic, meta: c.meta, data: m.data}
}

func send(ctx context.Context, out chan<- timed, m timed) bool {
	select {
	case out <- m:
		return true
	case <-ctx.Done():
		return false
	}
}

// scanTo sends the messages want selects of a recording in [from, to] on
// tl into out, in the order stored.
func (r *Recorder) scanTo(ctx context.Context, rec *recording, tl Timeline, from, to uint64, want func(*chanInfo) bool, out chan<- timed) error {
	return r.scanRec(ctx, rec, tl, from, to, want, func(c *chanInfo, m message) bool {
		return send(ctx, out, timedOf(tl, c, m))
	})
}

// sortedRows sends the world rows (no keyframes) of a recording whose fresh
// is in [from, to] into out in the order of their fresh: each file's sorted,
// the files merged, a file joining once the rows sent reach its first.
func (r *Recorder) sortedRows(ctx context.Context, rec *recording, from, to uint64, out chan<- timed) error {
	type src struct {
		first uint64
		f     *segFile
	}
	var srcs []src
	files := rec.snapshotFiles()
	for i, f := range files {
		if !r.fileMay(files, i, Fresh, from, to) {
			continue
		}
		a, _, _ := r.freshSpan(f)
		srcs = append(srcs, src{max(a, from), f})
	}
	sort.SliceStable(srcs, func(i, j int) bool { return srcs[i].first < srcs[j].first })
	type rows struct {
		ms []timed
		i  int
	}
	var active []*rows
	load := func(f *segFile) error {
		ix, err := r.fileIndex(f)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		var ms []timed
		err = ix.scanT(Fresh, from, to, topicIs(TopicWorld), func(c *chanInfo, m message) bool {
			if !isKeyframeBatch(m.data) {
				ms = append(ms, timedOf(Fresh, c, m))
			}
			return ctx.Err() == nil
		})
		sort.SliceStable(ms, func(i, j int) bool { return ms[i].t < ms[j].t })
		if len(ms) > 0 {
			active = append(active, &rows{ms: ms})
		}
		return err
	}
	ni := 0
	for ctx.Err() == nil {
		best := -1
		for i, a := range active {
			if best < 0 || a.ms[a.i].t < active[best].ms[active[best].i].t {
				best = i
			}
		}
		if ni < len(srcs) && (best < 0 || srcs[ni].first <= active[best].ms[active[best].i].t) {
			if err := load(srcs[ni].f); err != nil {
				return err
			}
			ni++
			continue
		}
		if best < 0 {
			return nil
		}
		a := active[best]
		if !send(ctx, out, a.ms[a.i]) {
			return ctx.Err()
		}
		if a.i++; a.i == len(a.ms) {
			active = slices.Delete(active, best, best+1)
		}
	}
	return ctx.Err()
}
