// this is llm slop, dont bother reading it

package engine

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/projectqai/hydris/engine/meta"
	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func ptr[T any](v T) *T { return &v }

// testWorld creates a WorldServer with the given entities for testing
func testWorld(entities map[string]*pb.Entity) *WorldServer {
	w := &WorldServer{
		bus:      NewBus(),
		head:     make(map[string]*entityState),
		headView: make(map[string]*pb.Entity),
	}
	for _, e := range entities {
		w.initEntity(e)
	}
	return w
}

func assertContextErr(t *testing.T, err error) {
	t.Helper()
	if err != nil && err != context.DeadlineExceeded && err != context.Canceled {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestConsumer_DirtyAndPop(t *testing.T) {
	c := NewConsumer(nil, nil, nil)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e2", pb.Priority_PriorityImmediate, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	// Should pop High first
	id, change, priority, ok := c.popNext()
	if !ok || id != "e2" || priority != pb.Priority_PriorityImmediate {
		t.Errorf("expected e2/High, got %s/%v", id, priority)
	}
	if change.change != pb.EntityChange_EntityChangeUpdated {
		t.Errorf("expected Updated, got %v", change)
	}

	// Then Low
	id, _, priority, ok = c.popNext()
	if !ok || id != "e1" || priority != pb.Priority_PriorityRoutine {
		t.Errorf("expected e1/Low, got %s/%v", id, priority)
	}

	// Empty
	_, _, _, ok = c.popNext()
	if ok {
		t.Error("expected empty")
	}
}

func TestConsumer_PriorityOrder(t *testing.T) {
	c := NewConsumer(nil, nil, nil)

	c.markDirty("low", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("high", pb.Priority_PriorityImmediate, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("burst", pb.Priority_PriorityFlash, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	// Should come out Burst, High, Low
	expected := []string{"burst", "high", "low"}
	for _, exp := range expected {
		id, _, _, ok := c.popNext()
		if !ok || id != exp {
			t.Errorf("expected %s, got %s", exp, id)
		}
	}
}

func TestConsumer_MinPriorityFilter(t *testing.T) {
	limiter := &pb.WatchBehavior{
		MinPriority: ptr(pb.Priority_PriorityImmediate),
	}
	c := NewConsumer(nil, limiter, nil)

	c.markDirty("low", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("high", pb.Priority_PriorityImmediate, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	// Low should be filtered out
	id, _, _, ok := c.popNext()
	if !ok || id != "high" {
		t.Errorf("expected high, got %s", id)
	}

	_, _, _, ok = c.popNext()
	if ok {
		t.Error("expected empty, low should have been filtered")
	}
}

func TestConsumer_Coalescing(t *testing.T) {
	c := NewConsumer(nil, nil, nil)

	// Multiple updates to same entity
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	// Should only pop once
	_, _, _, ok := c.popNext()
	if !ok {
		t.Error("expected one entry")
	}

	_, _, _, ok = c.popNext()
	if ok {
		t.Error("expected empty after coalescing")
	}
}

func TestConsumer_PriorityChange(t *testing.T) {
	c := NewConsumer(nil, nil, nil)

	// Entity starts low, then becomes high priority
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e1", pb.Priority_PriorityImmediate, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	// Should only be in high, not low
	id, _, priority, ok := c.popNext()
	if !ok || id != "e1" || priority != pb.Priority_PriorityImmediate {
		t.Errorf("expected e1/High, got %s/%v", id, priority)
	}

	_, _, _, ok = c.popNext()
	if ok {
		t.Error("expected empty, entity should have moved from low to high")
	}
}

func TestConsumer_Signal(t *testing.T) {
	c := NewConsumer(nil, nil, nil)

	// Signal channel should be non-blocking
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	select {
	case <-c.signal:
		// Good
	default:
		t.Error("signal should have fired")
	}

	// Second markDirty shouldn't block even if signal not consumed
	c.markDirty("e2", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
}

func TestBus_Dirty(t *testing.T) {
	bus := NewBus()

	c1 := NewConsumer(nil, nil, nil)
	c2 := NewConsumer(nil, nil, nil)

	bus.Register(c1)
	bus.Register(c2)

	entity := &pb.Entity{Id: "e1", Priority: ptr(pb.Priority_PriorityImmediate)}
	bus.Dirty(context.Background(), "e1", entity, pb.EntityChange_EntityChangeUpdated)

	// Both consumers should have the entity dirty
	id1, _, _, ok1 := c1.popNext()
	id2, _, _, ok2 := c2.popNext()

	if !ok1 || id1 != "e1" {
		t.Error("c1 should have e1")
	}
	if !ok2 || id2 != "e1" {
		t.Error("c2 should have e1")
	}
}

func TestBus_Unregister(t *testing.T) {
	bus := NewBus()

	c := NewConsumer(nil, nil, nil)
	bus.Register(c)

	if len(bus.consumers) != 1 {
		t.Error("expected 1 consumer")
	}

	bus.Unregister(c)

	if len(bus.consumers) != 0 {
		t.Error("expected 0 consumers")
	}
}

func TestSenderLoop_Basic(t *testing.T) {
	entities := map[string]*pb.Entity{
		"e1": {Id: "e1"},
		"e2": {Id: "e2"},
	}
	world := testWorld(entities)
	c := NewConsumer(world, nil, nil)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e2", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent
	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Errorf("expected 2 sent, got %d", len(sent))
	}
}

func TestSenderLoop_Expiry(t *testing.T) {
	// Entity that's already expired but marked as Updated.
	// Consumer should NOT convert to Expired — only GC does that.
	expired := &pb.Entity{
		Id: "e1",
		Lifetime: &pb.Lifetime{
			Until: timestamppb.New(time.Now().Add(-time.Hour)),
		},
	}

	world := testWorld(map[string]*pb.Entity{"e1": expired})
	c := NewConsumer(world, nil, nil)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent
	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("expected 1 sent, got %d", len(sent))
	}
	if sent[0].T != pb.EntityChange_EntityChangeUpdated {
		t.Errorf("expected Updated, got %v", sent[0].T)
	}
}

func TestSenderLoop_EntityGone(t *testing.T) {
	// Entity not in head and change is Updated — should be skipped.
	// Only GC sends EntityChangeExpired.
	world := testWorld(map[string]*pb.Entity{}) // empty - entity is gone
	c := NewConsumer(world, nil, nil)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent
	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 0 {
		t.Fatalf("expected 0 sent, got %d", len(sent))
	}
}

func TestSenderLoop_BurstBypassesRateLimit(t *testing.T) {
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(1)), // 1 msg/sec = very slow
	}

	entities := map[string]*pb.Entity{
		"burst": {Id: "burst", Priority: ptr(pb.Priority_PriorityFlash)},
		"low":   {Id: "low", Priority: ptr(pb.Priority_PriorityRoutine)},
	}
	world := testWorld(entities)
	c := NewConsumer(world, limiter, nil)

	c.markDirty("burst", pb.Priority_PriorityFlash, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("low", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent
	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	time.Sleep(50 * time.Millisecond)

	// Burst should be sent immediately, Low should be waiting on rate limit
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 1 {
		t.Errorf("expected 1 sent (burst only), got %d", len(sent))
	}
	if sent[0].Entity.Id != "burst" {
		t.Errorf("expected burst, got %s", sent[0].Entity.Id)
	}
}

func TestSenderLoop_Filter(t *testing.T) {
	filter := &pb.EntityFilter{Id: proto.String("e1")}

	entities := map[string]*pb.Entity{
		"e1": {Id: "e1"},
		"e2": {Id: "e2"},
	}
	world := testWorld(entities)
	c := NewConsumer(world, nil, filter)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e2", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent
	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("expected 1 sent (filtered), got %d", len(sent))
	}
	if sent[0].Entity.Id != "e1" {
		t.Errorf("expected e1, got %s", sent[0].Entity.Id)
	}
}

func TestSenderLoop_SlowConsumerCoalesces(t *testing.T) {
	// Consumer limited to 10 msg/sec
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(10)),
	}

	entities := map[string]*pb.Entity{
		"e1": {Id: "e1"},
	}
	world := testWorld(entities)
	c := NewConsumer(world, limiter, nil)

	// Producer sends 100 updates to same entity rapidly
	for i := 0; i < 100; i++ {
		c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	var sent []*pb.EntityChangeEvent
	senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
		sent = append(sent, ev)
		return nil
	})
	assertContextErr(t, senderErr)

	// Should only send a few times due to coalescing, not 100
	if len(sent) > 5 {
		t.Errorf("expected coalescing to reduce sends, got %d", len(sent))
	}
	if len(sent) < 1 {
		t.Error("expected at least 1 send")
	}
}

func TestSenderLoop_SlowConsumerMultipleEntities(t *testing.T) {
	// Consumer limited to 5 msg/sec = 200ms between sends
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(5)),
	}

	entities := map[string]*pb.Entity{
		"e1": {Id: "e1"},
		"e2": {Id: "e2"},
		"e3": {Id: "e3"},
	}
	world := testWorld(entities)
	c := NewConsumer(world, limiter, nil)

	// Mark all dirty
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e2", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e3", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	var sent []*pb.EntityChangeEvent
	senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
		sent = append(sent, ev)
		return nil
	})
	assertContextErr(t, senderErr)

	// At 5 msg/sec over 500ms, should get about 2-3 messages
	if len(sent) > 4 {
		t.Errorf("rate limit not working, got %d sends in 500ms at 5/sec", len(sent))
	}
	if len(sent) < 1 {
		t.Error("expected at least 1 send")
	}
}

