package mediaserver

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	pb "github.com/projectqai/proto/go"
)

// Replay: a subscription that names an instant ("at") plays what was
// recorded from there instead of the live stream: the samples of its component,
// each read with the detections made from exactly it
// (HistoryService.ReadStream) and drawn into it (see annotate.go). It
// decodes from the keyframe before the instant and sends the picture at
// the instant, encoded on its own; played as recorded, it sends the frames
// from that keyframe up to the instant at once, so the picture shown is the
// one at the instant. Then it plays on at the
// recorded pace times its rate, or holds while paused. "seek" moves it.
//
// RTP time is the session's wall clock, not the recording's: it only grows,
// whatever the replay jumps to, so the browser plays on smoothly.
//
//	client → server
//	{"op":"subscribe","sub":"<id>","entity":"…","component":"video_frame|image","at":<unix ms>,"paused":false,"rate":1,"mode":"synced|aligned|live","timeline":"fresh|accepted"}
//
// Mode "live" (or "aligned") plays the frames as recorded, without detections drawn in.
// Timeline "accepted" (as known) places each frame at when this node
// accepted it (the recorded EntityChangeEvent.now), so cameras show as the
// node saw them, each later by its own delay; else (as happened) at its
// fresh, when it was captured, so cameras line up. Detections go with
// their frame either way.
//	{"op":"seek","sub":"<id>","at":<unix ms>,"paused":true,"rate":2,"timeline":"accepted"}

const (
	// replayPoll is how often a replay at the end of the recording looks
	// for what was recorded since
	replayPoll = 500 * time.Millisecond
	// replayBurstGap is the least RTP time between two frames of a replay:
	// the frames sent at once up to the instant are shown in turn, ending
	// at the instant; closer, a browser renders them as one and drops the rest
	replayBurstGap = h264Clock / 100
	// replayMaxAhead is how far a replay's RTP time may run ahead of the
	// wall clock; beyond it, sending waits. Frames due far in the future
	// are dropped by a receiver (Safari), and RTP time that ran ahead stays
	// ahead.
	replayMaxAhead = 250 * time.Millisecond
	// replayHeldBack is how far behind the wall clock frames of the
	// recording may still come in: the history holds a frame back until its
	// detections are recorded. An instant older than this with nothing
	// recorded near it was not recorded.
	replayHeldBack = 5 * time.Second
	// replayGap is how far from the instant the nearest recorded frame may
	// be for the picture to count as the instant's: farther, the stream was
	// not recorded then (the recorder ran, the stream was not produced)
	replayGap = 2 * time.Second
	// replayMaxLag is how far behind its schedule playback may fall (a fast
	// rate, a slow link) before it skips to the next keyframe
	replayMaxLag = 500 * time.Millisecond
	// replayFrameGap is the least wall time between two frames a replay
	// sends of what it encodes itself: faster than real time (a rate), it
	// shows what the timeline is at rather than every frame, as many as a
	// screen shows
	replayFrameGap = time.Second / 30
	// replayMaxStill: a replay that falls behind (it cannot read or decode
	// as fast as its rate) still shows a frame this often
	replayMaxStill = 250 * time.Millisecond
	// a paused replay of still images sends its picture this many times
	// more, this far apart, then every replayStillKeep
	replayStillRepeats = 8
	// replaySettle is how long a new replay waits, once its track is up,
	// for the client's view to attach
	replaySettle   = 400 * time.Millisecond
	replayStillGap = 150 * time.Millisecond
	// and then again this often, while it is held
	replayStillKeep = time.Second
)

// replayCtl is where a replay is told to go.
type replayCtl struct {
	mu      sync.Mutex
	at      time.Time
	paused  bool
	rate    float64
	tl      pb.HistoryTimeline
	changed chan struct{} // closed and replaced on every seek
}

type replayPos struct {
	at     time.Time
	paused bool
	rate   float64
	tl     pb.HistoryTimeline // what at, and the frames' times, are on
	moved  <-chan struct{}
}

