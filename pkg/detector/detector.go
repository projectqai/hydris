// Package detector runs object detection on a camera's frames, whatever
// runs the model: it takes frames with MediaService.GrabFrame at its own
// pace, has the model look at each, and writes what it found to the world.
// Unless capped (Config.FPS), it takes the next frame as soon as the model
// is done with one: as many as the model gets through, and at most each
// frame of the camera.
//
// For each frame it analyzes it pushes, in one request:
//
//   - one detection entity per box (DetectionComponent with image_bbox, the
//     camera as detector, and the frame it was found in), with a short
//     lifetime renewed while it lasts. A model finds the boxes of each image
//     on its own; a Tracker says which box is which object from frame to
//     frame, and each object keeps its entity while it is seen. With
//     tracking off (Config.NoTracking), entities are numbered by rank.
//
// The engine lists the detector among the readers of the entity it reads
// (StreamComponent), and measures from the detections citing a frame how
// long after it they arrive.
package detector

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Detection is a box a model found, in pixels of the image it was given:
// corners X1,Y1 to X2,Y2.
type Detection struct {
	Label      string
	ClassID    int32
	Confidence float32
	X1, Y1     float32
	X2, Y2     float32
	// Mask is the object's pixels in the frame, from a segmentation model;
	// nil without one
	Mask *pb.ImageMask
}

// DetectFunc runs the model on one frame: its encoded image (JPEG), or with
// Config.RawFrames its YCbCr planes when the frame was decoded from video.
// Boxes are in pixels of the frame's width and height either way.
type DetectFunc func(ctx context.Context, frame *pb.GrabFrameResponse) ([]Detection, error)

// Config of one detector.
type Config struct {
	// ID is the detector's entity, the tracker of its tracks.
	ID string
	// Controller owns the detection entities.
	Controller string
	// Camera is the camera entity, the detections' detector.
	Camera string
	// Entity and Component are what it reads (see PickStream): the
	// component's samples on the entity.
	Entity    string
	Component pb.EntityComponent
	// Models it runs, for tracing.
	Models []string
	// EntityPrefix names the detection entities: prefix + the object's
	// number (see Tracker), or its rank without tracking.
	EntityPrefix string

	// NoTracking turns off following objects from frame to frame: the
	// boxes of each frame are numbered by rank, highest confidence first,
	// so an entity is whatever box has that rank.
	NoTracking bool
	// Taxonomy classifies the objects of a label, as the model names them:
	// an object followed from frame to frame that has one is a track
	// (TrackComponent, with the classification its symbol is derived
	// from). Nil, or nil for a label: no tracks, detections only.
	Taxonomy func(label string) *pb.ClassificationTaxonomy

	// FPS: at most this many frames are analyzed per second. 0: as many as
	// the model gets through.
	FPS float64
	// boxes below MinConfidence, or with a label not in Labels (when
	// set, lower case), are dropped
	MinConfidence float32
	Labels        map[string]bool

	// RawFrames asks for frames as decoded (PictureFormatYCbCr420), at
	// their full size, rather than JPEG encoded and at most jpegMaxWidth
	// wide: for a model in this process.
	RawFrames bool
	// RawMaxWidth: raw frames are asked for at most this wide (halved by
	// the media server until they fit); 0: at their full size. A model
	// that takes pictures N wide sees as much in a frame halved down to
	// no less than N, which costs a fraction to send and to scale.
	RawMaxWidth int

	Logger *slog.Logger
}

// Box is a detection kept, in whole pixels of the frame.
type Box struct {
	Label                   string
	Confidence              float32
	X, Y, Width, Height     int
	FrameWidth, FrameHeight int
	Mask                    *pb.ImageMask // the object's pixels in the frame; nil without
}

// Filter drops detections below the confidence or with other labels, and
// turns the rest into boxes clamped to a frame of w×h, highest confidence
// first.
func (c *Config) Filter(w, h int, dets []Detection) []Box {
	boxes := []Box{}
	for _, d := range dets {
		if d.Confidence < c.MinConfidence {
			continue
		}
		if c.Labels != nil && !c.Labels[strings.ToLower(d.Label)] {
			continue
		}
		x0 := clamp(int(math.Floor(float64(d.X1))), 0, w)
		y0 := clamp(int(math.Floor(float64(d.Y1))), 0, h)
		x1 := clamp(int(math.Ceil(float64(d.X2))), 0, w)
		y1 := clamp(int(math.Ceil(float64(d.Y2))), 0, h)
		if x1 <= x0 || y1 <= y0 {
			continue
		}
		boxes = append(boxes, Box{
			Label: d.Label, Confidence: d.Confidence,
			X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0, FrameWidth: w, FrameHeight: h,
			Mask: d.Mask,
		})
	}
	sort.SliceStable(boxes, func(i, j int) bool { return boxes[i].Confidence > boxes[j].Confidence })
	return boxes
}

