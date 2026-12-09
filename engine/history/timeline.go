package history

// Every stored value has two times: fresh, when it happened (the MCAP log
// time), and accepted, when this node accepted it (the publish time,
// EntityChangeEvent.now).
// Files and their chunks are in accepted order; the MCAP chunk index gives
// each chunk's fresh range, and the first message of each chunk its first
// accepted time.

import (
	"os"
	"time"

	pb "github.com/projectqai/proto/go"
)

// Timeline is the time the history is read on.
type Timeline = pb.HistoryTimeline

const (
	Fresh    = pb.HistoryTimeline_HistoryTimelineFresh
	Accepted = pb.HistoryTimeline_HistoryTimelineAccepted
)

// realTimeFloor: a fresh before it is no time something happened. Default
// entities carry fresh values next to the epoch, versions that lose to any
// real change; reloaded while recording (a reset), they are recorded too.
const realTimeFloor = uint64(946684800) * uint64(time.Second) // 2000-01-01

// acceptSlack is how far out of accepted order messages may have been
// written (samples carry the time their hub accepted them)
const acceptSlack = uint64(5 * time.Second)

// timeOf is a message's time on a timeline.
func timeOf(tl Timeline, m message) uint64 {
	if tl == Accepted {
		return m.pubT
	}
	return m.logT
}

// fillPub reads the accepted time of each chunk's first message, once: the
// first message record of each chunk, by its message index.
func (ix *fileIndex) fillPub() {
	ix.pubOnce.Do(func() {
		var f *os.File
		defer func() {
			if f != nil {
				_ = f.Close()
			}
		}()
		for i, c := range ix.chunks {
			if c.pubKnown {
				continue
			}
			first, last := ^uint64(0), uint64(0)
			for _, es := range c.index {
				for _, e := range es {
					first, last = min(first, e.off), max(last, e.off)
				}
			}
			if first == ^uint64(0) {
				continue
			}
			if f == nil {
				var err error
				if f, err = os.Open(ix.path); err != nil {
					return
				}
			}
			if pub, ok := pubAt(f, c, first); ok {
				c.pub0, c.pubKnown = pub, true
			}
			if i == len(ix.chunks)-1 {
				if pub, ok := pubAt(f, c, last); ok {
					ix.lastPub = max(ix.lastPub, pub)
				}
			}
		}
	})
}

// pubAt is the publish time of the message record at off in a chunk.
func pubAt(f *os.File, c *chunkInfo, off uint64) (uint64, bool) {
	var b [recordHeader + messageBody]byte
	if _, err := f.ReadAt(b[:], c.recordsOff()+int64(off)); err != nil { //nolint:gosec // an offset
		return 0, false
	}
	if b[0] != opMessage {
		return 0, false
	}
	return le.Uint64(b[recordHeader+2+4+8:]), true
}

// lastAccepted is the accepted time of the file's last message.
func (ix *fileIndex) lastAccepted() uint64 {
	ix.fillPub()
	return ix.lastPub
}

// scanT is scan on a timeline: the messages whose time on tl is in
// [from, to]. On the accepted timeline, chunks are skipped by the accepted
// times of their first messages.
func (ix *fileIndex) scanT(tl Timeline, from, to uint64, want func(*chanInfo) bool, f func(*chanInfo, message) bool) error {
	if tl != Accepted {
		return ix.scan(from, to, want, f)
	}
	ix.fillPub()
	file, err := os.Open(ix.path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	more := true
	for i, c := range ix.chunks {
		if !more {
			break
		}
		if c.pubKnown && c.pub0 > addSat(to, acceptSlack) {
			break
		}
		if i+1 < len(ix.chunks) {
			if n := ix.chunks[i+1]; n.pubKnown && addSat(n.pub0, acceptSlack) < from {
				continue
			}
		}
		err := ix.readChunk(file, c, want, func(ci *chanInfo, m message) bool {
			if m.pubT < from || m.pubT > to {
				return true
			}
			more = f(ci, m)
			return more
		}, false)
		if err != nil {
			return err
		}
	}
	return nil
}

// scanChunks calls f with the messages of the channels want selects in the
// chunks at the given offsets, in file order.
func (ix *fileIndex) scanChunks(offs map[uint64]bool, want func(*chanInfo) bool, f func(*chanInfo, message) bool) error {
	if len(offs) == 0 {
		return nil
	}
	file, err := os.Open(ix.path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	more := true
	for _, c := range ix.chunks {
		if !more {
			break
		}
		if !offs[uint64(c.off)] { //nolint:gosec // an offset
			continue
		}
		if err := ix.readChunk(file, c, want, func(ci *chanInfo, m message) bool {
			more = f(ci, m)
			return more
		}, false); err != nil {
			return err
		}
	}
	return nil
}
