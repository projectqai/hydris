package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/engine/behavior"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Manual control frames are commands, not state: samples of
// target_manual_control. Arbitration between operators runs on them as
// they are written (manual.admit), and the node gives each its own receive
// time and a lifetime (Lifetime.until) of a fraction of a second, so a dead
// operator's last command lapses instead of lingering and a sender's clock
// doesn't matter. Frames do not reach head: the vehicle's controller and
// federation read them through sessions.

const (
	// how long a silent holder keeps others out. Longer than a driver's
	// link-loss timeout, so the vehicle fails safe before anyone can take over.
	manualHoldTimeout = time.Second
	// how long a frame lives
	manualFrameTTL = 500 * time.Millisecond
)

type manualHolder struct {
	session string
	last    time.Time
}

// manualHolders' zero value is ready to use.
type manualHolders struct {
	mu sync.Mutex
	by map[string]manualHolder
}

// sbSample is a sample split off a written entity: the entity carrying one
// sampled component n.
type sbSample struct {
	e *pb.Entity
	n int32
}

// splitSamples takes the samples off each entity of list: one entity per
// sampled component, with the entity's id and a copy of its lifetime.
// out[i] is nil for an entity that carried none. Manual control frames are
// arbitrated here: one not admitted is dropped, and an error rejects the
// whole write.
func (s *WorldServer) splitSamples(ctx context.Context, list []*pb.Entity) ([][]sbSample, error) {
	out := make([][]sbSample, len(list))
	actor := actorFromContext(ctx)
	for i, e := range list {
		var found []sbSample
		m := e.ProtoReflect()
		for _, fd := range componentFields(e) {
			n := int32(fd.Number())
			if !behavior.IsSampled(n) {
				continue
			}
			v := valueOf(e, fd)
			m.Clear(fd)
			if actor != "" {
				v.Controller = &pb.Controller{Origin: proto.String(actor)}
			}
			found = append(found, sbSample{e: v, n: n})
		}
		if found == nil {
			continue
		}
		if !isURLSafeID(e.Id) {
			return nil, connect.NewError(connect.CodeInvalidArgument,
				fmt.Errorf("entity id %q must be url safe and at most 250 bytes", e.Id))
		}
		out[i] = []sbSample{}
		for _, sm := range found {
			if sm.n == manualFrameProtoNum {
				ok, err := s.admitManual(ctx, sm.e)
				if err != nil {
					return nil, err
				}
				if !ok {
					continue
				}
			}
			out[i] = append(out[i], sm)
		}
	}
	return out, nil
}

// admitManual checks a manual control frame, arbitrates between operators,
// and gives an admitted frame its receive time and lifetime.
func (s *WorldServer) admitManual(ctx context.Context, e *pb.Entity) (bool, error) {
	s.l.RLock()
	es := s.head[e.Id]
	found := es != nil
	drivable := found && es.entity.ManualControl != nil
	s.l.RUnlock()
	switch {
	case !found:
		return false, connect.NewError(connect.CodeNotFound, fmt.Errorf("entity %s not found", e.Id))
	case !drivable:
		return false, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("entity %s cannot be driven", e.Id))
	}
	tmc := e.TargetManualControl
	accepted, err := s.manual.admit(ctx, e.Id, tmc)
	if err != nil || !accepted {
		return false, err
	}
	now := time.Now()
	e.TargetManualControl = &pb.TargetManualControlComponent{Input: tmc.Input, Session: tmc.Session, At: timestamppb.New(now)}
	// a frame keeps the fresh it has (one relayed by federation is the
	// same sample on every node), else the hub stamps it
	fresh := e.GetLifetime().GetFresh()
	e.Lifetime = &pb.Lifetime{From: timestamppb.New(now), Fresh: fresh, Until: timestamppb.New(now.Add(manualFrameTTL))}
	return true, nil
}

// admit decides whether a frame goes through: the first session to send holds
// the vehicle. A release from anyone but the holder is dropped, without error.
func (h *manualHolders) admit(ctx context.Context, id string, tmc *pb.TargetManualControlComponent) (bool, error) {
	session := tmc.GetSession()
	if session == "" {
		session = "actor:" + actorFromContext(ctx)
	}
	now := time.Now()

	h.mu.Lock()
	defer h.mu.Unlock()
	holder, held := h.by[id]
	held = held && now.Sub(holder.last) < manualHoldTimeout

	if len(tmc.Input) == 0 { // release
		if !held || holder.session != session {
			return false, nil
		}
		delete(h.by, id)
		return true, nil
	}
	if held && holder.session != session {
		return false, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s is being controlled by someone else", id))
	}
	if h.by == nil {
		h.by = map[string]manualHolder{}
	}
	h.by[id] = manualHolder{session: session, last: now}
	return true, nil
}
