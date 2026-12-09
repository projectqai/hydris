// Package webcam publishes the cameras connected to this node. Each camera
// becomes a Camera entity whose video is written to it, each frame at the
// time it was captured: as H264 (video_frame samples, with VideoComponent)
// where the node has an H264 encoder (hal.OpenVideoEncoder: hardware, or
// OpenH264), MJPEG frames decoded here first, else as image samples, one
// JPEG per frame (which the media server encodes to what it can for a
// viewer).
//
// A camera is opened only while someone reads its image component
// (StreamComponent), so its light is off when nobody is looking. Capture
// goes through the HAL (hal.OpenCamera): V4L2 on Linux (gaal's camera
// package), Camera2 on Android.
package webcam

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/controller"
	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/pkg/media/jpegdec"
	"github.com/projectqai/hydris/pkg/media/webcodecs"
	"github.com/projectqai/hydris/pkg/streamwrite"
	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	controllerName = "webcam"
	serviceID      = controllerName + ".service"

	imageFormat = "image/jpeg"
	jpegQuality = 80

	// encoded frames waiting to be written; past that, frames are dropped
	// up to the next keyframe
	videoQueue = 30

	// how long a camera stays open after the last reader left, so a viewer
	// that reconnects does not wait for it to start again
	idleClose = 5 * time.Second
	// how long to wait before opening a camera again after it failed
	retryDelay = 3 * time.Second
)

func init() {
	builtin.RegisterExperimental(controllerName, Run)
}

type config struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	MaxFPS float64 `json:"max_fps"`
	// diagonal field of view in degrees, as spec sheets give it; the
	// horizontal one the coverage cone uses follows from the frame's shape
	FOV float64 `json:"fov"`
	// how far out the coverage cone reaches, in meters
	Range float64 `json:"range"`
}

var defaults = config{Width: 1280, Height: 720, MaxFPS: 60, FOV: defaultFOV, Range: 15}

// defaultFOV is the diagonal field of view of a typical webcam, for one we
// know nothing about.
const defaultFOV = 78

// knownFOV is the diagonal field of view of common webcams, by USB
// vendor:product, from their spec sheets.
var knownFOV = map[[2]uint32]float64{
	{0x046d, 0x0825}: 55,   // Logitech C270
	{0x046d, 0x081b}: 60,   // Logitech C310
	{0x046d, 0x082d}: 78,   // Logitech C920
	{0x046d, 0x08e5}: 78,   // Logitech C920 (newer)
	{0x046d, 0x085c}: 78,   // Logitech C922
	{0x046d, 0x0843}: 90,   // Logitech C930e
	{0x046d, 0x085e}: 90,   // Logitech Brio
	{0x045e, 0x0779}: 68.5, // Microsoft LifeCam HD-3000
	{0x045e, 0x0772}: 75,   // Microsoft LifeCam Studio
}

// guessFOV is the diagonal field of view a camera most likely has.
func guessFOV(d hal.CameraDevice) float64 {
	if fov, ok := knownFOV[[2]uint32{d.VendorID, d.ProductID}]; ok {
		return fov
	}
	return defaultFOV
}

// horizontalFOV is the horizontal field of view of a w×h frame from a lens
// with the given diagonal one, in degrees.
func horizontalFOV(diagonal float64, w, h int) float64 {
	if w <= 0 || h <= 0 {
		w, h = 16, 9
	}
	half := diagonal / 2 * math.Pi / 180
	aspect := float64(w) / math.Hypot(float64(w), float64(h))
	return 2 * math.Atan(math.Tan(half)*aspect) * 180 / math.Pi
}

// configKeys are the settings of every camera; a camera control of the
// same name is not offered.
var configKeys = map[string]bool{"width": true, "height": true, "max_fps": true, "fov": true, "range": true}

// controlsGroup is the schema group of the camera's own controls.
const controlsGroup = "controls"

