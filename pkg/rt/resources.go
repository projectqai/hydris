package rt

import "sync"

// resources holds what a runtime opened outside the VM: BLE connections,
// advertisement watches, serial ports. The platform keeps those alive
// on its own, so the runtime closes whatever its script left open when it
// ends, however it ends.
//
// A nil *resources tracks nothing: add returns the close function as is.
type resources struct {
	mu     sync.Mutex
	next   int
	open   map[int]func()
	closed bool
}

func newResources() *resources {
	return &resources{open: make(map[int]func())}
}

// add tracks close until the returned release is called. release closes
// the resource and stops tracking it; it may be called any number of times
// and concurrently with closeAll, and close runs once in all. Adding to a
// runtime that has already ended closes the resource at once, since a
// connect still in flight when the script stopped has nobody to close it.
func (r *resources) add(close func()) (release func()) {
	var once sync.Once
	closeOnce := func() { once.Do(close) }
	if r == nil {
		return closeOnce
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		closeOnce()
		return closeOnce
	}
	id := r.next
	r.next++
	r.open[id] = closeOnce
	r.mu.Unlock()

	return func() {
		r.mu.Lock()
		delete(r.open, id)
		r.mu.Unlock()
		closeOnce()
	}
}

// count reports how many resources are still open.
func (r *resources) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.open)
}

// closeAll closes every tracked resource. Later adds close at once.
func (r *resources) closeAll() {
	r.mu.Lock()
	r.closed = true
	open := r.open
	r.open = make(map[int]func())
	r.mu.Unlock()
	for _, c := range open {
		c()
	}
}