func TestBus_DirtyNeverBlocks(t *testing.T) {
	bus := NewBus()

	// Create consumer with very slow rate limit
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(1)),
	}
	c := NewConsumer(nil, limiter, nil)
	bus.Register(c)

	entity := &pb.Entity{Id: "e1", Priority: ptr(pb.Priority_PriorityRoutine)}

	// Rapidly mark dirty many times - should never block
	start := time.Now()
	for i := 0; i < 10000; i++ {
		bus.Dirty(context.Background(), "e1", entity, pb.EntityChange_EntityChangeUpdated)
	}
	elapsed := time.Since(start)

	// 10000 Dirty calls should complete in under 100ms (no blocking)
	if elapsed > 100*time.Millisecond {
		t.Errorf("Dirty blocked, took %v for 10000 calls", elapsed)
	}
}

func TestBus_ProducerFasterThanConsumer(t *testing.T) {
	// Slow consumer: 10 msg/sec
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(10)),
	}

	entities := map[string]*pb.Entity{}
	world := testWorld(entities)
	c := NewConsumer(world, limiter, nil)

	bus := NewBus()
	bus.Register(c)

	// Start consumer
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	var sent []*pb.EntityChangeEvent
	var mu sync.Mutex

	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	// Producer rapidly creates 100 entities
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("e%d", i)
		entity := &pb.Entity{Id: id, Priority: ptr(pb.Priority_PriorityRoutine)}
		world.l.Lock()
		world.setEntity(id, entity, nil)
		world.l.Unlock()
		bus.Dirty(context.Background(), id, entity, pb.EntityChange_EntityChangeUpdated)
	}

	<-ctx.Done()

	mu.Lock()
	numSent := len(sent)
	mu.Unlock()

	// At 10 msg/sec over 300ms, consumer should have sent about 2-4 messages
	t.Logf("sent %d of 100 entities in 300ms at 10/sec limit", numSent)
	if numSent > 10 {
		t.Errorf("rate limit not working, sent %d in 300ms at 10/sec", numSent)
	}
}

