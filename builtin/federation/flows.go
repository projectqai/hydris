package federation

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/projectqai/hydris/engine/behavior"
	"github.com/projectqai/hydris/pkg/streamwrite"
	pb "github.com/projectqai/proto/go"
)

// Samples cross a link on demand. For every entity with Routing and each
// sampled component read through sessions, the link
//
//   - reads it on its own side and writes it to the other side while the
//     other side has readers other than this link (up);
//   - reads it on the other side and writes it locally while its own side
//     has readers other than this link (down);
//   - stops once those readers are gone. The engine keeps a reader listed
//     for its linger after it left, so stopping here follows the linger.
//
// Readers are those of each side's StreamComponent. The link's sessions run
// as its actor on each side, so it finds itself among them and ignores
// itself. Samples keep their fresh; a node drops one it already accepted,
// by (entity, component, fresh), which ends any echo.
//
// Components that are not sampled cross with their entity, as before.

// side is one end of a link.
type side struct {
	streams pb.StreamServiceClient
	self    string // the actor the link is on this side
}

type flowKey struct {
	entity    string
	component pb.EntityComponent
	up        bool // read locally, written to the remote
}

type flows struct {
	ctx           context.Context
	logger        *slog.Logger
	local, remote side

	mu      sync.Mutex
	stopped bool
	// per side (index 0 local, 1 remote), by entity
	routed  [2]map[string]bool
	readers [2]map[string]map[pb.EntityComponent][]string
	running map[flowKey]context.CancelFunc
	wg      sync.WaitGroup
}

const flowRetry = 500 * time.Millisecond

func newFlows(ctx context.Context, logger *slog.Logger, local, remote side) *flows {
	f := &flows{ctx: ctx, logger: logger, local: local, remote: remote, running: map[flowKey]context.CancelFunc{}}
	for i := range 2 {
		f.routed[i] = map[string]bool{}
		f.readers[i] = map[string]map[pb.EntityComponent][]string{}
	}
	return f
}

// observe takes in an entity of one side as it is now, or that it is gone.
func (f *flows) observe(local bool, e *pb.Entity, present bool) {
	si := 1
	if local {
		si = 0
	}
	id := e.GetId()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		return
	}
	if present && e.Routing != nil {
		f.routed[si][id] = true
	} else {
		delete(f.routed[si], id)
	}
	var rs map[pb.EntityComponent][]string
	if present {
		for _, st := range e.GetStream().GetStreams() {
			if len(st.GetReaders()) == 0 || !behavior.IsSampled(int32(st.GetComponent())) {
				continue
			}
			if rs == nil {
				rs = map[pb.EntityComponent][]string{}
			}
			rs[st.GetComponent()] = st.GetReaders()
		}
	}
	if rs == nil {
		delete(f.readers[si], id)
	} else {
		f.readers[si][id] = rs
	}
	f.reconcileLocked(id)
}

// others reports whether readers has anyone but self.
func others(readers []string, self string) bool {
	return slices.ContainsFunc(readers, func(r string) bool { return r != self })
}

// reconcileLocked starts and stops the flows of one entity.
func (f *flows) reconcileLocked(id string) {
	want := map[flowKey]bool{}
	if f.routed[0][id] || f.routed[1][id] {
		for c, rs := range f.readers[1][id] {
			if others(rs, f.remote.self) {
				want[flowKey{id, c, true}] = true
			}
		}
		for c, rs := range f.readers[0][id] {
			if others(rs, f.local.self) {
				want[flowKey{id, c, false}] = true
			}
		}
	}
	for k, cancel := range f.running {
		if k.entity == id && !want[k] {
			cancel()
			delete(f.running, k)
		}
	}
	for k := range want {
		if _, ok := f.running[k]; ok {
			continue
		}
		ctx, cancel := context.WithCancel(f.ctx)
		f.running[k] = cancel
		src, dst := f.remote, f.local
		if k.up {
			src, dst = f.local, f.remote
		}
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			f.run(ctx, k, src, dst)
		}()
	}
}

// stop ends every flow and waits for them.
func (f *flows) stop() {
	f.mu.Lock()
	f.stopped = true
	for k, cancel := range f.running {
		cancel()
		delete(f.running, k)
	}
	f.mu.Unlock()
	f.wg.Wait()
}

// running reports whether a flow runs (for tests).
func (f *flows) isRunning(k flowKey) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.running[k]
	return ok
}

// run reads one component of an entity on src and writes what it reads to
// dst until ctx ends, reopening the read when it breaks. The retained
// samples come first, as for any reader.
func (f *flows) run(ctx context.Context, k flowKey, src, dst side) {
	for ctx.Err() == nil {
		err := f.copy(ctx, k, src, dst)
		if ctx.Err() != nil {
			return
		}
		f.logger.Debug("federation: stream read ended", "entity", k.entity, "component", k.component, "up", k.up, "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(flowRetry):
		}
	}
}

func (f *flows) copy(ctx context.Context, k flowKey, src, dst side) error {
	stream, err := src.streams.OpenRead(ctx, &pb.OpenStream{
		Read: []*pb.StreamScope{{EntityId: k.entity, Component: k.component}},
	})
	if err != nil {
		return err
	}
	w := streamwrite.New(dst.streams)
	defer w.Close()
	for {
		resp, err := stream.Recv()
		if err != nil {
			return err
		}
		var out []*pb.Entity
		for _, v := range resp.GetValues().GetValues() {
			// what this link wrote on src came from dst
			if v.GetController().GetOrigin() == src.self {
				continue
			}
			v.Controller = nil // dst stamps who wrote it
			out = append(out, v)
		}
		if len(out) == 0 {
			continue
		}
		if _, err := w.Write(ctx, out...); err != nil && ctx.Err() == nil {
			// a sample dst does not take (a manual control frame of
			// another operator) is dropped, the flow goes on: the next
			// write opens a new session
			f.logger.Debug("federation: stream write", "entity", k.entity, "component", k.component, "up", k.up, "error", err)
		}
	}
}
