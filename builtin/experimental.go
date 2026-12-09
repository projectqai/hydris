package builtin

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/projectqai/hydris/goclient"
	pb "github.com/projectqai/proto/go"
)

// ExperimentalEntity holds the node's EXPERIMENTAL mode in its config,
// {"enabled": true}. The UI writes it from the command palette's konami code;
// the world keeps it like any other config. No entity, no config, or anything
// but enabled: true means the mode is off.
const ExperimentalEntity = "experimental.service"

type runFunc = func(ctx context.Context, logger *slog.Logger, serverURL string) error

// modeWatch sends the mode on modes, at least whenever it changes, until ctx
// is done or the watch fails.
type modeWatch = func(ctx context.Context, modes chan<- bool) error

// RegisterExperimental registers a builtin that runs only while the node is in
// EXPERIMENTAL mode: it starts when the config of experimental.service turns
// the mode on and is cancelled when the config turns it off or goes away.
func RegisterExperimental(name string, run runFunc) {
	Register(name, whileExperimental(func(ctx context.Context, modes chan<- bool) error {
		return watchExperimental(ctx, name, modes)
	}, run))
}

// watchExperimental watches experimental.service and sends the mode it says.
func watchExperimental(ctx context.Context, name string, modes chan<- bool) error {
	conn, err := BuiltinClientConn(name)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	id := ExperimentalEntity
	stream, err := goclient.WatchEntitiesWithRetry(ctx, pb.NewWorldServiceClient(conn), &pb.ListEntitiesRequest{
		Filter: &pb.EntityFilter{Id: &id},
	})
	if err != nil {
		return err
	}
	for {
		event, err := stream.Recv()
		if err != nil {
			return err
		}
		var on bool
		switch event.T {
		case pb.EntityChange_EntityChangeUpdated, pb.EntityChange_EntityChangeReplaced:
			on = experimentalEnabled(event.Entity)
		case pb.EntityChange_EntityChangeExpired, pb.EntityChange_EntityChangeUnobserved:
			on = false
		default:
			continue
		}
		select {
		case modes <- on:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func experimentalEnabled(e *pb.Entity) bool {
	return e.GetConfig().GetValue().GetFields()["enabled"].GetBoolValue()
}

func whileExperimental(watch modeWatch, run runFunc) runFunc {
	return func(ctx context.Context, logger *slog.Logger, serverURL string) error {
		wctx, wcancel := context.WithCancel(ctx)
		defer wcancel()
		modes := make(chan bool)
		werr := make(chan error, 1)
		go func() { werr <- watch(wctx, modes) }()

		var (
			on     bool
			cancel context.CancelFunc
			done   chan error // nil while not running
		)
		stop := func() {
			if cancel != nil {
				cancel()
				<-done
				cancel, done = nil, nil
			}
		}
		defer stop()

		for {
			select {
			case v := <-modes:
				if v == on {
					continue
				}
				on = v
				if !on {
					logger.Info("experimental mode off, stopping")
					stop()
					continue
				}
				logger.Info("experimental mode on, starting")
				rctx, rcancel := context.WithCancel(ctx)
				cancel = rcancel
				done = make(chan error, 1)
				go func() { done <- run(rctx, logger, serverURL) }()
			case err := <-done:
				cancel()
				cancel, done = nil, nil
				return err
			case err := <-werr:
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("watch %s: %w", ExperimentalEntity, err)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}
