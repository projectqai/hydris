package engine

import (
	"testing"
	"time"
)

// A stream reports what is usual of late for its samples and for the
// changes citing them, whichever is larger: one late change does not raise
// it, though the maximum, what the history waits for, has it.
func TestStreamLatencyPercentile(t *testing.T) {
	st := &sbStream{}
	now := time.Now()
	for i := range 100 {
		at := now.Add(time.Duration(i) * 10 * time.Millisecond)
		st.observe(20*time.Millisecond, at, false) // samples: 20ms
		ms := 40 * time.Millisecond                // detections: 40ms
		if i == 50 {
			ms = 400 * time.Millisecond // one late
		}
		st.observe(ms, at, true)
	}
	at := now.Add(time.Second)
	if got := st.latencyMs(at); got != 40 {
		t.Errorf("reported latency %dms, want the citing changes' usual 40ms", got)
	}
	if got := st.latencyMax(at); got != 400 {
		t.Errorf("maximum %dms, want 400ms", got)
	}
	// long after, the latencies measured are forgotten
	if got := st.latencyMs(at.Add(sbLatencyRecent + time.Second)); got != 0 {
		t.Errorf("reported latency %dms after %v without any", got, sbLatencyRecent)
	}
}
