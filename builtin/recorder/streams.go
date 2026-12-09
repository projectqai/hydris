package recorder

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/goclient"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// readAllStreams reads the samples of every entity of this node with video,
// images or audio (video_frame, image, audio_frame), until ctx ends,
// so that their producers produce and the engine records what they write
// (the recorder records every sample it accepts, read or not).
//
// Entities of other nodes (Controller.node another) are left out: reading
// them would keep a federation link pulling every remote stream all the
// time. Their samples are recorded here while someone here reads them
// anyway, and all the time on their own node when it records all streams.
func readAllStreams(ctx context.Context, logger *slog.Logger) error {
	conn, err := builtin.BuiltinClientConn(controllerName)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	world, streams := pb.NewWorldServiceClient(conn), pb.NewStreamServiceClient(conn)
	local := localNode(ctx, world)

	type reading struct {
		components string
		cancel     context.CancelFunc
	}
	readers := map[string]*reading{}
	defer func() {
		for _, r := range readers {
			r.cancel()
		}
	}()

	w, err := goclient.WatchEntitiesWithRetry(ctx, world, &pb.ListEntitiesRequest{Filter: &pb.EntityFilter{Or: []*pb.EntityFilter{
		{Component: []uint32{uint32(pb.EntityComponent_EntityComponentVideo)}},
		{Component: []uint32{uint32(pb.EntityComponent_EntityComponentImage)}},
		{Component: []uint32{uint32(pb.EntityComponent_EntityComponentAudio)}},
	}}})
	if err != nil {
		return err
	}
	logger.Info("recorder: reading every stream")
	for {
		ev, err := w.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		e := ev.GetEntity()
		if e == nil {
			continue
		}
		var components []pb.EntityComponent
		if ev.GetT() == pb.EntityChange_EntityChangeUpdated && isLocal(e, local) {
			if e.GetVideo() != nil {
				components = append(components, pb.EntityComponent_EntityComponentVideoFrame)
			}
			if e.GetImage() != nil {
				components = append(components, pb.EntityComponent_EntityComponentImage)
			}
			if e.GetAudio() != nil {
				components = append(components, pb.EntityComponent_EntityComponentAudioFrame)
			}
		}
		key := fmt.Sprint(components)
		old := readers[e.GetId()]
		if old != nil && old.components == key {
			continue
		}
		if old != nil {
			old.cancel()
			delete(readers, e.GetId())
		}
		if len(components) == 0 {
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		readers[e.GetId()] = &reading{components: key, cancel: cancel}
		go readStream(rctx, logger, streams, e.GetId(), components)
	}
}

// localNode is this node's id, "" when it has none.
func localNode(ctx context.Context, world pb.WorldServiceClient) string {
	resp, err := world.GetLocalNode(ctx, &pb.GetLocalNodeRequest{})
	if err != nil {
		return ""
	}
	return resp.GetNodeId()
}

// isLocal says whether e is this node's own: not one a federation link
// brought from another node. Without a node id, every entity is.
func isLocal(e *pb.Entity, node string) bool {
	n := e.GetController().GetNode()
	return node == "" || n == "" || n == node
}

// readStream reads components of an entity and lets the values go, again
// after a failure, until ctx ends.
func readStream(ctx context.Context, logger *slog.Logger, streams pb.StreamServiceClient, entity string, components []pb.EntityComponent) {
	scopes := make([]*pb.StreamScope, len(components))
	for i, c := range components {
		scopes[i] = &pb.StreamScope{EntityId: entity, Component: c}
	}
	for ctx.Err() == nil {
		s, err := streams.OpenRead(ctx, &pb.OpenStream{
			Read: scopes, SkipRetained: proto.Bool(true),
			Buffer: proto.Uint32(1), HeartbeatIntervalMs: proto.Uint32(0),
		})
		if err == nil {
			for {
				if _, err = s.Recv(); err != nil {
					break
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		logger.Debug("recorder: stream read ended", "entity", entity, "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}