func TestConsumer_BurstPriorityUnderLoad(t *testing.T) {
	// Slow consumer
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(5)),
	}

	entities := map[string]*pb.Entity{
		"burst": {Id: "burst", Priority: ptr(pb.Priority_PriorityFlash)},
	}
	world := testWorld(entities)
	c := NewConsumer(world, limiter, nil)

	// Add many low priority items
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("low%d", i)
		world.l.Lock()
		world.setEntity(id, &pb.Entity{Id: id, Priority: ptr(pb.Priority_PriorityRoutine)}, nil)
		world.l.Unlock()
		c.markDirty(id, pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	}

	// Add burst priority
	c.markDirty("burst", pb.Priority_PriorityFlash, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent
	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	time.Sleep(50 * time.Millisecond)

	// Burst should be first
	mu.Lock()
	defer mu.Unlock()
	if len(sent) < 1 {
		t.Fatal("expected at least 1 send")
	}
	if sent[0].Entity.Id != "burst" {
		t.Errorf("expected burst to be first, got %s", sent[0].Entity.Id)
	}
}

func TestBus_DirtyNilEntity(t *testing.T) {
	bus := NewBus()
	c := NewConsumer(nil, nil, nil)
	bus.Register(c)

	// Dirty with nil entity should use default priority
	bus.Dirty(context.Background(), "e1", nil, pb.EntityChange_EntityChangeExpired)

	id, change, priority, ok := c.popNext()
	if !ok {
		t.Fatal("expected dirty entry")
	}
	if id != "e1" {
		t.Errorf("expected e1, got %s", id)
	}
	if priority != pb.Priority_PriorityRoutine {
		t.Errorf("expected PriorityLow for nil entity, got %v", priority)
	}
	if change.change != pb.EntityChange_EntityChangeExpired {
		t.Errorf("expected Expired, got %v", change)
	}
}