// controlSchema is the schema of a camera control: left unset, the camera
// keeps its own value.
func controlSchema(c hal.CameraControl, order int) map[string]any {
	p := map[string]any{"title": c.Name, "ui:group": controlsGroup, "ui:order": order}
	desc := "The camera's own setting; unset leaves it as the camera has it"
	if c.Inactive {
		desc += ". Ignored by the camera while another setting governs it (an automatic mode)"
	}
	p["description"] = desc
	switch c.Type {
	case "bool":
		p["type"], p["default"] = "boolean", c.Default != 0
	case "menu":
		var opts []any
		for v := c.Min; v <= c.Max; v++ {
			if name, ok := c.Menu[v]; ok {
				opts = append(opts, map[string]any{"const": v, "title": name})
			}
		}
		p["type"], p["default"], p["oneOf"] = "integer", c.Default, opts
	default:
		p["type"], p["default"], p["minimum"], p["maximum"] = "integer", c.Default, c.Min, c.Max
		if c.Step > 1 {
			p["ui:step"] = c.Step
		}
	}
	return p
}

func configSchema(def config, controls []hal.CameraControl) *structpb.Struct {
	props := map[string]any{
		"width": map[string]any{
			"type": "integer", "title": "Width", "default": defaults.Width, "minimum": 160, "maximum": 3840, "ui:order": 0,
			"description": "Requested capture width; the camera picks the closest it supports",
		},
		"height": map[string]any{
			"type": "integer", "title": "Height", "default": defaults.Height, "minimum": 120, "maximum": 2160, "ui:order": 1,
			"description": "Requested capture height",
		},
		"max_fps": map[string]any{
			"type": "number", "title": "Max FPS", "default": defaults.MaxFPS, "minimum": 1, "ui:order": 2,
			"description": "Frame rate asked of the camera, which picks the closest it supports, and the most written to the stream per second",
		},
		"fov": map[string]any{
			"type": "number", "title": "Field of view", "default": def.FOV, "minimum": 1, "maximum": 180, "ui:order": 3,
			"description": "Diagonal field of view in degrees, as on the spec sheet; guessed from the model",
		},
		"range": map[string]any{
			"type": "number", "title": "Range", "default": def.Range, "minimum": 0, "maximum": 10000, "ui:order": 4,
			"description": "How far the coverage cone on the map reaches, in meters; 0 for none",
		},
	}
	schema := map[string]any{"type": "object", "properties": props}
	n := 0
	for _, c := range controls {
		if configKeys[c.Key] || props[c.Key] != nil {
			continue
		}
		props[c.Key] = controlSchema(c, 100+n)
		n++
	}
	if n > 0 {
		schema["ui:groups"] = []any{map[string]any{"key": controlsGroup, "title": "Camera controls", "collapsed": true}}
	}
	s, err := structpb.NewStruct(schema)
	if err != nil {
		panic(err) // the schema is made of plain values
	}
	return s
}

// controlValues are the camera controls a configuration sets: those of its
// fields that name one, a number or a boolean.
func controlValues(cfg *structpb.Struct, controls []hal.CameraControl) map[string]int64 {
	out := map[string]int64{}
	fields := cfg.GetFields()
	for _, c := range controls {
		if configKeys[c.Key] {
			continue
		}
		switch v := fields[c.Key].GetKind().(type) {
		case *structpb.Value_NumberValue:
			out[c.Key] = int64(math.Round(v.NumberValue))
		case *structpb.Value_BoolValue:
			out[c.Key] = 0
			if v.BoolValue {
				out[c.Key] = 1
			}
		}
	}
	return out
}

