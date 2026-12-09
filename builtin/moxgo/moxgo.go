// Package moxgo runs object detection on camera streams with moxgo
// (https://github.com/aep/moxgo) and writes the results back.
//
// The service entity moxgo.service says where moxgo runs:
//
//   - embedded: inside hydris. Needs the ONNX Runtime shared library on the
//     node; models named by moxgo's registry are pulled on first use, and
//     models can come from hydris artifacts.
//   - server: a moxgo server (moxgo serve) at a URL.
//
// Unset, it is embedded.
//
// Each detection pipeline is a child device of class "pipeline". It runs on
// the camera it is configured for, or, without one, on the first camera
// that has a stream it can decode and no pipeline yet. It runs
// pkg/detector on one stream of the camera (the entity it is written to,
// see detector.PickStream): frames come decoded from the media server
// (MediaService.GrabFrame) as fast as the model gets through them, or at
// most fps times a second when that is set, and each frame's detections go
// to the world as detection entities naming that frame.
//
// A model is a moxgo model name (yolo11n, rf-detr-large, ...) or
// artifact://<entity id>: an artifact holding a moxgo model directory
// (manifest.json, model.onnx, label files) as zip, tar or tar.gz, or a bare
// ONNX file, taken to be a 640×640 YOLO detector with COCO classes.
//
// The media server decodes the stream: JPEG as it is, H264 with a hal video
// decoder (gaal).
package moxgo

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/artifacts"
	"github.com/projectqai/hydris/builtin/controller"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	controllerName = "moxgo"
	serviceEntity  = "moxgo.service"
	pipelineClass  = "pipeline"

	modeEmbedded = "embedded"
	modeServer   = "server"

	defaultURL           = "http://localhost:8080"
	defaultModel         = "yolo11n"
	defaultFPS           = 0.0 // as fast as the model goes
	defaultMinConfidence = 0.4
)

func init() {
	builtin.RegisterExperimental(controllerName, Run)
}

func mustStruct(m map[string]any) *structpb.Struct {
	s, err := structpb.NewStruct(m)
	if err != nil {
		panic(err)
	}
	return s
}

// serviceSchema offers mode embedded only when this build can run it.
func serviceSchema(embedded bool) *structpb.Struct {
	props := map[string]any{
		"url": map[string]any{
			"type": "string", "title": "Server URL", "default": defaultURL, "ui:order": 1,
			"description": "The moxgo server (moxgo serve).",
		},
	}
	if embedded {
		props["mode"] = map[string]any{
			"type": "string", "title": "Run moxgo", "enum": []any{modeEmbedded, modeServer}, "default": modeEmbedded, "ui:order": 0,
			"description": "embedded: inside hydris, needs ONNX Runtime on this node. server: a moxgo server (moxgo serve) at the URL below.",
		}
		props["url"].(map[string]any)["description"] = "The moxgo server, for mode server."
		props["library"] = map[string]any{
			"type": "string", "title": "ONNX Runtime library", "ui:order": 2,
			"description": "Path to libonnxruntime (.so, .dylib, .dll), for mode embedded. Unset: the system's.",
		}
	} else {
		props["mode"] = map[string]any{
			"type": "string", "title": "Run moxgo", "enum": []any{modeServer}, "default": modeServer, "ui:order": 0,
			"description": "This hydris build cannot run moxgo itself (static Linux binary); it uses a moxgo server.",
		}
	}
	return mustStruct(map[string]any{"type": "object", "properties": props})
}

