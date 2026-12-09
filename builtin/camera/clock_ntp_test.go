package camera

import (
	"testing"
	"time"
)

// A sender report's time is taken while it is plausible; otherwise frames
// are timed by arrival, and the times given out never run back.
func TestRTPClockSenderReports(t *testing.T) {
	c := newRTPClock()
	var ts uint32
	next := func(ntp time.Time, ok bool) time.Time {
		ts += 3000 // 30 fps at 90 kHz
		return c.atNTP(ts, ntp, ok, time.Now())
	}

	// a camera on our clock, its frames 200 ms old on arrival: believed
	for range 3 {
		capt := time.Now().Add(-200 * time.Millisecond)
		if got := next(capt, true); !got.Equal(capt) {
			t.Fatalf("plausible report not used: got %v, want %v", got, capt)
		}
	}

	// a camera an hour off: timed by arrival instead
	last := next(time.Now().Add(-200*time.Millisecond), true)
	got := next(time.Now().Add(-time.Hour), true)
	if !got.After(last) || time.Since(got) > time.Second {
		t.Errorf("hour-old report used: %v (last %v)", got, last)
	}

	// a report later than its frame's arrival: timed by arrival instead
	future := time.Now().Add(time.Second)
	if got := next(future, true); !got.Before(future.Add(-500 * time.Millisecond)) {
		t.Errorf("future report used: %v", got)
	}

	// back to a plausible report that lies before the arrival-timed frames:
	// clamped just after them, never back
	prev := next(time.Time{}, false)
	if got := next(time.Now().Add(-200*time.Millisecond), true); !got.After(prev) {
		t.Errorf("ran back: %v after %v", got, prev)
	}
}
