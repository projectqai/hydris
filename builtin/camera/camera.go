// Package camera is the default camera driver. A camera stream
// (CameraComponent.streams[i]) declares where a camera's media comes from;
// the driver writes it to the camera entity (the main stream) or to a child
// entity named by its role, `<cam>.sub` or `<cam>.snapshot`, with
// DeviceComponent.parent = cam. It pulls every camera stream it can, raw, as
// the source delivers it (sources.go):
//
//   - it creates the child entities and writes VideoComponent on an entity
//     that gets H264 (or H265, which cannot be played) before its frames;
//     its width and height are those the stream's SPS says, written again
//     before the first frame of each new size, never the declared ones
//   - it pulls the source only while someone reads the entity's video_frame
//     or image (StreamComponent), and writes each frame as it comes: H264
//     access units as video_frame samples, JPEG images as image samples,
//     each at the time it was captured
package camera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/pkg/media/webcodecs"
	"github.com/projectqai/hydris/pkg/streamwrite"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const name = "camera"

func init() {
	builtin.Register(name, Run)
}

// Run drives every camera until ctx is done.
func Run(ctx context.Context, logger *slog.Logger, serverURL string) error {
	conn, err := builtin.BuiltinClientConn(name)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	base := serverURL
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	d := &Driver{
		World:   pb.NewWorldServiceClient(conn),
		Streams: pb.NewStreamServiceClient(conn),
		BaseURL: base,
		Logger:  logger,
	}
	return d.Run(ctx)
}

// Driver writes the camera streams it can pull.
type Driver struct {
	World   pb.WorldServiceClient
	Streams pb.StreamServiceClient
	// BaseURL resolves relative stream URLs.
	BaseURL string
	Logger  *slog.Logger
	// LocalNode is this node's id. A camera owned by another node
	// (Controller.node) is that node's to pull: here its frames arrive
	// through federation. Looked up when empty.
	LocalNode string

	mu       sync.Mutex
	workers  map[workerKey]*worker
	cameras  map[string]*pb.Entity
	readers  map[string]*pb.StreamComponent // by stream entity
	cameraOf map[string]string              // stream entity -> camera
	declared map[string]string              // stream entity -> what was pushed for it
	found    map[string]foundSize           // stream entity -> the size its video has

	// declareMu makes declarations one at a time, each pushed before the
	// next is made, so that an older one never lands after a newer one
	declareMu sync.Mutex
}

// foundSize is the display size and codec string the video of a stream
// entity was found to have, for the camera stream (streamSpec) it was
// pulled from.
type foundSize struct {
	spec          string
	width, height int
	codec         string
}

type workerKey struct {
	entity string // the stream entity
	index  int
}

type worker struct {
	spec   string // what it pulls, to notice a change
	cancel context.CancelFunc
	done   chan struct{}
}

func streamSpec(s *pb.MediaStream) string {
	return fmt.Sprintf("%s %s %s %d", s.Protocol, s.Codec, s.Url, s.GetLatencyMs())
}

// Declaration is what the driver writes for a camera stream.
type Declaration struct {
	Index       int
	Entity      string // where it is written
	ContentType string // what it will most likely be
}

// Declarations is what this driver writes for a camera, by stream entity:
// each camera stream that it can pull, the first one of each entity.
func Declarations(e *pb.Entity) map[string]Declaration {
	out := map[string]Declaration{}
	for i, s := range e.GetCamera().GetStreams() {
		ct := ContentTypeOf(s)
		if ct == "" {
			continue
		}
		id := goclient.CameraStreamEntity(e.GetId(), s)
		if _, ok := out[id]; ok {
			continue
		}
		out[id] = Declaration{Index: i, Entity: id, ContentType: ct}
	}
	return out
}