func newReplayCtl(atMs int64, paused bool, rate float64, tl pb.HistoryTimeline) *replayCtl {
	c := &replayCtl{changed: make(chan struct{})}
	c.set(atMs, paused, rate, tl)
	return c
}

func (c *replayCtl) set(atMs int64, paused bool, rate float64, tl pb.HistoryTimeline) {
	if rate <= 0 {
		rate = 1
	}
	c.mu.Lock()
	c.at, c.paused, c.rate, c.tl = time.UnixMilli(atMs), paused, rate, tl
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
}

func (c *replayCtl) pos() replayPos {
	c.mu.Lock()
	defer c.mu.Unlock()
	return replayPos{at: c.at, paused: c.paused, rate: c.rate, tl: c.tl, moved: c.changed}
}

// timeline is the timeline a control message names: "accepted" (as known),
// else fresh (as happened).
func timeline(name string) pb.HistoryTimeline {
	if name == "accepted" {
		return pb.HistoryTimeline_HistoryTimelineAccepted
	}
	return pb.HistoryTimeline_HistoryTimelineFresh
}

// seek moves a replay subscription.
func (s *session) seek(id string, atMs int64, paused bool, rate float64, tl pb.HistoryTimeline) error {
	s.mu.Lock()
	sub := s.subs[id]
	s.mu.Unlock()
	if sub == nil || sub.replay == nil {
		return errors.New("no replay subscription " + id)
	}
	sub.replay.set(atMs, paused, rate, tl)
	return nil
}

// errMoved: the replay was told to go elsewhere.
var errMoved = errors.New("replay moved")

// replayLoop plays a replay subscription until it ends.
func (s *session) replayLoop(ctx context.Context, sub *subscription) error {
	enc, err := newRTPEncoder(sub.codec)
	if err != nil {
		return err
	}
	sub.synced.Store(!sub.raw) // its detections come with its frames, drawn in unless asked live
	// a paused replay sends its picture once: not before the client can
	// receive it, or it is dropped and the client shows nothing
	if !s.sendable(ctx, sub) {
		return ctx.Err()
	}
	// and its view: a native player (Android) attaches the surface it
	// draws on a moment after the track arrives, and drops what comes
	// before; a paused replay that starts on a keyframe sends one frame
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(replaySettle):
	}
	announced := false
	for {
		pos := sub.replay.pos()
		err := s.replayFrom(ctx, sub, enc, pos, &announced)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, errMoved) {
			return err
		}
	}
}