func TestConsumer_PriorityReserved0(t *testing.T) {
	c := NewConsumer(nil, nil, nil)

	// PriorityReserved0 is 0, should be treated as valid (though unusual)
	c.markDirty("e1", pb.Priority_PriorityUnspecified, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	// MinPriority defaults to PriorityLow (1), so Reserved0 (0) should be filtered
	_, _, _, ok := c.popNext()
	if ok {
		t.Error("PriorityReserved0 should be filtered out by default minPriority")
	}
}

func TestConsumer_MinPriorityAllowsReserved0(t *testing.T) {
	limiter := &pb.WatchBehavior{
		MinPriority: ptr(pb.Priority_PriorityUnspecified),
	}
	c := NewConsumer(nil, limiter, nil)

	c.markDirty("e1", pb.Priority_PriorityUnspecified, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	id, _, _, ok := c.popNext()
	if !ok || id != "e1" {
		t.Error("PriorityReserved0 should be allowed when minPriority is Reserved0")
	}
}

func TestSenderLoop_ContextAlreadyCancelled(t *testing.T) {
	world := testWorld(map[string]*pb.Entity{"e1": {Id: "e1"}})
	c := NewConsumer(world, nil, nil)
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	var sent []*pb.EntityChangeEvent
	err := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
		sent = append(sent, ev)
		return nil
	})

	if err != context.Canceled {
		t.Errorf("expected context.Canceled, got %v", err)
	}
	if len(sent) != 0 {
		t.Errorf("expected no sends with cancelled context, got %d", len(sent))
	}
}