func pipelineSchema(embedded bool) *structpb.Struct {
	modelHelp := "A moxgo model (yolo11n, yolo11s, rf-detr-large, ...) or artifact://<entity id> for a model stored as a hydris artifact."
	if !embedded {
		modelHelp = "A model the moxgo server has (yolo11n, yolo11s, rf-detr-large, ...)."
	}
	return mustStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"camera": map[string]any{
				"type": "string", "title": "Camera", "ui:order": 0,
				"description": "Entity id of the camera to run on. Unset: the first camera that has no moxgo pipeline yet.",
			},
			"microphone": map[string]any{
				"type": "string", "title": "Microphone", "ui:order": 0,
				"description": "Entity id of the microphone to listen to, for an audio model such as birdnet. Unset: the first microphone that has no moxgo pipeline yet.",
			},
			"model": map[string]any{
				"type": "string", "title": "Model", "default": defaultModel, "ui:order": 1,
				"description": modelHelp,
			},
			"stream": map[string]any{
				"type": "integer", "title": "Camera stream", "minimum": 0, "ui:order": 2,
				"description": "Index of the camera stream to read. Unset: the sub stream if there is one, else the first.",
			},
			"fps": map[string]any{
				"type": "number", "title": "Max detections per second", "default": defaultFPS, "minimum": 0, "maximum": 60, "ui:order": 3,
				"description": "At most this many frames are run through the model per second; frames in between are skipped. 0: as many as the model gets through, to use all the compute it has.",
			},
			"min_confidence": map[string]any{
				"type": "number", "title": "Minimum confidence", "default": defaultMinConfidence, "minimum": 0, "maximum": 1, "ui:order": 4,
			},
			"labels": map[string]any{
				"type": "string", "title": "Labels", "ui:order": 5,
				"description": "Comma separated labels to keep, e.g. person,car,boat. Unset: all. For an open-vocabulary model (sam3) these are also what it looks for.",
			},
			"taxonomy": map[string]any{
				"type": "string", "title": "Classify as", "enum": []any{"", "person", "vehicle", "animal", "bird"}, "default": "", "ui:order": 7,
				"description": "What everything this pipeline finds is, e.g. bird for a bird call classifier. Unset: by label, for the labels of COCO (person, car, dog, ...); others are not classified. Classified detections are tracks, with a symbol.",
			},
			"tracking": map[string]any{
				"type": "boolean", "title": "Track objects", "default": true, "ui:order": 6,
				"description": "Follow each object from frame to frame, so that it keeps its detection entity while it is seen. Off: detections are numbered by confidence in each frame.",
			},
		},
	})
}

// config of one pipeline.
type config struct {
	Camera        string // empty: pick one
	Microphone    string // for an audio model; empty: pick one
	Model         string
	Stream        *int
	FPS           float64
	MinConfidence float32
	Labels        map[string]bool
	// Prompts are the labels in the order given: the text prompts of an
	// open-vocabulary model such as sam3, which other models ignore.
	Prompts  []string
	Tracking bool
	// Taxonomy is what all the pipeline finds is (pipelineTaxonomies);
	// empty: by label
	Taxonomy string
}

func parseConfig(e *pb.Entity) (config, error) {
	f := e.GetConfig().GetValue().GetFields()
	c := config{
		Camera:        strings.TrimSpace(f["camera"].GetStringValue()),
		Microphone:    strings.TrimSpace(f["microphone"].GetStringValue()),
		Model:         strings.TrimSpace(f["model"].GetStringValue()),
		FPS:           defaultFPS,
		MinConfidence: defaultMinConfidence,
		Tracking:      true,
	}
	if v, ok := f["tracking"].GetKind().(*structpb.Value_BoolValue); ok {
		c.Tracking = v.BoolValue
	}
	if c.Model == "" {
		c.Model = defaultModel
	}
	if t := strings.ToLower(strings.TrimSpace(f["taxonomy"].GetStringValue())); t != "" {
		if _, ok := pipelineTaxonomies[t]; !ok {
			return c, fmt.Errorf("taxonomy %q: want one of person, vehicle, animal, bird, or none", t)
		}
		c.Taxonomy = t
	}
	if v, ok := f["stream"].GetKind().(*structpb.Value_NumberValue); ok {
		i := int(v.NumberValue)
		if i < 0 {
			return c, fmt.Errorf("stream must not be negative")
		}
		c.Stream = &i
	}
	if v := f["fps"].GetNumberValue(); v >= 0 {
		c.FPS = v
	}
	if v, ok := f["min_confidence"].GetKind().(*structpb.Value_NumberValue); ok {
		c.MinConfidence = float32(v.NumberValue)
	}
	for _, l := range strings.Split(f["labels"].GetStringValue(), ",") {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			if c.Labels == nil {
				c.Labels = map[string]bool{}
			}
			if !c.Labels[l] {
				c.Prompts = append(c.Prompts, l)
			}
			c.Labels[l] = true
		}
	}
	return c, nil
}

