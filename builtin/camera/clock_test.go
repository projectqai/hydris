package camera

import (
	"testing"
	"time"
)

// A camera whose clock runs slow: frames arrive ever later after their
// media time. The capture times follow our clock instead of falling
// behind it until re-anchored.
func TestRTPClockFollowsDrift(t *testing.T) {
	c := newRTPClock()
	t0 := time.Unix(1000, 0)
	const fps = 10
	var lastLate time.Duration
	for i := 0; i <= 60*fps; i++ {
		now := t0.Add(time.Duration(i) * time.Second / fps)
		// 1% slow: after a minute its clock is 600ms behind ours
		ts := uint32(int64(i) * h264Clock / fps * 99 / 100) //nolint:gosec // test values
		lastLate = now.Sub(c.atNow(ts, now))
	}
	if lastLate < 0 || lastLate > 150*time.Millisecond {
		t.Fatalf("a minute on, frames are taken %s after capture; want within the window's drift", lastLate)
	}
}

// One frame arriving late (jitter) moves no capture time: the soonest
// arrival of the window places the clock.
func TestRTPClockIgnoresLateFrame(t *testing.T) {
	c := newRTPClock()
	t0 := time.Unix(1000, 0)
	var times []time.Time
	for i := 0; i < 20; i++ {
		now := t0.Add(time.Duration(i) * 100 * time.Millisecond)
		if i == 10 {
			now = now.Add(80 * time.Millisecond) // stuck in the network
		}
		times = append(times, c.atNow(uint32(i*9000), now)) //nolint:gosec // test values
	}
	for i := 1; i < len(times); i++ {
		if d := times[i].Sub(times[i-1]); d != 100*time.Millisecond {
			t.Fatalf("frame %d: %s after the one before, want 100ms", i, d)
		}
	}
}
