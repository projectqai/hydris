package engine

import (
	"context"
	"sync"
	"time"

	"github.com/projectqai/hydris/pkg/metrics"
	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// dirtyEntry is a pending change for one entity. trace is the span of the
// write that produced it; invalid for keepalive re-sends, which continue no
// trace. queued is when the change was marked, so the drain latency (how long
// a change waited in this consumer before being sent) can be measured.
type dirtyEntry struct {
	change pb.EntityChange
	trace  trace.SpanContext
	queued time.Time
	// full forces the whole entity even for diff consumers (keepalives).
	full bool
}

type Consumer struct {
	world   *WorldServer
	limiter *pb.WatchBehavior
	filter  *pb.EntityFilter
	// onlyID is set when the filter matches a single entity ID and nothing
	// else can widen it (no Or, no Not): changes to any other entity are
	// dropped when they are marked rather than queued and filtered later.
	onlyID *string

	// actor and builtin identify the watcher, for the send spans.
	actor   string
	builtin string

	mu    sync.Mutex
	dirty [4]map[string]dirtyEntry // [priority]map[entityID]pending change
	// dirtyPeak is the most entries one dirty map held since the maps were
	// last made: Go maps keep their largest size, so after a burst they are
	// replaced once drained (see popNext).
	dirtyPeak        int
	expiredSnapshots map[string]*pb.Entity // last known entity for expired IDs
	observed         map[string]struct{}   // entity IDs sent to this client

	// sent is, for diff consumers, what this client holds of each entity:
	// the component version it was last sent at and which components it
	// has. Only touched by SenderLoop.
	sent map[string]sentState

	signal      chan struct{}
	cancel      context.CancelFunc // cancels SenderLoop's ctx; set by WatchEntities
	rateLimiter *time.Ticker
	keepalive   *time.Ticker
	heartbeat   *time.Ticker
}

func NewConsumer(world *WorldServer, limiter *pb.WatchBehavior, filter *pb.EntityFilter) *Consumer {
	c := &Consumer{
		world:   world,
		limiter: limiter,
		filter:  filter,
		signal:  make(chan struct{}, 1),
	}

	if filter != nil && filter.Id != nil && len(filter.Or) == 0 && filter.Not == nil {
		c.onlyID = filter.Id
	}

	c.resetDirty()
	c.expiredSnapshots = make(map[string]*pb.Entity)
	c.observed = make(map[string]struct{})
	if limiter.GetDiff() {
		c.sent = make(map[string]sentState)
	}

	if limiter != nil && limiter.MaxRateHz != nil && *limiter.MaxRateHz > 0 {
		interval := time.Duration(float64(time.Second) / float64(*limiter.MaxRateHz))
		c.rateLimiter = time.NewTicker(interval)
	}

	if limiter != nil && limiter.KeepaliveIntervalMs != nil && *limiter.KeepaliveIntervalMs > 0 {
		ms := *limiter.KeepaliveIntervalMs
		if ms < 1000 {
			ms = 1000
		}
		c.keepalive = time.NewTicker(time.Duration(ms) * time.Millisecond)
	}

	if interval := heartbeatInterval(limiter); interval > 0 {
		c.heartbeat = time.NewTicker(interval)
	}

	return c
}

const defaultHeartbeatInterval = 30 * time.Second

// heartbeatInterval returns how long a stream may stay idle before a
// heartbeat is sent. unset means the default, 0 disables heartbeats.
func heartbeatInterval(limiter *pb.WatchBehavior) time.Duration {
	if limiter == nil || limiter.HeartbeatIntervalMs == nil {
		return defaultHeartbeatInterval
	}
	ms := *limiter.HeartbeatIntervalMs
	if ms == 0 {
		return 0
	}
	return time.Duration(max(ms, 1000)) * time.Millisecond
}

func (c *Consumer) minPriority() pb.Priority {
	if c.limiter != nil && c.limiter.MinPriority != nil {
		return *c.limiter.MinPriority
	}
	return pb.Priority_PriorityRoutine
}

// shrinkDirtyAbove is the size past which drained dirty maps are replaced.
const shrinkDirtyAbove = 1024

// resetDirty makes empty dirty maps. Called with c.mu held, or before c is shared.
func (c *Consumer) resetDirty() {
	for i := range c.dirty {
		c.dirty[i] = make(map[string]dirtyEntry)
	}
	c.dirtyPeak = 0
}

func (c *Consumer) markDirty(entityID string, priority pb.Priority, change pb.EntityChange, entity *pb.Entity, sc trace.SpanContext) {
	c.markDirtyAt(entityID, priority, change, entity, sc, time.Now())
}

// markDirtyAt is markDirty for a change marked at now, so the bus reads the
// clock once per change rather than once per consumer.
func (c *Consumer) markDirtyAt(entityID string, priority pb.Priority, change pb.EntityChange, entity *pb.Entity, sc trace.SpanContext, now time.Time) {
	c.mark(entityID, priority, change, entity, sc, false, now)
}

func (c *Consumer) mark(entityID string, priority pb.Priority, change pb.EntityChange, entity *pb.Entity, sc trace.SpanContext, full bool, now time.Time) {
	if priority < c.minPriority() {
		return
	}
	// Flash changes are sent without the filter (SenderLoop), so they are kept.
	if c.onlyID != nil && entityID != *c.onlyID && priority != pb.Priority_PriorityFlash {
		return
	}

	c.mu.Lock()

	// just in case priority has changed, reseat it
	for p := range c.dirty {
		delete(c.dirty[p], entityID)
	}
	c.dirty[priority][entityID] = dirtyEntry{change: change, trace: sc, queued: now, full: full}
	c.dirtyPeak = max(c.dirtyPeak, len(c.dirty[priority]))

	if change == pb.EntityChange_EntityChangeExpired && entity != nil {
		c.expiredSnapshots[entityID] = entity
	} else {
		delete(c.expiredSnapshots, entityID)
	}

	c.mu.Unlock()

	select {
	case c.signal <- struct{}{}:
	default:
	}
}

func (c *Consumer) popNext() (entityID string, entry dirtyEntry, priority pb.Priority, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	minPri := c.minPriority()

	// Drain in priority order: Flash(3) -> Immediate(2) -> Routine(1) -> Unspecified(0)
	for p := pb.Priority_PriorityFlash; p >= pb.Priority_PriorityUnspecified; p-- {
		if p < minPri {
			continue
		}
		for id, ch := range c.dirty[p] {
			delete(c.dirty[p], id)
			return id, ch, p, true
		}
	}
	if c.dirtyPeak > shrinkDirtyAbove {
		c.resetDirty()
	}
	return "", dirtyEntry{}, 0, false
}

// send delivers one event and records how long it waited in the queue (from
// Dirty to drain). When the change came from a traced write, the delivery is
// a "watch.send" span under that write: it starts when the change was queued,
// marks the drain as an event, and ends when the stream write returns, so
// queueing and send time are both visible.
func (c *Consumer) send(ctx context.Context, sendFn func(*pb.EntityChangeEvent) error, entity *pb.Entity, change pb.EntityChange, entry dirtyEntry, ch changes) error {
	entity, change = c.diffFor(entity, change, entry.full, ch)
	ev := &pb.EntityChangeEvent{Entity: entity, T: change}
	drained := time.Now()
	queueLatency := drained.Sub(entry.queued)
	metrics.RecordWatchQueueLatency(queueLatency)
	sc := entry.trace
	if !sc.IsValid() || entity == nil {
		return sendFn(ev)
	}
	_, span := tracing.Tracer().Start(trace.ContextWithSpanContext(ctx, sc), "watch.send",
		trace.WithSpanKind(trace.SpanKindProducer), trace.WithTimestamp(entry.queued))
	defer span.End()
	if span.IsRecording() {
		attrs := []attribute.KeyValue{
			tracing.AttrEntityID.String(entity.Id),
			tracing.AttrChange.String(change.String()),
			attribute.Float64("hydris.watch.queue_ms", float64(queueLatency)/float64(time.Millisecond)),
		}
		if c.actor != "" {
			attrs = append(attrs, tracing.AttrActor.String(c.actor))
		}
		if c.builtin != "" {
			attrs = append(attrs, tracing.AttrBuiltin.String(c.builtin))
		}
		span.SetAttributes(attrs...)
		span.AddEvent("drained", trace.WithTimestamp(drained))
	}
	err := sendFn(ev)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

func (c *Consumer) SenderLoop(ctx context.Context, sendFn func(*pb.EntityChangeEvent) error) error {
	// nil channels block forever, so disabled tickers never fire
	var keepaliveC, heartbeatC <-chan time.Time
	if c.keepalive != nil {
		defer c.keepalive.Stop()
		keepaliveC = c.keepalive.C
	}
	if c.heartbeat != nil {
		defer c.heartbeat.Stop()
		heartbeatC = c.heartbeat.C
	}

	// heartbeats only go out when nothing else was sent for a full interval,
	// since every event already carries now
	sentSinceHeartbeat := false
	send := func(ev *pb.EntityChangeEvent) error {
		sentSinceHeartbeat = true
		return sendFn(ev)
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		entityID, entry, priority, ok := c.popNext()
		change := entry.change
		if !ok {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-c.signal:
			case <-keepaliveC:
				c.requeueAll()
			case <-heartbeatC:
				if !sentSinceHeartbeat {
					if err := sendFn(&pb.EntityChangeEvent{T: pb.EntityChange_EntityChangeHeartbeat}); err != nil {
						return err
					}
				}
				sentSinceHeartbeat = false
			}
			continue
		}

		// read before head: what head then holds is at least as new as the
		// versions, so a change is at worst sent twice, never missed
		var ch changes
		if c.sent != nil && change == pb.EntityChange_EntityChangeUpdated {
			ch = c.world.bus.versions.since(entityID, c.sent[entityID].seq)
		}
		entity := c.world.GetHead(entityID)

		if entity == nil && change == pb.EntityChange_EntityChangeExpired {
			c.mu.Lock()
			if snap, ok := c.expiredSnapshots[entityID]; ok {
				entity = snap
				delete(c.expiredSnapshots, entityID)
			} else {
				entity = &pb.Entity{Id: entityID}
			}
			c.mu.Unlock()
		}

		if priority == pb.Priority_PriorityFlash {
			if entity != nil || change == pb.EntityChange_EntityChangeExpired {
				if err := c.send(ctx, send, entity, change, entry, ch); err != nil {
					return err
				}
			}
			continue
		}

		if entity == nil && change != pb.EntityChange_EntityChangeExpired {
			continue
		}

		if entity != nil && c.filter != nil && !c.world.matchesEntityFilter(entity, c.filter) {
			// Entity no longer matches filter — send Unobserved if we previously sent it.
			if _, wasObserved := c.observed[entityID]; wasObserved {
				delete(c.observed, entityID)
				c.forget(entityID)
				if err := send(&pb.EntityChangeEvent{Entity: entity, T: pb.EntityChange_EntityChangeUnobserved}); err != nil {
					return err
				}
			}
			continue
		}

		if c.rateLimiter != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-c.rateLimiter.C:
			}
		}

		if change == pb.EntityChange_EntityChangeExpired {
			delete(c.observed, entityID)
		} else {
			c.observed[entityID] = struct{}{}
		}

		if err := c.send(ctx, send, entity, change, entry, ch); err != nil {
			return err
		}
	}
}