func TestSenderLoop_ContextCancelledDuringRateLimit(t *testing.T) {
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(1)), // Very slow
	}

	entities := map[string]*pb.Entity{
		"e1": {Id: "e1"},
		"e2": {Id: "e2"},
	}
	world := testWorld(entities)
	c := NewConsumer(world, limiter, nil)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e2", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithCancel(context.Background())

	var sent []*pb.EntityChangeEvent
	done := make(chan error)
	go func() {
		done <- c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			sent = append(sent, ev)
			return nil
		})
	}()

	// Wait for first send, then cancel
	time.Sleep(50 * time.Millisecond)
	cancel()

	err := <-done
	if err != context.Canceled {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestBus_ConcurrentDirty(t *testing.T) {
	bus := NewBus()
	c := NewConsumer(nil, nil, nil)
	bus.Register(c)

	// Concurrent Dirty from multiple goroutines
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "e" + string(rune('a'+i%26))
			entity := &pb.Entity{Id: id, Priority: ptr(pb.Priority_PriorityRoutine)}
			for j := 0; j < 100; j++ {
				bus.Dirty(context.Background(), id, entity, pb.EntityChange_EntityChangeUpdated)
			}
		}(i)
	}
	wg.Wait()

	// Should not have panicked, and should have some dirty entries
	count := 0
	for {
		_, _, _, ok := c.popNext()
		if !ok {
			break
		}
		count++
	}

	// 26 unique entity IDs (a-z)
	if count > 26 {
		t.Errorf("expected at most 26 unique entities, got %d", count)
	}
	if count == 0 {
		t.Error("expected some dirty entities")
	}
}

func TestSenderLoop_AllEntitiesFiltered(t *testing.T) {
	filter := &pb.EntityFilter{Id: proto.String("nonexistent")}

	entities := map[string]*pb.Entity{
		"e1": {Id: "e1"},
		"e2": {Id: "e2"},
	}
	world := testWorld(entities)
	c := NewConsumer(world, nil, filter)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e2", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var sent []*pb.EntityChangeEvent
	senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
		sent = append(sent, ev)
		return nil
	})
	assertContextErr(t, senderErr)

	// All filtered, nothing sent
	if len(sent) != 0 {
		t.Errorf("expected 0 sends (all filtered), got %d", len(sent))
	}
}

func TestSenderLoop_EntityReMarkedDuringLoop(t *testing.T) {
	entities := map[string]*pb.Entity{
		"e1": {Id: "e1", Label: ptr("v0")},
	}
	world := testWorld(entities)
	c := NewConsumer(world, nil, nil)

	version := 0
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	var sent []*pb.EntityChangeEvent
	var mu sync.Mutex

	done := make(chan struct{})
	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()

			// Re-mark dirty after first send
			if version == 0 {
				version++
				world.l.Lock()
				world.setEntity("e1", &pb.Entity{Id: "e1", Label: ptr("v1")}, nil)
				world.l.Unlock()
				c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
			}
			return nil
		})
		assertContextErr(t, senderErr)
		close(done)
	}()

	// Wait for sender loop to finish
	<-done

	mu.Lock()
	numSent := len(sent)
	mu.Unlock()

	// Should have sent at least twice (initial + re-marked)
	if numSent < 2 {
		t.Errorf("expected at least 2 sends, got %d", numSent)
	}
}

func TestBus_UnregisterDuringSenderLoop(t *testing.T) {
	entities := map[string]*pb.Entity{
		"e1": {Id: "e1"},
	}
	world := testWorld(entities)

	bus := NewBus()
	c := NewConsumer(world, nil, nil)
	bus.Register(c)

	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	done := make(chan error)
	go func() {
		done <- c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error { return nil })
	}()

	// Unregister while loop is running
	time.Sleep(10 * time.Millisecond)
	bus.Unregister(c)

	// Should complete without panic
	<-done
}

func TestConsumer_RateLimiterZero(t *testing.T) {
	// MaxRateHz = 0 should mean unlimited
	limiter := &pb.WatchBehavior{
		MaxRateHz: ptr(float32(0)),
	}
	c := NewConsumer(nil, limiter, nil)

	if c.rateLimiter != nil {
		t.Error("rateLimiter should be nil when max=0")
	}
}