// Run publishes the service and an entity for each camera that shows up.
func Run(ctx context.Context, logger *slog.Logger, _ string) error {
	if err := controller.Push(ctx, controllerName, &pb.Entity{
		Id:         serviceID,
		Label:      proto.String("Webcams"),
		Controller: &pb.Controller{Id: proto.String(controllerName)},
		Device:     &pb.DeviceComponent{Category: proto.String("Cameras"), State: pb.DeviceState_DeviceStateActive},
		Configurable: &pb.ConfigurableComponent{
			Label: proto.String("Webcams"),
		},
		Interactivity: &pb.InteractivityComponent{Icon: proto.String("video")},
	}); err != nil {
		return fmt.Errorf("push service entity: %w", err)
	}

	return controller.Run(ctx, controllerName, serviceID, func(ctx context.Context, _ *pb.Entity, ready func()) error {
		if !hal.CamerasSupported() {
			// nothing to publish on this build; not a failure of the node
			logger.Info("webcams are not supported on this platform")
			ready()
			<-ctx.Done()
			return nil
		}
		conn, err := builtin.BuiltinClientConn(controllerName)
		if err != nil {
			return fmt.Errorf("grpc connect: %w", err)
		}
		defer func() { _ = conn.Close() }()
		world := pb.NewWorldServiceClient(conn)
		streams := pb.NewStreamServiceClient(conn)

		ready()

		type runner struct {
			cam    *cam
			cancel context.CancelFunc
			done   chan struct{}
		}
		var mu sync.Mutex
		running := map[string]runner{} // by camera ID
		defer func() {
			mu.Lock()
			for _, r := range running {
				r.cancel()
			}
			mu.Unlock()
		}()

		stop := hal.WatchCameras(func(devices []hal.CameraDevice) {
			mu.Lock()
			defer mu.Unlock()
			present := map[string]bool{}
			for _, d := range devices {
				present[d.ID] = true
				if _, ok := running[d.ID]; ok {
					continue
				}
				logger.Info("webcam: connected", "camera", d.ID, "name", d.Name, "path", d.Path)
				dctx, cancel := context.WithCancel(ctx)
				c := &cam{
					id:      entityID(d.ID),
					dev:     d,
					logger:  logger.With("camera", d.ID),
					world:   world,
					streams: streams,
					joined:  make(chan struct{}, 1),
				}
				done := make(chan struct{})
				running[d.ID] = runner{cam: c, cancel: cancel, done: done}
				go func() {
					defer close(done)
					if err := c.run(dctx); err != nil && dctx.Err() == nil {
						c.logger.Warn("webcam: stopped", "error", err)
					}
				}()
			}
			// A camera that went away stays, marked failed, so its
			// configuration is there when it comes back.
			for id, r := range running {
				if present[id] {
					continue
				}
				logger.Info("webcam: disconnected", "camera", id)
				r.cancel()
				delete(running, id)
				go func() {
					<-r.done // so nothing it was pushing lands after this
					r.cam.setState(ctx, pb.DeviceState_DeviceStateFailed, "disconnected")
				}()
			}
			_, _ = world.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{
				Id: serviceID,
				Metric: &pb.MetricComponent{Metrics: []*pb.Metric{{
					Kind:  pb.MetricKind_MetricKindCount.Enum(),
					Label: proto.String("Connected Cameras"),
					Id:    proto.Uint32(1),
					Val:   &pb.Metric_Uint64{Uint64: uint64(len(running))},
				}}},
			}}})
		})
		defer stop()

		<-ctx.Done()
		return nil
	})
}

// entityID is the camera's entity: from its hardware ID, so the same camera
// gets the same entity, with its configuration, on every plug-in and restart.
func entityID(cameraID string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", " ", "_", ":", "-")
	return fmt.Sprintf("%s.device.%s", controllerName, r.Replace(cameraID))
}

// cam is one connected camera.
type cam struct {
	id      string
	dev     hal.CameraDevice
	logger  *slog.Logger
	world   pb.WorldServiceClient
	streams pb.StreamServiceClient

	// who is reading the stream, as the engine says
	// the configuration in effect, for the coverage it reports
	cfg config
	// defaults for this camera, with its field of view guessed
	defaults config
	// the camera's own controls (exposure, focus, ...), as it offered them
	// when it connected
	controls []hal.CameraControl

	readers atomic.Pointer[pb.StreamComponent]
	// signalled when the readers change
	joined chan struct{}
}

