package engine

import (
	"context"
	"sync"
	"time"

	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/trace"
)

type Bus struct {
	mu        sync.RWMutex
	consumers map[*Consumer]struct{}

	// tap sees every change, uncoalesced, before the consumers (the history
	// recorder). Set once at startup.
	tap func(entityID string, entity *pb.Entity, change pb.EntityChange)

	// versions of components, kept while diffWatchers > 0 (under mu)
	versions     *componentVersions
	diffWatchers int
}

// SetTap installs the function called synchronously for every change.
func (b *Bus) SetTap(f func(entityID string, entity *pb.Entity, change pb.EntityChange)) {
	b.mu.Lock()
	b.tap = f
	b.mu.Unlock()
}

func NewBus() *Bus {
	return &Bus{
		consumers: make(map[*Consumer]struct{}),
		versions:  newComponentVersions(),
	}
}

func (b *Bus) Register(c *Consumer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.consumers[c] = struct{}{}
	if c.sent != nil {
		b.diffWatchers++
	}
}

func (b *Bus) Unregister(c *Consumer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.consumers[c]; !ok {
		return
	}
	delete(b.consumers, c)
	if c.sent != nil {
		if b.diffWatchers--; b.diffWatchers == 0 {
			b.versions.reset()
		}
	}
}

// CloseAll cancels all consumers, forcing their WatchEntities streams to terminate.
func (b *Bus) CloseAll() {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for c := range b.consumers {
		if c.cancel != nil {
			c.cancel()
		}
	}
}

// ConsumerCount is the number of registered watchers.
func (b *Bus) ConsumerCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.consumers)
}

// Dirty notifies every consumer of a change. The span in ctx (if any) is the
// write that produced it; consumers continue its trace when they send.
func (b *Bus) Dirty(ctx context.Context, entityID string, entity *pb.Entity, change pb.EntityChange) {
	b.dirty(ctx, entityID, entity, change, true)
}

// DirtyUnrecorded notifies the consumers of a change the tap (the history
// recorder) does not see: one of only volatile state, like an entity's
// StreamComponent, which would otherwise record the whole entity again
// every time a stream's readers or last sample change.
func (b *Bus) DirtyUnrecorded(ctx context.Context, entityID string, entity *pb.Entity, change pb.EntityChange) {
	b.dirty(ctx, entityID, entity, change, false)
}

func (b *Bus) dirty(ctx context.Context, entityID string, entity *pb.Entity, change pb.EntityChange, tap bool) {
	sc := trace.SpanContextFromContext(ctx)
	priority := pb.Priority_PriorityRoutine
	if entity != nil && entity.Priority != nil {
		priority = *entity.Priority
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	if tap && b.tap != nil {
		b.tap(entityID, entity, change)
	}
	if b.diffWatchers > 0 {
		b.versions.update(entityID, entity, change)
	}
	now := time.Now()
	for c := range b.consumers {
		c.markDirtyAt(entityID, priority, change, entity, sc, now)
	}
}
