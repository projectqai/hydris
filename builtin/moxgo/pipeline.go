package moxgo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/projectqai/hydris/pkg/detector"
	"github.com/projectqai/hydris/pkg/mediaserver"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// pipeline runs one detection pipeline: it claims a camera and runs
// pkg/detector on it with the backend's model.
type pipeline struct {
	logger  *slog.Logger
	id      string
	device  *pb.DeviceComponent // the pipeline entity's, for its state
	cfg     config
	world   pb.WorldServiceClient
	media   pb.MediaServiceClient
	streams pb.StreamServiceClient
	backend backend
	claims  *claims
}

// claimCamera finds the camera to run on and claims it.
func (d *pipeline) claimCamera(ctx context.Context) (*pb.Entity, error) {
	if d.cfg.Camera != "" {
		resp, err := d.world.GetEntity(ctx, &pb.GetEntityRequest{Id: d.cfg.Camera})
		if err != nil {
			return nil, fmt.Errorf("camera %q: %w", d.cfg.Camera, err)
		}
		if err := d.claims.claim(d.cfg.Camera, d.id); err != nil {
			return nil, err
		}
		return resp.GetEntity(), nil
	}

	cams, err := d.world.ListEntities(ctx, &pb.ListEntitiesRequest{Filter: &pb.EntityFilter{
		Component: []uint32{uint32(pb.EntityComponent_EntityComponentCamera)},
	}})
	if err != nil {
		return nil, fmt.Errorf("list cameras: %w", err)
	}
	// cameras other pipelines are configured for, running or not
	reserved := map[string]bool{}
	svc := serviceEntity
	siblings, err := d.world.ListEntities(ctx, &pb.ListEntitiesRequest{Filter: &pb.EntityFilter{
		Device: &pb.DeviceFilter{Parent: &svc},
	}})
	if err != nil {
		return nil, fmt.Errorf("list pipelines: %w", err)
	}
	for _, s := range siblings.GetEntities() {
		if s.GetId() == d.id {
			continue
		}
		for _, k := range []string{"camera", "microphone"} {
			if c := strings.TrimSpace(s.GetConfig().GetValue().GetFields()[k].GetStringValue()); c != "" {
				reserved[c] = true
			}
		}
	}
	return d.claims.pick(d.id, cams.GetEntities(), reserved, func(cam *pb.Entity) bool {
		s, err := detector.PickStream(cam, d.cfg.Stream)
		return err == nil && mediaserver.Grabbable(s.ContentType) == nil
	})
}

func (d *pipeline) run(ctx context.Context, ready func()) error {
	// a model that hears runs on a microphone, one that sees on a camera
	model, err := d.backend.model(ctx, d.cfg.Model, d.id)
	if err != nil {
		return err
	}
	defer d.backend.release(model)
	in, err := d.backend.input(ctx, model)
	if err != nil {
		return err
	}
	// the model's session opens before the first frame is taken, not in
	// its first detection, which would then cite a frame a second old. One
	// that cannot open now is tried again by each detection.
	if err := d.backend.warm(ctx, model); err != nil {
		d.logger.Warn("moxgo pipeline: model did not start", "model", model, "error", err)
	}
	if in.Type == "audio" {
		return d.runAudio(ctx, ready, model, in)
	}

	cam, err := d.claimCamera(ctx)
	if err != nil {
		return err
	}
	defer d.claims.release(cam.GetId(), d.id)

	stream, err := detector.PickStream(cam, d.cfg.Stream)
	if err != nil {
		return err
	}
	if err := mediaserver.Grabbable(stream.ContentType); err != nil {
		return fmt.Errorf("camera %q stream %d (%s): %w", cam.GetId(), stream.Index, stream.Entity, err)
	}

	logger := d.logger.With("camera", cam.GetId())
	logger.Info("moxgo pipeline running", "entity", stream.Entity, "content_type", stream.ContentType, "model", d.cfg.Model)
	ready()
	reported := false // the device state, once the model has run
	err = detector.Run(ctx, detector.Config{
		ID:            d.id,
		Controller:    controllerName,
		Camera:        cam.GetId(),
		Entity:        stream.Entity,
		Component:     stream.Component,
		Models:        []string{d.cfg.Model},
		EntityPrefix:  cam.GetId() + "~moxgo~",
		FPS:           d.cfg.FPS,
		MinConfidence: d.cfg.MinConfidence,
		Labels:        d.cfg.Labels,
		NoTracking:    !d.cfg.Tracking,
		RawFrames:     d.backend.rawFrames(),
		// halved while at least twice as wide as the model's pictures
		RawMaxWidth: rawMaxWidth(in.Width),
		Taxonomy:    taxonomyOf(d.cfg.Taxonomy),
		Logger:      logger,
	}, d.world, d.media, func(ctx context.Context, frame *pb.GrabFrameResponse) ([]detector.Detection, error) {
		dets, _, err := d.backend.detect(ctx, model, d.cfg.Prompts, frame)
		if err != nil {
			return nil, err
		}
		if !reported {
			reported = d.reportProvider(ctx, model)
		}
		out := make([]detector.Detection, len(dets))
		for i, x := range dets {
			out[i] = detector.Detection{Label: x.Label, ClassID: x.ClassID, Confidence: x.Confidence, X1: x.X1, Y1: x.Y1, X2: x.X2, Y2: x.Y2}
			if m := x.Mask; m != nil {
				out[i].Mask = &pb.ImageMask{X: m.X, Y: m.Y, Width: m.Width, Height: m.Height, Encoding: pb.ImageMaskEncoding_ImageMaskEncodingBitmap, Data: m.Bits}
			}
		}
		return out, nil
	})
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// reportProvider sets the pipeline device's state by the execution
// provider its model runs on: degraded on the CPU, which is a fraction of
// the speed of an NPU or GPU, active on anything else. It reports whether
// it knew the provider.
func (d *pipeline) reportProvider(ctx context.Context, model string) bool {
	ep, err := d.backend.provider(ctx, model)
	if err != nil || ep == "" {
		return false
	}
	dev := &pb.DeviceComponent{}
	if d.device != nil {
		dev = proto.CloneOf(d.device)
	}
	dev.State = pb.DeviceState_DeviceStateActive
	dev.Error = nil
	if strings.EqualFold(ep, "CPU") {
		dev.State = pb.DeviceState_DeviceStateDegraded
		dev.Error = proto.String(fmt.Sprintf("model %s runs on the CPU: no NPU or GPU execution provider for it here", model))
	}
	if _, err := d.world.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{Id: d.id, Device: dev}}}); err != nil {
		d.logger.Warn("moxgo pipeline: cannot report device state", "error", err)
		return false
	}
	d.logger.Info("moxgo pipeline execution provider", "model", model, "provider", ep, "state", dev.State.String())
	return true
}

// rawMaxWidth is the widest raw frame to ask for a model that takes
// pictures w wide: a frame is halved while that leaves it no narrower
// than w. 0 (w not known): full size.
func rawMaxWidth(w int) int {
	if w <= 0 {
		return 0
	}
	return 2*w - 1
}