func TestExpireEntityPreservesComponents(t *testing.T) {
	// ExpireEntity sets Lifetime.Until on the existing entity in-place,
	// so a consumer filtered on component 50 (DeviceComponent) must
	// receive the expiry event with the full entity intact.
	device := &pb.Entity{
		Id: "device.ttyACM0",
		Device: &pb.DeviceComponent{
			Serial: &pb.SerialDevice{Path: proto.String("/dev/ttyACM0")},
		},
	}

	world := testWorld(map[string]*pb.Entity{device.Id: device})

	filter := &pb.EntityFilter{Component: []uint32{50}}
	c := NewConsumer(world, nil, filter)
	world.bus.Register(c)
	defer world.bus.Unregister(c)

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	go func() {
		senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
		assertContextErr(t, senderErr)
	}()

	// Expire the entity using the proper API path.
	_, err := world.ExpireEntity(context.Background(), peerRequest(&pb.ExpireEntityRequest{Id: device.Id}))
	if err != nil {
		t.Fatalf("ExpireEntity failed: %v", err)
	}

	// GC picks up the expired entity and fires EntityChangeExpired.
	time.Sleep(20 * time.Millisecond)
	world.GC()
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	var gotExpired bool
	for _, ev := range sent {
		if ev.Entity == nil {
			t.Error("received event with nil entity")
			continue
		}
		if ev.Entity.Device == nil {
			t.Errorf("event %v lost DeviceComponent", ev.T)
		}
		if ev.T == pb.EntityChange_EntityChangeExpired {
			gotExpired = true
		}
	}
	if !gotExpired {
		t.Error("never received EntityChangeExpired through component-50 filter")
	}
}

func TestPartialComponentExpiry_Unobserved(t *testing.T) {
	// Entity has Device + Geo. Consumer filters on component 50 (Device).
	// Only Device expires via per-component lifetime. After GC the entity
	// still exists (Geo survives) but no longer matches the filter, so
	// the consumer must receive EntityChangeUnobserved.
	past := time.Now().Add(-time.Second)
	entity := &pb.Entity{
		Id: "sensor.1",
		Device: &pb.DeviceComponent{
			Serial: &pb.SerialDevice{Path: proto.String("/dev/ttyACM0")},
		},
		Geo: &pb.GeoSpatialComponent{Latitude: 48.0, Longitude: 11.0},
	}

	world := testWorld(map[string]*pb.Entity{entity.Id: entity})

	// Manually set Device to expire in the past, Geo permanent.
	es := world.head[entity.Id]
	es.lifetimes[int32(pb.EntityComponent_EntityComponentDevice)] = meta.Component{Fresh: past, Until: past}
	es.lifetimes[int32(pb.EntityComponent_EntityComponentGeo)] = meta.Component{Fresh: past}

	filter := &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentDevice)}}
	c := NewConsumer(world, nil, filter)
	world.bus.Register(c)
	defer world.bus.Unregister(c)

	// Seed observed set — simulate that we already sent this entity.
	c.observed[entity.Id] = struct{}{}

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	go func() {
		_ = c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
	}()

	// GC should expire Device but keep Geo.
	time.Sleep(20 * time.Millisecond)
	world.GC()
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	var gotUnobserved bool
	for _, ev := range sent {
		if ev.T == pb.EntityChange_EntityChangeUnobserved {
			gotUnobserved = true
			if ev.Entity == nil {
				t.Error("Unobserved event should carry entity")
			}
		}
	}
	if !gotUnobserved {
		t.Errorf("expected EntityChangeUnobserved after Device expired; got events: %v", sent)
	}

	// Entity should still exist in head (Geo survives).
	if world.head[entity.Id] == nil {
		t.Error("entity should still exist in head after partial expiry")
	}
	if world.head[entity.Id].entity.Device != nil {
		t.Error("Device component should have been cleared")
	}
	if world.head[entity.Id].entity.Geo == nil {
		t.Error("Geo component should survive")
	}
}

