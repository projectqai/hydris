package observe

import (
	"testing"
	"time"
)

// The first track change of a quiet spell is pushed at once; the rest of a
// burst waits for one push when the interval has passed.
func TestThrottle(t *testing.T) {
	th := throttle{every: 500 * time.Millisecond}
	t0 := time.Unix(1000, 0)
	if push, _ := th.now(t0); !push {
		t.Fatal("first change held")
	}
	if push, wait := th.now(t0.Add(100 * time.Millisecond)); push || wait != 400*time.Millisecond {
		t.Fatalf("change in a burst: push %v wait %v, want held 400ms", push, wait)
	}
	if push, _ := th.now(t0.Add(500 * time.Millisecond)); !push {
		t.Fatal("change after the interval held")
	}
}