// Run watches cameras and the entities their streams are written to until
// ctx is done.
func (d *Driver) Run(ctx context.Context) error {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	d.mu.Lock()
	d.workers = make(map[workerKey]*worker)
	d.cameras = make(map[string]*pb.Entity)
	d.readers = make(map[string]*pb.StreamComponent)
	d.cameraOf = make(map[string]string)
	d.declared = make(map[string]string)
	d.found = make(map[string]foundSize)
	d.mu.Unlock()
	defer d.stopAll()
	if d.LocalNode == "" {
		if resp, err := d.World.GetLocalNode(ctx, &pb.GetLocalNodeRequest{}); err == nil {
			d.LocalNode = resp.GetEntity().GetController().GetNode()
		}
	}

	stream, err := goclient.WatchEntitiesWithRetry(ctx, d.World, &pb.ListEntitiesRequest{
		Filter: &pb.EntityFilter{Or: []*pb.EntityFilter{
			{Component: []uint32{uint32(pb.EntityComponent_EntityComponentCamera)}},
			{Component: []uint32{uint32(pb.EntityComponent_EntityComponentStream)}},
		}},
	})
	if err != nil {
		return err
	}
	for {
		ev, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if ev.Entity == nil {
			continue
		}
		d.observe(ctx, ev.Entity, ev.T == pb.EntityChange_EntityChangeUpdated)
	}
}

// observe takes in a camera or a stream entity as it is now, or that it is
// gone, and brings the workers of its camera up to date.
func (d *Driver) observe(ctx context.Context, e *pb.Entity, present bool) {
	d.mu.Lock()
	if d.workers == nil {
		d.mu.Unlock()
		return
	}
	id := e.GetId()
	if present {
		d.readers[id] = e.GetStream()
	} else {
		delete(d.readers, id)
	}
	cam := d.cameraOf[id]
	if !present && cam != "" && cam != id {
		// a stream entity of a camera is gone: declared again below
		delete(d.declared, id)
	}
	if present && e.GetCamera() != nil && d.owns(e) {
		d.cameras[id] = e
		cam = id
	} else if cam == id {
		delete(d.cameras, id)
	}
	camera := d.cameras[cam]
	d.mu.Unlock()
	if cam == "" {
		return
	}
	var decl map[string]Declaration
	if camera != nil {
		decl = Declarations(camera)
		d.declare(ctx, camera, decl)
	}
	d.reconcileWorkers(ctx, cam, camera, decl)
	if camera == nil {
		d.forget(cam)
	}
}

// forget drops what was declared for a camera that is gone (removed, or
// another node's now), so that its stream entities are declared again
// when it comes back. Its workers are stopped already.
func (d *Driver) forget(cam string) {
	d.declareMu.Lock()
	defer d.declareMu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cameras[cam] != nil {
		return // back already, and declared again
	}
	for id, c := range d.cameraOf {
		if c == cam {
			delete(d.cameraOf, id)
			delete(d.declared, id)
			delete(d.found, id)
		}
	}
}

// owns reports whether a camera is this node's to pull.
func (d *Driver) owns(e *pb.Entity) bool {
	n := e.GetController().GetNode()
	return n == "" || d.LocalNode == "" || n == d.LocalNode
}

// declare creates the child entities a camera's streams are written to,
// and writes VideoComponent on those that get video, once for each change.
// Its codec is that of the content type the stream will most likely have
// (the bare "avc1"), with the profile and level once its SPS was seen; its
// width and height are what the stream's video was found to be, unset
// until it was (the declared MediaStream size is only an expectation).
func (d *Driver) declare(ctx context.Context, cam *pb.Entity, decl map[string]Declaration) {
	d.declareMu.Lock()
	defer d.declareMu.Unlock()
	d.mu.Lock()
	if d.cameras[cam.GetId()] != cam {
		// gone or changed since: what is current is declared by whoever
		// saw it, and a camera that is gone is not declared again
		d.mu.Unlock()
		return
	}
	for id, c := range d.cameraOf {
		if _, ok := decl[id]; !ok && c == cam.GetId() {
			delete(d.declared, id) // no longer one of its streams
		}
	}
	d.mu.Unlock()
	for id, dc := range decl {
		s := cam.GetCamera().GetStreams()[dc.Index]
		e := &pb.Entity{Id: id}
		if id != cam.GetId() {
			e.Device = &pb.DeviceComponent{Parent: proto.String(cam.GetId())}
			if s.Label != "" {
				e.Label = proto.String(s.Label)
			}
			// routed as the camera is, so it federates as the main stream
			if r := cam.GetRouting(); r != nil {
				e.Routing = proto.Clone(r).(*pb.Routing)
			}
		}
		if strings.HasPrefix(dc.ContentType, "video/") {
			e.Video = &pb.VideoComponent{Codec: webcodecs.Codec(dc.ContentType, nil)}
			d.mu.Lock()
			f, ok := d.found[id]
			d.mu.Unlock()
			if ok && f.spec == streamSpec(s) && f.codec != "" {
				e.Video.Codec = f.codec
			}
			if ok && f.spec == streamSpec(s) && f.width > 0 && f.height > 0 {
				e.Video.Width = proto.Uint32(uint32(f.width))
				e.Video.Height = proto.Uint32(uint32(f.height))
			}
		}
		spec := cam.GetId() + " " + e.String()
		d.mu.Lock()
		d.cameraOf[id] = cam.GetId()
		same := d.declared[id] == spec
		d.declared[id] = spec
		d.mu.Unlock()
		if same || (e.Device == nil && e.Video == nil && e.Routing == nil) {
			continue
		}
		if _, err := d.World.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{e}}); err != nil && ctx.Err() == nil {
			d.Logger.Warn("camera: declare camera stream", "entity", id, "error", err)
		}
	}
}