func TestPartialComponentExpiry_ReappearAfterPush(t *testing.T) {
	// Same setup as TestPartialComponentExpiry_Unobserved: Device expires,
	// consumer gets Unobserved. Then a new Push adds Device back — the
	// consumer must receive EntityChangeUpdated again.
	past := time.Now().Add(-time.Second)
	entity := &pb.Entity{
		Id: "sensor.1",
		Device: &pb.DeviceComponent{
			Serial: &pb.SerialDevice{Path: proto.String("/dev/ttyACM0")},
		},
		Geo: &pb.GeoSpatialComponent{Latitude: 48.0, Longitude: 11.0},
	}

	world := testWorld(map[string]*pb.Entity{entity.Id: entity})

	// Device expires in the past, Geo permanent.
	es := world.head[entity.Id]
	es.lifetimes[int32(pb.EntityComponent_EntityComponentDevice)] = meta.Component{Fresh: past, Until: past}
	es.lifetimes[int32(pb.EntityComponent_EntityComponentGeo)] = meta.Component{Fresh: past}

	filter := &pb.EntityFilter{Component: []uint32{uint32(pb.EntityComponent_EntityComponentDevice)}}
	c := NewConsumer(world, nil, filter)
	world.bus.Register(c)
	defer world.bus.Unregister(c)

	// Seed observed set.
	c.observed[entity.Id] = struct{}{}

	var mu sync.Mutex
	var sent []*pb.EntityChangeEvent

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go func() {
		_ = c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
			mu.Lock()
			sent = append(sent, ev)
			mu.Unlock()
			return nil
		})
	}()

	// Phase 1: GC expires Device → Unobserved.
	time.Sleep(20 * time.Millisecond)
	world.GC()
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	var gotUnobserved bool
	for _, ev := range sent {
		if ev.T == pb.EntityChange_EntityChangeUnobserved {
			gotUnobserved = true
		}
	}
	mu.Unlock()
	if !gotUnobserved {
		t.Fatal("prerequisite failed: expected EntityChangeUnobserved after Device expired")
	}

	// Phase 2: Push Device back onto the entity.
	_, err := world.Push(context.Background(), peerRequest(&pb.EntityChangeRequest{
		Changes: []*pb.Entity{{
			Id: entity.Id,
			Device: &pb.DeviceComponent{
				Serial: &pb.SerialDevice{Path: proto.String("/dev/ttyACM1")},
			},
		}},
	}))
	if err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()

	var gotUpdated bool
	for _, ev := range sent {
		if ev.T == pb.EntityChange_EntityChangeUpdated && ev.Entity != nil && ev.Entity.Device != nil {
			gotUpdated = true
			if ev.Entity.Device.Serial.GetPath() != "/dev/ttyACM1" {
				t.Errorf("expected new device path, got %s", ev.Entity.Device.Serial.GetPath())
			}
		}
	}
	if !gotUpdated {
		t.Errorf("expected EntityChangeUpdated with Device after re-push; got events: %v", sent)
	}
}

func TestSenderLoop_SendError(t *testing.T) {
	world := testWorld(map[string]*pb.Entity{"e1": {Id: "e1"}})
	c := NewConsumer(world, nil, nil)
	c.markDirty("e1", pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})

	ctx := context.Background()

	testErr := fmt.Errorf("send failed")
	err := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
		return testErr
	})

	if err != testErr {
		t.Errorf("expected send error to propagate, got %v", err)
	}
}

func TestNewConsumer_Keepalive(t *testing.T) {
	limiter := &pb.WatchBehavior{
		KeepaliveIntervalMs: ptr(uint32(2000)),
	}
	c := NewConsumer(nil, limiter, nil)
	if c.keepalive == nil {
		t.Error("keepalive ticker should be created")
	}
	c.keepalive.Stop()
}