func (c *cam) run(ctx context.Context) error {
	c.defaults = defaults
	c.defaults.FOV = guessFOV(c.dev)
	controls, err := hal.CameraControls(c.dev.ID)
	if err != nil {
		c.logger.Warn("webcam: cannot list the camera's controls", "error", err)
	}
	c.controls = controls
	entity := &pb.Entity{
		Id:         c.id,
		Label:      proto.String(c.dev.Name),
		Controller: &pb.Controller{Id: proto.String(controllerName)},
		Device: &pb.DeviceComponent{
			Parent: proto.String(serviceID),
			Class:  proto.String("camera"),
			State:  pb.DeviceState_DeviceStateActive,
			Usb:    usbDevice(c.dev),
		},
		Configurable: &pb.ConfigurableComponent{Schema: configSchema(c.defaults, c.controls)},
		Classification: &pb.ClassificationComponent{
			Taxonomy: []*pb.ClassificationTaxonomy{{
				Kind: &pb.ClassificationTaxonomy_Equipment{Equipment: &pb.EquipmentTaxonomy{
					Sensor: &pb.EquipmentTaxonomySensor{Kind: &pb.EquipmentTaxonomySensor_ElectroOptical{ElectroOptical: &pb.EquipmentTaxonomySensorElectroOptical{}}},
				}},
			}},
		},
		Interactivity: &pb.InteractivityComponent{Icon: proto.String("video")},
	}
	// Only a camera seen for the first time gets defaults.
	if existing, err := c.world.GetEntity(ctx, &pb.GetEntityRequest{Id: c.id}); err != nil || existing.GetEntity().GetConfig() == nil {
		value, _ := structpb.NewStruct(map[string]any{
			"width": float64(c.defaults.Width), "height": float64(c.defaults.Height), "max_fps": c.defaults.MaxFPS,
			"fov": c.defaults.FOV, "range": c.defaults.Range,
		})
		entity.Config = &pb.ConfigurationComponent{Value: value, Version: 1}
	}
	if _, err := c.world.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{entity}}); err != nil {
		return fmt.Errorf("push camera: %w", err)
	}

	return controller.Run(ctx, controllerName, c.id, func(ctx context.Context, e *pb.Entity, ready func()) error {
		cfg := c.defaults
		if e.GetConfig().GetValue() != nil {
			b, err := e.Config.Value.MarshalJSON()
			if err != nil {
				return err
			}
			if err := json.Unmarshal(b, &cfg); err != nil {
				return fmt.Errorf("parse config: %w", err)
			}
		}
		if cfg.MaxFPS <= 0 {
			cfg.MaxFPS = c.defaults.MaxFPS
		}
		if cfg.FOV <= 0 || cfg.FOV >= 180 {
			cfg.FOV = c.defaults.FOV
		}
		c.cfg = cfg
		// the camera's own controls, before it captures: unset ones stay
		// as the camera has them
		if err := hal.SetCameraControls(c.dev.ID, controlValues(e.GetConfig().GetValue(), c.controls)); err != nil {
			c.logger.Warn("webcam: cannot set camera controls", "error", err)
		}
		// Until a frame says otherwise, the frame is the size asked for.
		if err := controller.Push(ctx, controllerName, &pb.Entity{
			Id:     c.id,
			Camera: c.cameraComponent(0, 0),
		}); err != nil {
			return fmt.Errorf("push camera: %w", err)
		}
		c.setReaders(e.GetStream())
		ready()
		return c.serve(ctx, cfg)
	}, controller.WithOnUpdate(func(e *pb.Entity) { c.setReaders(e.GetStream()) }))
}

func (c *cam) setReaders(sc *pb.StreamComponent) {
	c.readers.Store(sc)
	select {
	case c.joined <- struct{}{}:
	default:
	}
}

func (c *cam) watched() bool {
	sc := c.readers.Load()
	return len(goclient.StreamReaders(sc, pb.EntityComponent_EntityComponentImage)) > 0 ||
		len(goclient.StreamReaders(sc, pb.EntityComponent_EntityComponentVideoFrame)) > 0
}

// h264 says whether the camera's frames are encoded as H264: on a node
// with a hardware encoder.
func h264() bool { return hal.VideoEncoderAvailable("h264") == nil }

// serve opens the camera while someone reads its stream, until ctx ends.
func (c *cam) serve(ctx context.Context, cfg config) error {
	var lastErr string
	for {
		for !c.watched() {
			select {
			case <-ctx.Done():
				return nil
			case <-c.joined:
			}
		}
		err := c.capture(ctx, cfg)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if err.Error() != lastErr {
				c.logger.Warn("webcam: capture", "error", err)
				lastErr = err.Error()
			}
			c.setState(ctx, pb.DeviceState_DeviceStateFailed, err.Error())
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(retryDelay):
			}
			continue
		}
		lastErr = ""
	}
}