// foundVideo takes in the display size (0, 0: not known) and codec string
// a worker found its stream's video to have and, when it is not what was
// found before,
// declares the camera's streams again. It returns when the VideoComponent
// was pushed, so the frames written after it have it before them.
func (d *Driver) foundVideo(ctx context.Context, k workerKey, cam, spec string, width, height int, codec string) {
	d.mu.Lock()
	if d.found == nil || d.found[k.entity] == (foundSize{spec, width, height, codec}) {
		d.mu.Unlock()
		return
	}
	d.found[k.entity] = foundSize{spec, width, height, codec}
	camera := d.cameras[cam]
	d.mu.Unlock()
	if camera == nil {
		return
	}
	d.declare(ctx, camera, Declarations(camera))
}

// wanted reports whether someone reads the frames of a stream entity.
func wanted(sc *pb.StreamComponent) bool {
	return len(goclient.StreamReaders(sc, pb.EntityComponent_EntityComponentVideoFrame)) > 0 ||
		len(goclient.StreamReaders(sc, pb.EntityComponent_EntityComponentImage)) > 0
}

// reconcileWorkers runs a worker for each stream of the camera whose entity
// someone reads, and stops the others.
func (d *Driver) reconcileWorkers(ctx context.Context, cam string, camera *pb.Entity, decl map[string]Declaration) {
	streams := camera.GetCamera().GetStreams()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.workers == nil {
		return
	}
	want := func(k workerKey) bool {
		dc, ok := decl[k.entity]
		return ok && dc.Index == k.index && wanted(d.readers[k.entity])
	}
	for k, w := range d.workers {
		if d.cameraOf[k.entity] != cam {
			continue
		}
		if k.index >= len(streams) || streamSpec(streams[k.index]) != w.spec || !want(k) {
			w.cancel()
			delete(d.workers, k)
		}
	}
	for id, dc := range decl {
		k := workerKey{id, dc.Index}
		if _, ok := d.workers[k]; ok || !want(k) {
			continue
		}
		s := streams[dc.Index]
		src, err := NewSource(s, d.BaseURL)
		if err != nil {
			continue
		}
		wctx, cancel := context.WithCancel(ctx)
		w := &worker{spec: streamSpec(s), cancel: cancel, done: make(chan struct{})}
		d.workers[k] = w
		go func() {
			defer close(w.done)
			d.runWorker(wctx, k, cam, w.spec, src)
		}()
	}
}

func (d *Driver) stopAll() {
	d.mu.Lock()
	ws := d.workers
	d.workers = nil
	d.mu.Unlock()
	for _, w := range ws {
		w.cancel()
	}
	for _, w := range ws {
		<-w.done
	}
}