func TestNewConsumer_KeepaliveMinimum(t *testing.T) {
	// Keepalive below 1000ms should be clamped to 1000ms
	limiter := &pb.WatchBehavior{
		KeepaliveIntervalMs: ptr(uint32(100)),
	}
	c := NewConsumer(nil, limiter, nil)
	if c.keepalive == nil {
		t.Error("keepalive ticker should be created even for small values")
	}
	c.keepalive.Stop()
}

func TestNewConsumer_KeepaliveZero(t *testing.T) {
	limiter := &pb.WatchBehavior{
		KeepaliveIntervalMs: ptr(uint32(0)),
	}
	c := NewConsumer(nil, limiter, nil)
	if c.keepalive != nil {
		t.Error("keepalive should be nil when interval is 0")
	}
}

func TestSenderLoop_Keepalive(t *testing.T) {
	entities := map[string]*pb.Entity{
		"e1": {Id: "e1", Priority: ptr(pb.Priority_PriorityRoutine)},
	}
	world := testWorld(entities)

	// Keepalive at 1000ms (minimum)
	limiter := &pb.WatchBehavior{
		KeepaliveIntervalMs: ptr(uint32(1000)),
	}
	c := NewConsumer(world, limiter, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	var sent []*pb.EntityChangeEvent
	var mu sync.Mutex

	senderErr := c.SenderLoop(ctx, func(ev *pb.EntityChangeEvent) error {
		mu.Lock()
		sent = append(sent, ev)
		mu.Unlock()
		return nil
	})
	assertContextErr(t, senderErr)

	mu.Lock()
	numSent := len(sent)
	mu.Unlock()

	// Keepalive should requeue entities, so we should get at least 1 send
	if numSent < 1 {
		t.Errorf("expected at least 1 send from keepalive, got %d", numSent)
	}
}

// A watch of one entity ID drops changes to others as they are marked, except
// Flash ones, which are sent unfiltered. Or/Not can widen an ID filter, so it
// then queues everything as before.
func TestConsumer_IDOnlyFilterDropsOthers(t *testing.T) {
	routine := pb.Priority_PriorityRoutine
	queued := func(c *Consumer) map[string]bool {
		got := map[string]bool{}
		for {
			id, _, _, ok := c.popNext()
			if !ok {
				return got
			}
			got[id] = true
		}
	}

	c := NewConsumer(nil, nil, &pb.EntityFilter{Id: proto.String("e1")})
	c.markDirty("e1", routine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e2", routine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	c.markDirty("e3", pb.Priority_PriorityFlash, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	if got := queued(c); len(got) != 2 || !got["e1"] || !got["e3"] {
		t.Errorf("ID-only watch queued %v, want e1 and the Flash e3", got)
	}

	for _, f := range []*pb.EntityFilter{
		{Id: proto.String("e1"), Or: []*pb.EntityFilter{{Id: proto.String("e2")}}},
		{Id: proto.String("e1"), Not: &pb.EntityFilter{Id: proto.String("e3")}},
	} {
		c := NewConsumer(nil, nil, f)
		c.markDirty("e2", routine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
		if got := queued(c); !got["e2"] {
			t.Errorf("filter %v: e2 dropped at mark, want it queued", f)
		}
	}
}

// Dirty maps that grew in a burst are replaced once drained.
func TestConsumer_DirtyShrinksAfterBurst(t *testing.T) {
	c := NewConsumer(nil, nil, nil)
	for i := range shrinkDirtyAbove + 1 {
		c.markDirty(fmt.Sprintf("e%d", i), pb.Priority_PriorityRoutine, pb.EntityChange_EntityChangeUpdated, nil, trace.SpanContext{})
	}
	before := c.dirty[pb.Priority_PriorityRoutine]
	for {
		if _, _, _, ok := c.popNext(); !ok {
			break
		}
	}
	if reflect.ValueOf(c.dirty[pb.Priority_PriorityRoutine]).UnsafePointer() == reflect.ValueOf(before).UnsafePointer() || c.dirtyPeak != 0 {
		t.Error("drained burst queue kept its map")
	}
}