// capture writes frames until nobody has read the stream for idleClose, or
// the camera fails.
func (c *cam) capture(ctx context.Context, cfg config) error {
	dev, err := hal.OpenCamera(c.dev.ID, hal.CameraOptions{Width: cfg.Width, Height: cfg.Height, FPS: cfg.MaxFPS})
	if err != nil {
		return err
	}
	c.logger.Info("webcam: capturing")
	defer c.logger.Info("webcam: closed")

	// Close from here makes a Read in progress return; capture returns
	// once it is closed, so that a reader who comes back at once (or a
	// retry after a failure) does not find the device still busy.
	ctx, cancel := context.WithCancel(ctx)
	closed := make(chan struct{})
	defer func() {
		cancel()
		<-closed
	}()
	go func() {
		defer close(closed)
		<-ctx.Done()
		_ = dev.Close()
	}()

	em := newEmitter(c.id, c.streams, c.logger)
	go em.run(ctx)
	var vid *videoWriter
	if h264() {
		vid = newVideoWriter(c.id, c.streams, c.logger)
		go vid.run(ctx)
	}
	var enc hal.VideoEncoder
	defer func() {
		if enc != nil {
			enc.Close()
		}
	}()

	// A frame is dropped only when it comes well before its time: capture
	// times jitter, and a camera running at exactly the rate asked for
	// would otherwise lose every frame that arrives a little early.
	interval := time.Duration(float64(time.Second) / cfg.MaxFPS)
	minGap := interval * 3 / 4
	var (
		last       time.Time
		idleSince  time.Time
		sizeW      int
		sizeH      int
		reportedOK bool
		codec      string // declared, of the encoder open
	)
	for {
		f, err := dev.Read()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if !c.watched() {
			if idleSince.IsZero() {
				idleSince = time.Now()
			} else if time.Since(idleSince) >= idleClose {
				return nil
			}
			continue
		}
		idleSince = time.Time{}
		if f.Captured.Sub(last) < minGap {
			continue
		}
		last = f.Captured

		// a traced frame: from its capture to its hand-off to the writer,
		// with the time the camera and driver took to deliver it (read)
		fctx, frame := tracing.StartFrame(ctx, c.id, f.Captured, "webcam.frame", trace.WithAttributes(
			attribute.String("hydris.camera", c.id), attribute.Int("hydris.frame.width", f.Width), attribute.Int("hydris.frame.height", f.Height),
			attribute.Bool("hydris.frame.mjpeg", f.JPEG != nil), attribute.Int("hydris.frame.bytes", len(f.JPEG))))
		_, read := tracing.FrameSpan(fctx, c.id, f.Captured, "webcam.read", trace.WithTimestamp(f.Captured))
		read.End()

		var pic *image.YCbCr
		if vid != nil {
			_, dec := tracing.FrameSpan(fctx, c.id, f.Captured, "webcam.decode")
			pic, err = picture(f)
			dec.End()
			if err != nil {
				frame.End()
				continue // a broken frame (MJPEG cut short): the next one
			}
		}
		if pic != nil {
			w, h := f.Width&^1, f.Height&^1
			if enc == nil || w != sizeW || h != sizeH {
				if enc != nil {
					enc.Close()
					enc = nil
				}
				// readers learn the size before its first frame
				codec = webcodecs.H264
				if err := c.declareVideo(ctx, w, h, codec); err != nil {
					return err
				}
				if enc, err = hal.OpenVideoEncoder("h264", hal.VideoEncoderOptions{Width: w, Height: h, FPS: cfg.MaxFPS}); err != nil {
					return fmt.Errorf("open H264 encoder: %w", err)
				}
				sizeW, sizeH, reportedOK = w, h, true
				c.setState(ctx, pb.DeviceState_DeviceStateActive, "")
			}
			_, encSpan := tracing.FrameSpan(fctx, c.id, f.Captured, "webcam.encode")
			units, err := enc.Encode(pic, f.Captured, vid.takeKeyframeRequest())
			encSpan.SetAttributes(attribute.Int("hydris.encoder.units", len(units)))
			encSpan.End()
			frame.End()
			if err != nil {
				return fmt.Errorf("encode frame: %w", err)
			}
			for _, u := range units {
				// the profile and level, once the first SPS says them
				if cs := webcodecs.Codec(webcodecs.ContentTypeH264, u.AU); u.Keyframe && cs != codec {
					codec = cs
					if err := c.declareVideo(ctx, w, h, codec); err != nil {
						return err
					}
				}
				vid.write(u)
			}
			continue
		}
		frame.End()

		body := f.JPEG
		if body == nil {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, f.Image, &jpeg.Options{Quality: jpegQuality}); err != nil {
				return fmt.Errorf("encode frame: %w", err)
			}
			body = buf.Bytes()
		}
		em.emit(body, f.Width, f.Height, f.Captured)

		if !reportedOK || f.Width != sizeW || f.Height != sizeH {
			sizeW, sizeH, reportedOK = f.Width, f.Height, true
			if err := controller.Push(ctx, controllerName, &pb.Entity{
				Id:     c.id,
				Camera: c.cameraComponent(f.Width, f.Height),
			}); err != nil && ctx.Err() == nil {
				c.logger.Warn("webcam: push stream size", "error", err)
			}
			c.setState(ctx, pb.DeviceState_DeviceStateActive, "")
		}
	}
}

