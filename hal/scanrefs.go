package hal

import "sync"

// sharedScan runs one platform scan for any number of watchers: start when
// the first one comes, stop when the last one goes.
//
// The count and the start or stop it calls for change under one lock. With
// the lock released in between, a release's stop could run after the next
// acquire's start and leave the scan off while a watcher counts. The lock is
// its own, not one the platform's callbacks take.
type sharedScan struct {
	mu    sync.Mutex
	refs  int
	start func()
	stop  func()
}

func (s *sharedScan) acquire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs++
	if s.refs == 1 {
		s.start()
	}
}

func (s *sharedScan) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs--
	if s.refs == 0 {
		s.stop()
	}
}