// runWorker pulls a source, over again after it fails, until ctx is done.
func (d *Driver) runWorker(ctx context.Context, k workerKey, cam, spec string, src Source) {
	log := d.Logger.With("entity", k.entity, "stream", k.index)
	log.Info("camera: pulling camera stream")
	defer log.Info("camera: stopped pulling camera stream")

	backoff := time.Second
	failed := false
	for ctx.Err() == nil {
		started := time.Now()
		err := d.pullOnce(ctx, k, cam, spec, func() {
			if failed {
				failed = false
				d.setState(ctx, k.entity, cam, nil)
			}
		}, src)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		if errors.Is(err, ErrUnsupported) {
			log.Warn("camera: camera stream cannot be pulled", "error", err)
			d.setState(ctx, k.entity, cam, err)
			failed = true
			backoff = 5 * time.Minute
		} else {
			log.Warn("camera: camera stream source failed", "error", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// setState says in the stream entity's DeviceComponent why nothing will
// come, or, with a nil reason, that frames come again. The rest of the
// component is kept.
func (d *Driver) setState(ctx context.Context, entity, cam string, reason error) {
	dev := &pb.DeviceComponent{}
	if resp, err := d.World.GetEntity(ctx, &pb.GetEntityRequest{Id: entity}); err == nil && resp.Entity.GetDevice() != nil {
		dev = proto.Clone(resp.Entity.GetDevice()).(*pb.DeviceComponent)
	} else if entity != cam {
		dev.Parent = proto.String(cam)
	}
	if reason != nil {
		dev.State = pb.DeviceState_DeviceStateFailed
		dev.Error = proto.String(reason.Error())
	} else {
		dev.State = pb.DeviceState_DeviceStateActive
		dev.Error = nil
	}
	if _, err := d.World.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{Id: entity, Device: dev}}}); err != nil && ctx.Err() == nil {
		d.Logger.Warn("camera: report camera stream state", "entity", entity, "error", err)
	}
}

// pullOnce runs the source once. Frames are written on their own goroutine
// so that a slow engine never stalls a source's read loop; when writing
// falls behind, frames are dropped up to the next keyframe. first is called
// when the first frame was written. An H264 keyframe whose SPS says a
// display size or profile other than the one declared has VideoComponent
// declared again before it is written.
func (d *Driver) pullOnce(ctx context.Context, k workerKey, cam, spec string, first func(), src Source) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	type queued struct {
		e      *pb.Entity
		size   bool // a keyframe of video: width, height and codec are what its SPS says
		width  int
		height int
		codec  string
	}
	queue := make(chan queued, 64)
	writeErr := make(chan error, 1)
	go func() {
		wrote := false
		w := streamwrite.New(d.Streams)
		defer w.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case f := <-queue:
				if f.size {
					d.foundVideo(ctx, k, cam, spec, f.width, f.height, f.codec)
				}
				if _, err := w.Write(ctx, f.e); err != nil {
					writeErr <- fmt.Errorf("write frame: %w", err)
					cancel()
					return
				}
				if !wrote {
					wrote = true
					first()
				}
			}
		}
	}()

	skip := false // dropping until the next keyframe
	err := src.Run(ctx, func(fr Frame) {
		if skip && !fr.Keyframe {
			return
		}
		skip = false
		q := queued{e: Sample(k.entity, fr)}
		if fr.Keyframe && fr.ContentType != ContentTypeJPEG {
			q.size, q.width, q.height, q.codec = true, fr.Width, fr.Height, webcodecs.Codec(fr.ContentType, fr.Body)
		}
		select {
		case queue <- q:
		default:
			skip = true
		}
	})
	select {
	case werr := <-writeErr:
		return werr
	default:
	}
	return err
}

// Sample is how a source's frame is written: a video_frame sample, or an
// image sample for a JPEG, at the time it was captured.
func Sample(entity string, fr Frame) *pb.Entity {
	e := &pb.Entity{Id: entity, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(fr.Captured)}}
	if fr.ContentType == ContentTypeJPEG {
		e.Image = &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: fr.ContentType}}, Data: fr.Body}
		return e
	}
	// said either way: a frame without it is one a reader can start at
	e.VideoFrame = &pb.VideoFrameComponent{Body: fr.Body, Keyframe: proto.Bool(fr.Keyframe)}
	return e
}