// Run serves moxgo.service and its pipelines until ctx is done.
func Run(ctx context.Context, logger *slog.Logger, _ string) error {
	if err := controller.Push(ctx, controllerName, &pb.Entity{
		Id:         serviceEntity,
		Label:      proto.String("moxgo"),
		Controller: &pb.Controller{Id: proto.String(controllerName)},
		Device:     &pb.DeviceComponent{Category: proto.String("Perception")},
		Configurable: &pb.ConfigurableComponent{
			Label:  proto.String("moxgo.ai perception"),
			Schema: serviceSchema(embeddedAvailable),
			SupportedDeviceClasses: []*pb.DeviceClassOption{
				{Class: pipelineClass, Label: "Detection Pipeline"},
			},
		},
		Interactivity: &pb.InteractivityComponent{Icon: proto.String("scan")},
	}); err != nil {
		return fmt.Errorf("push service entity: %w", err)
	}

	// The service's config says where moxgo runs; a change restarts every
	// pipeline on the new backend.
	return controller.Run(ctx, controllerName, serviceEntity, func(ctx context.Context, svc *pb.Entity, ready func()) error {
		be, err := newBackend(svc, logger)
		if err != nil {
			return err
		}
		defer be.close()
		ready()

		cl := &claims{byCamera: map[string]string{}}
		classes := []controller.DeviceClass{{Class: pipelineClass, Label: "Detection Pipeline", Schema: pipelineSchema(embeddedAvailable)}}
		var wg sync.WaitGroup
		defer wg.Wait() // before be.close: no inference may outlive the backend
		return controller.WatchChildren(ctx, controllerName, serviceEntity, controllerName, classes, func(ctx context.Context, entityID string) error {
			wg.Add(1)
			defer wg.Done()
			return controller.Run(ctx, controllerName, entityID, func(ctx context.Context, entity *pb.Entity, ready func()) error {
				cfg, err := parseConfig(entity)
				if err != nil {
					return err
				}
				conn, err := builtin.BuiltinClientConn(controllerName)
				if err != nil {
					return fmt.Errorf("grpc connect: %w", err)
				}
				defer func() { _ = conn.Close() }()
				d := &pipeline{
					logger:  logger.With("pipeline", entityID),
					id:      entityID,
					device:  entity.GetDevice(),
					cfg:     cfg,
					world:   pb.NewWorldServiceClient(conn),
					media:   pb.NewMediaServiceClient(conn),
					streams: pb.NewStreamServiceClient(conn),
					backend: be,
					claims:  cl,
				}
				return d.run(ctx, ready)
			})
		})
	})
}

func newBackend(svc *pb.Entity, logger *slog.Logger) (backend, error) {
	f := svc.GetConfig().GetValue().GetFields()
	mode := strings.TrimSpace(f["mode"].GetStringValue())
	if mode == "" { // auto
		mode = modeServer
		if embeddedAvailable {
			mode = modeEmbedded
		}
	}
	switch mode {
	case modeEmbedded:
		conn, err := builtin.BuiltinClientConn(controllerName)
		if err != nil {
			return nil, err
		}
		c := embeddedConfig{
			logger:   logger,
			libPath:  strings.TrimSpace(f["library"].GetStringValue()),
			world:    pb.NewWorldServiceClient(conn),
			cacheDir: cacheDir(),
		}
		if artifacts.Server != nil {
			c.openBlob = artifacts.Server.OpenBlob
		}
		be, err := newEmbedded(c)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return &closing{backend: be, after: func() { _ = conn.Close() }}, nil
	case modeServer:
		url := strings.TrimSpace(f["url"].GetStringValue())
		if url == "" {
			url = defaultURL
		}
		return &serverBackend{c: newClient(url)}, nil
	default:
		return nil, fmt.Errorf("unknown mode %q, want %s or %s", mode, modeEmbedded, modeServer)
	}
}

// closing runs after when the backend is closed.
type closing struct {
	backend
	after func()
}

func (c *closing) close() {
	c.backend.close()
	c.after()
}

// claims says which camera each running pipeline works on, so that a
// pipeline without a camera picks one nobody else has.
type claims struct {
	mu       sync.Mutex
	byCamera map[string]string // camera → pipeline
}

// claim takes camera for pipeline, unless another pipeline has it.
func (c *claims) claim(camera, pipeline string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if other, ok := c.byCamera[camera]; ok && other != pipeline {
		return fmt.Errorf("camera %q already has moxgo pipeline %q", camera, other)
	}
	c.byCamera[camera] = pipeline
	return nil
}

// pick claims the first of candidates, in id order, that no running
// pipeline has and none is configured for, and that passes ok.
func (c *claims) pick(pipeline string, candidates []*pb.Entity, reserved map[string]bool, ok func(*pb.Entity) bool) (*pb.Entity, error) {
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].GetId() < candidates[j].GetId() })
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cam := range candidates {
		if _, taken := c.byCamera[cam.GetId()]; taken || reserved[cam.GetId()] || !ok(cam) {
			continue
		}
		c.byCamera[cam.GetId()] = pipeline
		return cam, nil
	}
	return nil, fmt.Errorf("no camera without a moxgo pipeline that publishes a stream (of %d cameras)", len(candidates))
}

func (c *claims) release(camera, pipeline string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byCamera[camera] == pipeline {
		delete(c.byCamera, camera)
	}
}