// replayFrom plays from one position until the replay is moved.
func (s *session) replayFrom(ctx context.Context, sub *subscription, enc rtpEncoder, pos replayPos, announced *bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-pos.moved:
			cancel()
		case <-ctx.Done():
		}
	}()
	moved := func() error {
		select {
		case <-pos.moved:
			return errMoved
		default:
			return ctx.Err()
		}
	}

	dets := newDetections(sub.entity, sub.component)
	sub.dets = dets
	sub.lastFrame = -1

	// recorded frames are decoded, their detections drawn in, and encoded;
	// frames this node cannot decode play as recorded, without them
	dec := &frameDecoder{}
	defer dec.close()
	b := &burner{}
	b.codec = sub.codec
	defer b.close()
	conv := newConverter(sub.codec)
	defer conv.close()
	// the recording's clock: frame times map to wall time from here
	anchorWall, anchorRec := time.Time{}, pos.at
	var lastDue, lastSent time.Time // of the last frame sent while playing
	// the last frame passed over to keep up, sent when nothing follows it
	// (the end of the recording): the picture there is the last one
	type passed struct {
		p   *Picture
		f   *sample
		t   time.Time
		fr  time.Time
		due time.Time
	}
	// a frame's time t is on the replay's timeline; its detections go by
	// its fresh (f.time()), which a picture keeps as its Ref.From
	var held *passed
	from, keyframe := pos.at, true
	atShown := false       // the instant's picture, or its absence, was decided
	var last time.Time     // the last frame read
	var sent time.Time     // the last frame sent
	var prev *Picture      // and its picture, annotated
	var prevBoxes []boxMsg // with what was drawn on it
	var prevRaw *sample    // or the frame, played as recorded
	// annotated, the frames from the keyframe up to the instant are only
	// decoded: the picture at the instant is encoded alone, starting on a
	// keyframe of its own, not after all those before it. before is the
	// last of them, not sent, and beforeT its time.
	var before *Picture
	var beforeT, beforeFresh time.Time
	// send draws a picture's detections in, if it is to be annotated (p),
	// and sends it
	send := func(p *Picture, f *sample, t, fresh time.Time, nalus [][]byte) error {
		_, boxes := dets.at(fresh)
		// a keyframe request: what is encoded here starts again with one;
		// video played as recorded recovers at its next keyframe
		if sub.wantKey.Swap(false) {
			b.forceKeyframe()
			conv.forceKeyframe()
		}
		b.target, conv.jpeg.target = sub.remb.Load(), sub.remb.Load()
		if p != nil {
			var err error
			if nalus, _, err = b.burn(p, boxes); err != nil {
				return err
			}
			if nalus == nil {
				return nil
			}
		}
		ts, ok := s.paceReplay(ctx, sub)
		if !ok {
			return moved()
		}
		if err := s.writeFrameAt(sub, enc, nalus, ts, time.Time{}, false); err != nil {
			return err
		}
		sent, prev, prevBoxes, prevRaw = t, p, boxes, nil
		if p == nil {
			prevRaw = f
		}
		if !*announced {
			*announced = true
			s.playing(sub)
		}
		return nil
	}
	// near says whether the picture last decoded or sent before the instant
	// is its picture, and sends it if it was not sent
	near := func() (bool, error) {
		if before != nil && pos.at.Sub(beforeT) <= replayGap {
			p, t, fresh := before, beforeT, beforeFresh
			before = nil
			return true, send(p, nil, t, fresh, nil)
		}
		return before == nil && !sent.IsZero() && pos.at.Sub(sent) <= replayGap, nil
	}
	// hold keeps the picture sent last shown until the replay is moved
	hold := func() error {
		s.holdStill(ctx, sub, enc, b, prev, prevBoxes, prevRaw, pos.moved)
		return moved()
	}
	gap := func() error {
		*announced = false
		s.state(sub.id, "gap", nil)
		if !pos.paused {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-pos.moved:
		}
		return moved()
	}
	for {
		next, err := s.conn.History.Read(ctx, sub.entity, sub.component, from, keyframe, pos.tl)
		if err != nil {
			if e := moved(); e != nil {
				return e
			}
			return err
		}
		got := false
		for {
			frames, err := next()
			if err != nil {
				if e := moved(); e != nil {
					return e
				}
				if !errors.Is(err, io.EOF) {
					return err
				}
				break
			}
			for _, rf := range frames {
				f := toSample(rf.GetEvent().GetEntity(), sub.component, sub.declared)
				if f == nil || f.ref.GetFrom() == nil {
					continue
				}
				fresh, t := f.time(), f.time()
				if pos.tl == pb.HistoryTimeline_HistoryTimelineAccepted && rf.GetEvent().GetNow().IsValid() {
					t = rf.GetEvent().GetNow().AsTime()
				}
				if !last.IsZero() && !t.After(last) {
					continue // read again after the end: seen already
				}
				got = true
				last = t
				// a frame no detection names may not have been analyzed: it
				// is shown with those of the analyzed frame nearest to it
				if len(rf.GetCiting()) > 0 {
					dets.record(fresh.UnixNano(), rf.GetCiting())
				}
				key := f.keyframe
				annotate := !sub.raw && Grabbable(f.contentType) == nil && canEncode(sub.codec)
				// played as recorded, an image is encoded only when it is
				// sent; video is passed on, and only dropped a group of
				// pictures at a time
				rawImage := !annotate && strings.HasPrefix(f.contentType, contentTypeJPEG)
				var p *Picture
				var nalus [][]byte
				if annotate {
					if p, err = dec.decode(f); err != nil {
						return err
					}
					if p == nil {
						continue // before the first keyframe, or no picture
					}
					if t.Before(pos.at) {
						before, beforeT, beforeFresh = p, t, fresh
						continue
					}
				} else if !rawImage {
					var isKey bool
					if nalus, isKey, err = conv.convert(f); err != nil {
						return err
					}
					if nalus == nil || (!dec.started && !isKey) {
						continue
					}
					dec.started = true // decoding starts at the keyframe
				}
				// the first frame at or after the instant: unless it is
				// at the instant, the instant's picture is the frame
				// before, the one current then, if it is near; else this
				// one if it is near; else the instant was not recorded
				if !atShown && !t.Before(pos.at) {
					atShown = true
					if t.After(pos.at) {
						ok, err := near()
						if err != nil {
							return err
						}
						switch {
						case ok && pos.paused:
							return hold()
						case !ok && t.Sub(pos.at) > replayGap:
							if err := gap(); err != nil {
								return err
							}
						}
					}
					before = nil // sent, or not the instant's picture
				}
				// frames before the instant go at once: they build up to
				// the picture at it
				if !t.Before(pos.at) {
					if !pos.paused {
						if anchorWall.IsZero() {
							// from the instant when its picture is out,
							// the one before; else from this one
							anchorWall, anchorRec = time.Now(), t
							if !sent.IsZero() && t.Sub(pos.at) <= replayGap {
								anchorRec = pos.at
							}
						}
						due := anchorWall.Add(time.Duration(float64(t.Sub(anchorRec)) / pos.rate))
						late := time.Since(due)
						if !key && late > replayMaxLag {
							// behind: frames that cannot all be shown in
							// time; on from the next keyframe
							dec.skipped()
							continue
						}
						// a frame encoded here is shown only when it is
						// what the timeline is at: not one a frame sent
						// was just before, nor one later frames are due
						// by already, unless nothing was shown for a while.
						// Video passed on goes at most as fast as frames
						// can be told apart (replayBurstGap): faster, the
						// rest of a group of pictures is dropped, so that
						// a fast rate shows the keyframes.
						switch {
						case lastDue.IsZero() || time.Since(lastSent) >= replayMaxStill:
						case annotate || rawImage:
							if due.Sub(lastDue) < replayFrameGap || late > replayFrameGap {
								held = &passed{p, f, t, fresh, due}
								continue
							}
						case due.Sub(lastDue) < time.Duration(replayBurstGap)*time.Second/h264Clock:
							dec.skipped()
							continue
						}
						lastDue = due
						if d := time.Until(due); d > 0 {
							timer := time.NewTimer(d)
							select {
							case <-ctx.Done():
								timer.Stop()
								return moved()
							case <-timer.C:
							}
						}
					}
				}
				if rawImage {
					if nalus, _, err = conv.convert(f); err != nil {
						return err
					}
					if nalus == nil {
						continue
					}
				}
				if err := send(p, f, t, fresh, nalus); err != nil {
					return err
				}
				lastSent, held = time.Now(), nil
				if pos.paused && !t.Before(pos.at) {
					// the picture at the instant is out: hold it
					return hold()
				}
			}
		}
		// the end of what is recorded so far: the frame passed over last is
		// the picture there, once due
		if h := held; h != nil {
			held = nil
			if d := time.Until(h.due); d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-ctx.Done():
					timer.Stop()
					return moved()
				case <-timer.C:
				}
			}
			var nalus [][]byte
			if h.p == nil {
				if nalus, _, err = conv.convert(h.f); err != nil {
					return err
				}
			}
			if h.p != nil || nalus != nil {
				if err := send(h.p, h.f, h.t, h.fr, nalus); err != nil {
					return err
				}
				lastSent = time.Now()
			}
		}
		// the end of what is recorded, before the instant: the last picture
		// before it is its picture if near, else it was not recorded, once
		// nothing more can come in for it
		if !atShown {
			ok, err := near()
			if err != nil {
				return err
			}
			switch {
			case ok:
				atShown = true
				if pos.paused {
					return hold()
				}
			case time.Since(pos.at) > replayHeldBack:
				atShown = true
				if err := gap(); err != nil {
					return err
				}
			}
		}
		// the end of the recording: what was recorded since, from the frame after the last
		if !last.IsZero() {
			from, keyframe = last.Add(time.Nanosecond), false
		}
		if !got {
			timer := time.NewTimer(replayPoll)
			select {
			case <-ctx.Done():
				timer.Stop()
				return moved()
			case <-timer.C:
			}
		}
	}
}