func clamp(v, lo, hi int) int { return min(max(v, lo), hi) }

const (
	grabWaitMs = 10000
	// jpegMaxWidth is how wide JPEG frames are asked for at most: a
	// detection model works on far less (640 for yolo), the rest only costs
	// encoding and transfer.
	jpegMaxWidth = 1280
	detectBudget = 30 * time.Second
	// failPause is how long to wait after the model failed, before the
	// next frame: a model that fails at once is not asked again and again
	failPause = time.Second
)

// Run detects until ctx ends, or until frames cannot be had for good (the
// frames cannot be decoded, reading it is denied).
func Run(ctx context.Context, cfg Config, world pb.WorldServiceClient, media pb.MediaServiceClient, detect DetectFunc) error {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	d := &run{cfg: cfg, world: world, published: map[string]bool{}}
	defer d.stop()

	var interval time.Duration // between frames analyzed; 0: none
	if cfg.FPS > 0 {
		interval = time.Duration(float64(time.Second) / cfg.FPS)
	}
	ttl := max(3*interval, 3*time.Second)
	var after *timestamppb.Timestamp
	var last time.Time
	var waiting, failing bool
	var tracker *Tracker
	if !cfg.NoTracking {
		tracker = &Tracker{}
	}
	for {
		if wait := time.Until(last.Add(interval)); wait > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		grabStart := time.Now()
		req := &pb.GrabFrameRequest{EntityId: cfg.Entity, Component: &cfg.Component, After: after, WaitMs: proto.Uint32(grabWaitMs)}
		if cfg.RawFrames {
			req.Format = pb.PictureFormat_PictureFormatYCbCr420
			if cfg.RawMaxWidth > 0 {
				req.MaxWidth = proto.Uint32(uint32(cfg.RawMaxWidth)) //nolint:gosec // a width
			}
		} else {
			req.Format, req.MaxWidth = pb.PictureFormat_PictureFormatJpeg, proto.Uint32(jpegMaxWidth)
		}
		f, err := media.GrabFrame(ctx, req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			switch status.Code(err) {
			case codes.DeadlineExceeded, codes.Unavailable:
				// no frames for now: the camera may come back
				if !waiting {
					cfg.Logger.Warn("detector: no frames", "entity", cfg.Entity, "component", cfg.Component, "error", err)
					waiting = true
				}
				if status.Code(err) == codes.Unavailable {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(time.Second):
					}
				}
				continue
			}
			return fmt.Errorf("frames of %s %s: %w", cfg.Entity, cfg.Component, err)
		}
		if waiting {
			cfg.Logger.Info("detector: frames again", "camera", cfg.Camera)
			waiting = false
		}
		after = f.GetFrame().GetFrom()
		last = time.Now()
		captured := f.GetFrame().GetFrom().AsTime()
		ft := cfg.traceFrame(ctx, captured, grabStart)
		_, grab := ft.stepFrom(ctx, "detector.grab", grabStart)
		yc := f.GetYcbcr420()
		grab.SetAttributes(attrRaw.Bool(yc != nil), attrImageBytes.Int(len(f.GetJpeg())+len(yc.GetY())+len(yc.GetCb())+len(yc.GetCr())), attrWidth.Int(int(f.GetWidth())),
			attrHeight.Int(int(f.GetHeight())), attrAgeMs.Int64(ageMs(captured)))
		grab.End()

		sctx, detectSpan := ft.step(ctx, "detector.detect")
		dctx, cancel := context.WithTimeout(sctx, detectBudget)
		dets, err := detect(dctx, f)
		cancel()
		detectSpan.SetAttributes(attrDetections.Int(len(dets)))
		detectSpan.End()
		if err != nil {
			ft.end(err)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// the model is down or busy: keep going, the camera is fine
			if !failing {
				cfg.Logger.Warn("detector: detection failed", "camera", cfg.Camera, "error", err)
				failing = true
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(failPause):
			}
			continue
		}
		if failing {
			cfg.Logger.Info("detector: detection recovered", "camera", cfg.Camera)
			failing = false
		}

		_, track := ft.step(ctx, "detector.track")
		boxes := cfg.Filter(int(f.GetWidth()), int(f.GetHeight()), dets)
		var tracked []Tracked
		var gone []int
		if tracker != nil {
			tracked = tracker.Update(captured, boxes)
			gone = tracker.Dropped()
		} else {
			tracked = make([]Tracked, len(boxes))
			for i, b := range boxes {
				tracked[i] = Tracked{ID: i, Box: b}
			}
		}
		track.SetAttributes(attrBoxes.Int(len(boxes)))
		track.End()
		pctx, push := ft.step(ctx, "detector.push")
		d.push(pctx, f.GetFrame(), tracked, gone, tracker == nil, ttl)
		push.SetAttributes(attrAgeMs.Int64(ageMs(captured)))
		push.End()
		ft.end(nil, attrAgeMs.Int64(ageMs(captured)))
	}
}