// picture is a captured frame in 4:2:0, to encode: an MJPEG frame decoded
// (once, here, rather than by every reader of the stream), a raw one as it
// is. nil: a frame of a kind to send as JPEG.
func picture(f hal.CameraFrame) (*image.YCbCr, error) {
	if f.JPEG != nil {
		return jpegdec.Decode420(f.JPEG)
	}
	if m, ok := f.Image.(*image.YCbCr); ok {
		return jpegdec.To420(m), nil
	}
	return nil, nil
}

// setState reports the device's state. The device component is replaced
// whole on push, so it is written out in full.
func (c *cam) setState(ctx context.Context, state pb.DeviceState, errMsg string) {
	d := &pb.DeviceComponent{
		Parent: proto.String(serviceID),
		Class:  proto.String("camera"),
		State:  state,
		Usb:    usbDevice(c.dev),
	}
	if errMsg != "" {
		d.Error = proto.String(errMsg)
	}
	_, _ = c.world.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{Id: c.id, Device: d}}})
}

func usbDevice(d hal.CameraDevice) *pb.UsbDevice {
	if d.VendorID == 0 && d.ProductID == 0 {
		return nil
	}
	return &pb.UsbDevice{
		VendorId:         proto.Uint32(d.VendorID),
		ProductId:        proto.Uint32(d.ProductID),
		SerialNumber:     proto.String(d.SerialNumber),
		ManufacturerName: proto.String(d.ManufacturerName),
		ProductName:      proto.String(d.ProductName),
	}
}

// declareVideo writes that the camera's video is H264 (codec, a WebCodecs
// codec string) of w×h, before the first frame of that size and profile.
func (c *cam) declareVideo(ctx context.Context, w, h int, codec string) error {
	err := controller.Push(ctx, controllerName, &pb.Entity{
		Id:     c.id,
		Camera: c.cameraComponent(w, h),
		Video:  &pb.VideoComponent{Codec: codec, Width: proto.Uint32(uint32(w)), Height: proto.Uint32(uint32(h))},
	})
	if err != nil {
		return fmt.Errorf("push video size: %w", err)
	}
	return nil
}

// cameraComponent describes the stream of w×h frames (0 when not known yet)
// and, when a range is configured, the coverage the engine draws a cone for.
func (c *cam) cameraComponent(w, h int) *pb.CameraComponent {
	s := &pb.MediaStream{
		Label:    "Webcam",
		Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg,
		Role:     pb.MediaStreamRole_MediaStreamRoleMain,
	}
	if h264() {
		// written to the entity as it is, not served by a protocol
		s.Protocol, s.Codec = pb.MediaStreamProtocol_MediaStreamProtocolUnspecified, "H264"
	}
	cc := &pb.CameraComponent{Streams: []*pb.MediaStream{s}}
	if w > 0 && h > 0 {
		s.Width, s.Height = proto.Int32(int32(w)), proto.Int32(int32(h))
	} else {
		w, h = c.cfg.Width, c.cfg.Height
	}
	if c.cfg.Range > 0 && c.cfg.FOV > 0 {
		cc.Fov = proto.Float64(horizontalFOV(c.cfg.FOV, w, h))
		cc.RangeMax = proto.Float64(c.cfg.Range)
	}
	return cc
}

