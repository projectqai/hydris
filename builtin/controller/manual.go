package controller

import (
	"context"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"log/slog"
	"sync"
	"time"
)

// ManualLinkTimeout is how long a driver acts on its last control frame. Senders
// run at 50 Hz, so this tolerates about a dozen lost frames before the vehicle
// fails safe.
const ManualLinkTimeout = 250 * time.Millisecond

const manualWatchRetry = 500 * time.Millisecond

// ManualInput is what a driver knows about its operator: the current command, or
// nothing if the operator let go or the link is lost.
type ManualInput struct {
	mu   sync.Mutex
	axes *pb.ManualControlAxes
	at   time.Time
}

// Axes returns the current command, nil if there is none.
func (m *ManualInput) Axes() *pb.ManualControlAxes {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.axes == nil || time.Since(m.at) > ManualLinkTimeout {
		return nil
	}
	return m.axes
}

func (m *ManualInput) set(axes *pb.ManualControlAxes) {
	m.mu.Lock()
	m.axes, m.at = axes, time.Now()
	m.mu.Unlock()
}

// WatchManualControl receives control frames for a vehicle until ctx ends,
// reconnecting as needed. onFrame, if set, is called for every new frame with the
// axes, or nil for a release. It is not called when the link is lost: drivers
// that need to act on that poll Axes.
//
// Frames are samples of the vehicle's target_manual_control, read through a
// stream session holding only the latest (buffer 1): each value read is a new
// frame, arbitrated by the engine (manual.admit).
func WatchManualControl(ctx context.Context, logger *slog.Logger, conn grpc.ClientConnInterface, entityID string, onFrame func(*pb.ManualControlAxes)) *ManualInput {
	in := &ManualInput{}
	streams := pb.NewStreamServiceClient(conn)
	go func() {
		for ctx.Err() == nil {
			// receive only returns when the session breaks
			if err := in.receive(ctx, streams, entityID, onFrame); ctx.Err() == nil {
				logger.Debug("manual control session ended", "entity", entityID, "error", err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(manualWatchRetry):
			}
		}
	}()
	return in
}

func (m *ManualInput) receive(ctx context.Context, streams pb.StreamServiceClient, entityID string, onFrame func(*pb.ManualControlAxes)) error {
	stream, err := streams.OpenRead(ctx, &pb.OpenStream{
		Read:   []*pb.StreamScope{{EntityId: entityID, Component: pb.EntityComponent_EntityComponentTargetManualControl}},
		Buffer: proto.Uint32(1),
	})
	if err != nil {
		return err
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			return err
		}
		for _, v := range resp.GetValues().GetValues() {
			tmc := v.GetTargetManualControl()
			if tmc == nil {
				continue
			}
			if u := v.GetLifetime().GetUntil(); u.IsValid() && !u.AsTime().After(time.Now()) {
				continue // lapsed on the way
			}
			var axes *pb.ManualControlAxes
			if len(tmc.Input) > 0 {
				axes = tmc.Input[0].GetAxes()
				if axes == nil {
					axes = &pb.ManualControlAxes{}
				}
			}
			m.set(axes)
			if onFrame != nil {
				onFrame(axes)
			}
		}
	}
}