// holdStill keeps a paused replay's picture shown until it is moved. A
// still picture is sent again a few times: a player whose decoder hands out
// a picture only once more frames follow (browsers, hardware decoders),
// or whose view attaches after the first frame, would show nothing of a
// single one, and it keeps being sent now and then (replayStillKeep) for
// a view that attaches later. An annotated picture (p) is encoded again, next to nothing; a
// JPEG frame played as recorded (raw) too. Video played as recorded is not
// repeated (a frame of video cannot be sent twice); the frames up to the
// instant are several already.
func (s *session) holdStill(ctx context.Context, sub *subscription, enc rtpEncoder, b *burner, p *Picture, boxes []boxMsg, raw *sample, moved <-chan struct{}) {
	var again func() ([][]byte, error)
	switch {
	case p != nil:
		again = func() ([][]byte, error) {
			nalus, _, err := b.burn(p, boxes)
			return nalus, err
		}
	case raw != nil && strings.HasPrefix(raw.contentType, contentTypeJPEG):
		conv := newConverter(sub.codec)
		again = func() ([][]byte, error) {
			nalus, _, err := conv.convert(raw)
			return nalus, err
		}
	}
	for i := 0; again != nil; i++ {
		// a few times in quick succession, then now and then for as long
		// as it is held: a view that attaches to the track later (another
		// one sharing the subscription, a window opened afterwards) shows
		// only frames that come after it, and would stay black
		gap := replayStillGap
		if i >= replayStillRepeats {
			gap = replayStillKeep
		}
		select {
		case <-ctx.Done():
			return
		case <-moved:
			return
		case <-time.After(gap):
		}
		if nalus, err := again(); err == nil && nalus != nil {
			ts, ok := s.paceReplay(ctx, sub)
			if !ok {
				return
			}
			if s.writeFrameAt(sub, enc, nalus, ts, time.Time{}, false) != nil {
				return
			}
		}
	}
	select {
	case <-ctx.Done():
	case <-moved:
	}
}