// emitter writes frames to the stream without holding up capture: a frame
// that arrives while the previous one is still being written replaces any
// that is waiting.
type emitter struct {
	id      string
	streams pb.StreamServiceClient
	logger  *slog.Logger
	next    chan *pb.Entity
}

func newEmitter(id string, streams pb.StreamServiceClient, logger *slog.Logger) *emitter {
	return &emitter{id: id, streams: streams, logger: logger, next: make(chan *pb.Entity, 1)}
}

func (e *emitter) emit(img []byte, w, h int, captured time.Time) {
	f := &pb.Entity{
		Id:       e.id,
		Lifetime: &pb.Lifetime{Fresh: timestamppb.New(captured)},
		Image:    &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: imageFormat}}, Data: img},
	}
	if w > 0 && h > 0 {
		f.Image.Width, f.Image.Height = proto.Uint32(uint32(w)), proto.Uint32(uint32(h))
	}
	for {
		select {
		case e.next <- f:
			return
		default:
		}
		select {
		case <-e.next: // drop the one that was waiting
		default:
		}
	}
}

func (e *emitter) run(ctx context.Context) {
	var lastWarn time.Time
	w := streamwrite.New(e.streams)
	defer w.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-e.next:
			if _, err := w.Write(ctx, f); err != nil {
				if ctx.Err() == nil && time.Since(lastWarn) > 10*time.Second {
					e.logger.Warn("webcam: write stream frame", "error", err)
					lastWarn = time.Now()
				}
			}
		}
	}
}

// videoWriter writes encoded frames to the stream in order, without holding
// up capture. One that falls behind drops frames up to the next keyframe
// and asks for one.
type videoWriter struct {
	id      string
	streams pb.StreamServiceClient
	logger  *slog.Logger
	next    chan queuedVideo
	// skip: frames are dropped until a keyframe
	skip    bool
	wantKey atomic.Bool
}

func newVideoWriter(id string, streams pb.StreamServiceClient, logger *slog.Logger) *videoWriter {
	return &videoWriter{id: id, streams: streams, logger: logger, next: make(chan queuedVideo, videoQueue)}
}

// queuedVideo is an encoded frame waiting to be written, and since when.
type queuedVideo struct {
	hal.EncodedVideo
	queued time.Time
}

// takeKeyframeRequest reports whether a keyframe was asked for since the
// last call.
func (v *videoWriter) takeKeyframeRequest() bool { return v.wantKey.Swap(false) }

// write queues a frame. Called from one goroutine.
func (v *videoWriter) write(u hal.EncodedVideo) {
	if v.skip && !u.Keyframe {
		return
	}
	v.skip = false
	select {
	case v.next <- queuedVideo{u, time.Now()}:
	default:
		v.skip = true
		v.wantKey.Store(true)
	}
}

func (v *videoWriter) run(ctx context.Context) {
	var lastWarn time.Time
	w := streamwrite.New(v.streams)
	defer w.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case u := <-v.next:
			// from the queue to the engine having taken it
			_, span := tracing.FrameSpan(ctx, v.id, u.Captured, "webcam.write", trace.WithTimestamp(u.queued), trace.WithAttributes(
				attribute.Int("hydris.frame.bytes", len(u.AU)), attribute.Bool("hydris.frame.keyframe", u.Keyframe),
				attribute.Int64("hydris.queue_ms", time.Since(u.queued).Milliseconds())))
			f := &pb.Entity{
				Id:         v.id,
				Lifetime:   &pb.Lifetime{Fresh: timestamppb.New(u.Captured)},
				VideoFrame: &pb.VideoFrameComponent{Body: u.AU, Keyframe: proto.Bool(u.Keyframe)},
			}
			_, err := w.Write(ctx, f)
			span.End()
			if err != nil {
				if ctx.Err() == nil && time.Since(lastWarn) > 10*time.Second {
					v.logger.Warn("webcam: write video frame", "error", err)
					lastWarn = time.Now()
				}
			}
		}
	}
}
