package history

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
)

// The writer starts no file in a recording Clear is deleting: what is
// recorded while it clears, and after, lands in the new local recording.
func TestClearWhileRecording(t *testing.T) {
	a := startWorld(t, startNode(t), Options{})
	for i := range 20 {
		var stop atomic.Bool
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; !stop.Load(); j++ {
				a.set(track("flood", float64(j)))
			}
		}()
		a.r.Clear()
		stop.Store(true)
		wg.Wait()
		a.set(track("after", float64(i)))
		a.r.Flush()

		a.r.mu.RLock()
		local := a.r.local
		a.r.mu.RUnlock()
		local.mu.Lock()
		files := append([]*segFile(nil), local.files...)
		local.mu.Unlock()
		if len(files) == 0 {
			t.Fatalf("round %d: no file in the new local recording", i)
		}
		for _, f := range files {
			if !strings.HasPrefix(f.path, local.dir+string(filepath.Separator)) {
				t.Errorf("round %d: file %s outside %s", i, f.path, local.dir)
			}
			if _, err := os.Stat(f.path); err != nil {
				t.Errorf("round %d: the file written to is gone: %v", i, err)
			}
		}
		got := stateOn(t, a.r, ^uint64(0)>>1, Accepted)
		if got["after"].GetGeo().GetLatitude() != float64(i) {
			t.Errorf("round %d: what was recorded after Clear is lost: %v", i, keys(got))
		}
	}
}

// A file the writer opens for a row (no keyframe asked for yet, as after
// Clear) starts at that row's instant: the accepted timeline still has it.
func TestRowOpeningFileOnAccepted(t *testing.T) {
	w := &world{head: map[string]*pb.Entity{}}
	r, err := New(Options{Dir: t.TempDir(), Snapshot: w.snapshot, KeyframeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	w.r = r // Run is not started: nothing but the row opens a file
	t.Cleanup(func() { r.q <- item{kind: itemStop}; <-r.wdone })
	w.set(track("first", 1))
	r.Flush()
	if got := stateOn(t, r, ^uint64(0)>>1, Accepted); got["first"] == nil {
		t.Errorf("accepted state %v, want first", keys(got))
	}
}
