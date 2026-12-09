package mediaserver

import (
	"sync"
	"sync/atomic"
	"time"
)

// playout is the delay synced subscriptions play at: one for every session
// of a server, so that every synced camera in every view shows the same
// instant. It is the largest any synced subscription of any session needs
// (session.need, margins included); at most maxSyncedDelay.
type playout struct {
	delay atomic.Int64 // ns

	mu       sync.Mutex
	sessions map[*session]struct{}
}

func newPlayout() *playout {
	p := &playout{sessions: map[*session]struct{}{}}
	p.delay.Store(int64(minPlayoutDelay))
	return p
}

// current is the delay synced frames play at now: a frame is shown this
// long after its fresh.
func (p *playout) current() time.Duration { return time.Duration(p.delay.Load()) }

func (p *playout) add(s *session) {
	p.mu.Lock()
	p.sessions[s] = struct{}{}
	p.mu.Unlock()
	p.update()
}

// remove forgets a session that closed: what it needed counts no more.
func (p *playout) remove(s *session) {
	p.mu.Lock()
	delete(p.sessions, s)
	p.mu.Unlock()
	p.update()
}

// update sets the delay from what every session needs now. It takes each
// session's lock: it must not be called with one held.
func (p *playout) update() {
	p.mu.Lock()
	defer p.mu.Unlock()
	var need time.Duration
	for s := range p.sessions {
		need = max(need, s.need())
	}
	p.delay.Store(int64(min(max(need, minPlayoutDelay), maxSyncedDelay)))
}