type run struct {
	cfg       Config
	world     pb.WorldServiceClient
	published map[string]bool // detection entities alive
}

func (d *run) taxonomy(label string) *pb.ClassificationTaxonomy {
	if d.cfg.Taxonomy == nil {
		return nil
	}
	return d.cfg.Taxonomy(label)
}

func (d *run) entityID(n int) string {
	return fmt.Sprintf("%s%d", d.cfg.EntityPrefix, n)
}

// push writes the detections of one frame, in one request, and expires the
// entities of objects gone: those numbered in gone, and with unseen, all
// not in this frame (no tracking: a box is only of its frame). A box
// numbered -1 is not reported (a track not confirmed).
func (d *run) push(ctx context.Context, frame *pb.Reference, boxes []Tracked, gone []int, unseen bool, ttl time.Duration) {
	var changes []*pb.Entity
	seen := map[string]bool{}
	until := timestamppb.New(time.Now().Add(ttl))
	for _, t := range boxes {
		if t.ID < 0 {
			continue
		}
		b := t.Box
		id := d.entityID(t.ID)
		seen[id] = true
		var label *string
		if b.Label != "" {
			label = proto.String(b.Label)
		}
		e := &pb.Entity{
			Id:         id,
			Label:      label,
			Controller: &pb.Controller{Id: proto.String(d.cfg.Controller)},
			Lifetime:   &pb.Lifetime{Until: until},
			Detection: &pb.DetectionComponent{
				DetectorEntityId: proto.String(d.cfg.Camera),
				ImageBbox: &pb.ImageBoundingBox{
					X: uint32(b.X), Y: uint32(b.Y), Width: uint32(b.Width), Height: uint32(b.Height), //nolint:gosec // clamped to the frame
					FrameWidth: uint32(b.FrameWidth), FrameHeight: uint32(b.FrameHeight), //nolint:gosec // image size
				},
				Confidence: proto.Float32(b.Confidence),
				Frame:      frame,
				ImageMask:  b.Mask,
			},
		}
		// an object followed from frame to frame whose label has a
		// taxonomy is a track: listed as one, with a symbol the engine
		// derives from its classification
		if tax := d.taxonomy(b.Label); tax != nil && !unseen {
			e.Track = &pb.TrackComponent{Tracker: proto.String(d.cfg.ID), Confidence: proto.Float32(b.Confidence)}
			e.Classification = &pb.ClassificationComponent{Taxonomy: []*pb.ClassificationTaxonomy{tax}}
		}
		changes = append(changes, e)
	}
	if len(changes) > 0 {
		if _, err := d.world.Push(ctx, &pb.EntityChangeRequest{Changes: changes}); err != nil {
			if ctx.Err() == nil {
				d.cfg.Logger.Warn("detector: push detections", "camera", d.cfg.Camera, "error", err)
			}
			return
		}
	}
	expire := func(id string) {
		if _, err := d.world.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: id}); err == nil {
			delete(d.published, id)
		}
	}
	for _, n := range gone {
		if id := d.entityID(n); d.published[id] {
			expire(id)
		}
	}
	if unseen {
		for id := range d.published {
			if !seen[id] {
				expire(id)
			}
		}
	}
	for id := range seen {
		d.published[id] = true
	}
}

// stop removes the detection entities.
func (d *run) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for id := range d.published {
		_, _ = d.world.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: id})
	}
}