// paceReplay waits until the next frame of a replay can go without its
// RTP time running more than replayMaxAhead ahead of the wall clock, and
// returns that time. False: ctx ended first.
func (s *session) paceReplay(ctx context.Context, sub *subscription) (uint32, bool) {
	ts := s.replayTS(sub)
	wall := s.rtpBase + uint32(int64(time.Since(s.epoch))*h264Clock/int64(time.Second)) //nolint:gosec // wraps as RTP time does
	ahead := time.Duration(int64(int32(ts-wall)) * int64(time.Second) / h264Clock)      //nolint:gosec // RTP time difference
	if wait := ahead - replayMaxAhead; wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return 0, false
		case <-t.C:
		}
	}
	return ts, true
}

// replayTS is the RTP time of the next frame of a replay: the session's wall
// clock, at least replayBurstGap after the last one sent, so that frames
// sent at once are each shown in turn.
func (s *session) replayTS(sub *subscription) uint32 {
	ts := s.rtpBase + uint32(int64(time.Since(s.epoch))*h264Clock/int64(time.Second)) //nolint:gosec // wraps as RTP time does
	if sub.sentTS && int32(ts-sub.lastTS) < replayBurstGap {                          //nolint:gosec // RTP time comparison
		ts = sub.lastTS + replayBurstGap
	}
	return ts
}