func (c *Consumer) requeueAll() {
	now := time.Now()
	c.world.l.RLock()
	for id, es := range c.world.head {
		e := es.entity
		priority := pb.Priority_PriorityRoutine
		if e.Priority != nil {
			priority = *e.Priority
		}
		c.mark(id, priority, pb.EntityChange_EntityChangeUpdated, e, trace.SpanContext{}, true, now)
	}
	c.world.l.RUnlock()
}

// forget drops what a diff consumer remembers about an entity.
func (c *Consumer) forget(id string) {
	if c.sent != nil {
		delete(c.sent, id)
	}
}

// sentState is what a diff consumer holds of an entity.
type sentState struct {
	seq   uint64  // component version it was last sent at
	comps compSet // the components it has
}

// diffFor returns what a diff consumer should receive for entity, and as
// what change. On updates that is only the components changed since this
// consumer was last sent the entity (ch, from the bus's component
// versions), plus id, lifetime and controller, as EntityChangeUpdated. The
// first send, keepalives, and updates where a component was removed (not
// expressible as a diff) carry the whole entity as EntityChangeReplaced.
// Non-diff consumers always get the entity unchanged.
func (c *Consumer) diffFor(entity *pb.Entity, change pb.EntityChange, full bool, ch changes) (*pb.Entity, pb.EntityChange) {
	if c.sent == nil || entity == nil {
		return entity, change
	}
	if change != pb.EntityChange_EntityChangeUpdated {
		c.forget(entity.Id)
		return entity, change
	}
	has := components(entity)
	last, seen := c.sent[entity.Id]
	c.sent[entity.Id] = sentState{seq: ch.seq, comps: has}
	if !seen || full || !ch.ok || !last.comps.minus(has).empty() {
		return entity, pb.EntityChange_EntityChangeReplaced
	}
	// a component the client lacks is sent even before its version is
	// recorded
	send := ch.changed
	added := has.minus(last.comps)
	send[0] |= added[0]
	send[1] |= added[1]
	out := &pb.Entity{Id: entity.Id, Lifetime: entity.Lifetime, Controller: entity.Controller}
	em, om := entity.ProtoReflect(), out.ProtoReflect()
	em.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if send.has(fd.Number()) {
			om.Set(fd, v)
		}
		return true
	})
	return out, pb.EntityChange_EntityChangeUpdated
}
