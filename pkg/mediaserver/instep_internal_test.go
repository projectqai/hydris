package mediaserver

import (
	"context"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
)

// The cameras of a session play at one delay: the largest any of them
// needs (its stream's latency, as the engine measures it), capped at
// maxSyncedDelay; a live one counts for nothing.
func TestInStepDelay(t *testing.T) {
	s := testSession(newPlayout())
	s.delay.delay.Store(int64(minPlayoutDelay))
	webcam := &subscription{id: "webcam", aligned: true}
	reolink := &subscription{id: "reolink", aligned: true}
	live := &subscription{id: "live"}
	s.subs = map[string]*subscription{"webcam": webcam, "reolink": reolink, "live": live}

	webcam.streamLat.Store(int64(35 * time.Millisecond))
	reolink.streamLat.Store(int64(230 * time.Millisecond))
	live.streamLat.Store(int64(3 * time.Second)) // not in step: ignored
	s.updateSyncedDelay()
	if got, want := time.Duration(s.delay.delay.Load()), 230*time.Millisecond+playoutMargin; got != want {
		t.Errorf("delay = %v, want %v", got, want)
	}
	for _, sub := range []*subscription{webcam, reolink} {
		if mode, d := s.playout(sub); mode != modeSynced || d != time.Duration(s.delay.delay.Load()) {
			t.Errorf("%s plays %s %v", sub.id, mode, d)
		}
	}
	if mode, _ := s.playout(live); mode != modeLive {
		t.Errorf("live plays %s", mode)
	}

	// an undecodable stream plays live, so the client can draw on it
	reolink.undecoded.Store(true)
	if mode, _ := s.playout(reolink); mode != modeLive {
		t.Errorf("undecodable plays %s", mode)
	}
	reolink.undecoded.Store(false)

	// never more than maxSyncedDelay, however late a stream is
	reolink.streamLat.Store(int64(4 * time.Second))
	s.updateSyncedDelay()
	if got := time.Duration(s.delay.delay.Load()); got != maxSyncedDelay {
		t.Errorf("delay = %v, want the %v cap", got, maxSyncedDelay)
	}
}

// Holding frames back does not raise the delay: what a camera needs is how
// late its frames reach the engine, not how late they reach the session,
// which is late by the hold itself.
func TestInStepDelayNoFeedback(t *testing.T) {
	s := testSession(newPlayout())
	cam := &subscription{id: "cam", aligned: true}
	s.subs = map[string]*subscription{"cam": cam}
	cam.streamLat.Store(int64(100 * time.Millisecond))
	s.updateSyncedDelay()
	want := time.Duration(s.delay.delay.Load())
	ctx := context.Background()
	for range 5 {
		// a frame read only after the one before it was held
		s.holdUntil(ctx, cam, time.Now().Add(-want))
		s.updateSyncedDelay()
	}
	if got := time.Duration(s.delay.delay.Load()); got != want {
		t.Errorf("delay crept from %v to %v", want, got)
	}
}

// A frame is held until its fresh plus the delay; one already past it goes
// at once.
func TestHoldUntil(t *testing.T) {
	s := testSession(newPlayout())
	s.delay.delay.Store(int64(100 * time.Millisecond))
	sub := &subscription{aligned: true}
	ctx := context.Background()

	fresh := time.Now().Add(-40 * time.Millisecond)
	start := time.Now()
	if !s.holdUntil(ctx, sub, fresh) {
		t.Fatal("ctx ended")
	}
	if waited := time.Since(start); waited < 50*time.Millisecond || waited > 90*time.Millisecond {
		t.Errorf("waited %v, want ~60ms", waited)
	}

	start = time.Now()
	s.holdUntil(ctx, sub, time.Now().Add(-time.Second))
	if waited := time.Since(start); waited > 5*time.Millisecond {
		t.Errorf("late frame held %v", waited)
	}
}

// testSession is a session of a server whose playout delay is p.
func testSession(p *playout) *session {
	s := &session{subs: map[string]*subscription{}, delay: p}
	p.add(s)
	return s
}

// The delay is one for every view: a camera one session shows sets it for
// the others too, and it falls back once that session closes.
func TestPlayoutSharedBySessions(t *testing.T) {
	p := newPlayout()
	a, b := testSession(p), testSession(p)
	webcam := &subscription{id: "webcam", aligned: true}
	reolink := &subscription{id: "reolink", aligned: true}
	webcam.streamLat.Store(int64(35 * time.Millisecond))
	reolink.streamLat.Store(int64(230 * time.Millisecond))
	a.mu.Lock()
	a.subs["webcam"] = webcam
	a.mu.Unlock()
	b.mu.Lock()
	b.subs["reolink"] = reolink
	b.mu.Unlock()
	a.updateSyncedDelay()
	want := 230*time.Millisecond + playoutMargin
	if got := p.current(); got != want {
		t.Fatalf("delay %v, want %v from the other session's camera", got, want)
	}
	if _, d := a.playout(webcam); d != want {
		t.Errorf("the webcam's view plays at %v, want %v", d, want)
	}
	// b closes: only the webcam counts
	p.remove(b)
	if got, want := p.current(), 35*time.Millisecond+playoutMargin; got != want {
		t.Errorf("after the other view closed: %v, want %v", got, want)
	}
}

// A subscription in step that does not draw detections never has them
// drawn in, even when its stream is analyzed.
func TestInStepUndrawn(t *testing.T) {
	s := testSession(newPlayout())
	sub := &subscription{id: "cam", aligned: true, draw: false, dets: newDetections("cam", pb.EntityComponent_EntityComponentVideoFrame)}
	s.subs["cam"] = sub
	// its stream is analyzed now
	sub.dets.mu.Lock()
	sub.dets.mark(time.Now().UnixNano())
	sub.dets.latency = 300 * time.Millisecond
	sub.dets.mu.Unlock()
	s.updateSync(sub)
	if sub.synced.Load() {
		t.Fatal("its frames have detections drawn in")
	}
	if mode, d := s.playout(sub); mode != modeSynced || d != 300*time.Millisecond+playoutMargin {
		t.Errorf("plays %s %v, want in step at its stream's latency", mode, d)
	}
}
