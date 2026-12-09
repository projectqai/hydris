package reolink

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/controller"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

const controllerName = "reolink"

func init() {
	builtin.Register(controllerName, Run)
}

// Run publishes the Reolink service and, while discovery is enabled, finds
// Reolink cameras (without credentials) and offers them as unconfigured
// children. A camera is only connected once the user configures it with its
// credentials.
func Run(ctx context.Context, logger *slog.Logger, _ string) error {
	serviceEntityID := controllerName + ".service"

	if err := controller.Push(ctx, controllerName, &pb.Entity{
		Id:    serviceEntityID,
		Label: proto.String("Reolink Cameras"),
		Controller: &pb.Controller{
			Id: proto.String(controllerName),
		},
		Device: &pb.DeviceComponent{
			Category: proto.String("Cameras"),
			State:    pb.DeviceState_DeviceStateActive,
		},
		Configurable: &pb.ConfigurableComponent{
			Schema: serviceSchema(),
			SupportedDeviceClasses: []*pb.DeviceClassOption{
				{
					Class:       "camera",
					Label:       "Reolink Camera",
					Description: "A Reolink-branded IP camera reachable on the network. Hydris connects via the Reolink HTTP API for video, snapshots and PTZ control.",
				},
			},
		},
		Interactivity: &pb.InteractivityComponent{
			Icon: proto.String("camera"),
		},
	}); err != nil {
		return fmt.Errorf("push service entity: %w", err)
	}

	// The default config comes from defaults.yaml so a user's choice is
	// never overwritten on startup.
	go controller.Run(ctx, controllerName, serviceEntityID, func(ctx context.Context, entity *pb.Entity, ready func()) error { //nolint:errcheck // fire-and-forget goroutine
		cfg := parseServiceConfig(entity)
		logger.Info("service config updated", "discover", cfg.Discover)
		ready()

		if !cfg.Discover {
			<-ctx.Done()
			return nil
		}

		// Either watcher exiting on its own is a failure: stop the other and
		// let the framework restart both.
		wctx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan struct{}, 2)
		go func() { watchNetscanForCameras(wctx, logger); done <- struct{}{} }()
		go func() { watchDiscoveredCameras(wctx, logger); done <- struct{}{} }()
		<-done
		cancel()
		<-done
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("discovery watchers stopped")
	})

	classes := []controller.DeviceClass{
		{Class: "camera", Label: cameraLabel, Schema: cameraSchema()},
	}

	return controller.WatchChildren(ctx, controllerName, serviceEntityID, controllerName, classes, func(ctx context.Context, entityID string) error {
		return controller.Run(ctx, controllerName, entityID, func(ctx context.Context, entity *pb.Entity, ready func()) error {
			return runCamera(ctx, logger, entity, ready)
		})
	})
}

const cameraLabel = "Reolink Camera"
