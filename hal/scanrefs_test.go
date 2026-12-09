package hal

import (
	"sync"
	"testing"
)

// TestSharedScanStaysOnWhileWatched churns watchers while one stays
// watching: the scan must be running at the end, and off once the last
// watcher has gone.
func TestSharedScanStaysOnWhileWatched(t *testing.T) {
	for range 200 {
		var mu sync.Mutex
		running := false
		set := func(v bool) func() {
			return func() {
				mu.Lock()
				running = v
				mu.Unlock()
			}
		}
		s := &sharedScan{start: set(true), stop: set(false)}

		s.acquire() // the watcher that stays
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					s.acquire()
					s.release()
				}
			}()
		}
		// the stayer leaves and comes back while the others churn
		s.release()
		s.acquire()
		wg.Wait()

		mu.Lock()
		on := running
		mu.Unlock()
		if !on {
			t.Fatal("scan off while a watcher is active")
		}
		s.release()
		if running {
			t.Fatal("scan on after the last watcher left")
		}
	}
}
