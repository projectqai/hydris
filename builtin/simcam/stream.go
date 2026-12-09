package simcam

import (
	"context"
	"time"

	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/pkg/streamwrite"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The camera writes what it renders to its entity as image samples: one
// JPEG per frame, at the time it was rendered, each replacing the one kept
// before it, so a reader that arrives gets a picture at once. It renders
// only while someone reads: it watches the entity's StreamComponent, which
// the engine keeps.

const (
	streamWidth  = 640
	streamHeight = 360
	jpegQuality  = 75

	imageFormat = "image/jpeg"
)

func streamFrame(camID string, jpeg []byte, now time.Time) *pb.Entity {
	return &pb.Entity{
		Id:       camID,
		Lifetime: &pb.Lifetime{Fresh: timestamppb.New(now)},
		Image: &pb.ImageComponent{
			Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: imageFormat}},
			Width:    proto.Uint32(streamWidth),
			Height:   proto.Uint32(streamHeight),
			Data:     jpeg,
		},
	}
}

// streamEmitter writes the camera's frames. It never blocks the render
// loop: writing happens on its own goroutine, and a frame that arrives while
// the previous one is still being written replaces any that is waiting.
type streamEmitter struct {
	cam  *camera
	sb   pb.StreamServiceClient
	next chan emitted
}

type emitted struct {
	f *pb.Entity
	// written, if set, is told which sample it became, once written; not
	// called when the frame is replaced or the write fails
	written func(*pb.Reference)
}

func (cam *camera) newStreamEmitter(ctx context.Context, sb pb.StreamServiceClient) *streamEmitter {
	e := &streamEmitter{cam: cam, sb: sb, next: make(chan emitted, 1)}
	go e.run(ctx)
	return e
}

func (e *streamEmitter) emit(jpeg []byte, now time.Time, written func(*pb.Reference)) {
	f := emitted{f: streamFrame(e.cam.id, jpeg, now), written: written}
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

func (e *streamEmitter) run(ctx context.Context) {
	var lastWarn time.Time
	w := streamwrite.New(e.sb)
	defer w.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case it := <-e.next:
			fresh, err := w.Write(ctx, it.f)
			if err != nil {
				if ctx.Err() == nil && time.Since(lastWarn) > 10*time.Second {
					e.cam.logger.Warn("simcam: write stream frame", "error", err)
					lastWarn = time.Now()
				}
				continue
			}
			if it.written != nil && len(fresh) == 1 {
				it.written(frameReference(e.cam.id, fresh[0]))
			}
		}
	}
}

// frameReference names a sample of the camera's images.
func frameReference(camID string, fresh *timestamppb.Timestamp) *pb.Reference {
	c := pb.EntityComponent_EntityComponentImage
	return &pb.Reference{EntityId: camID, Component: &c, From: fresh}
}

// setReaders takes who is reading the camera's images, from the entity's
// StreamComponent. The camera renders only while someone reads.
func (cam *camera) setReaders(sc *pb.StreamComponent) {
	had := cam.readers.Swap(sc)
	if len(imageReaders(sc)) > len(imageReaders(had)) {
		signalDirty(cam.joined) // someone came: a fresh frame, now
	}
}

func imageReaders(sc *pb.StreamComponent) []string {
	return goclient.StreamReaders(sc, pb.EntityComponent_EntityComponentImage)
}

func (cam *camera) watched() bool {
	return len(imageReaders(cam.readers.Load())) > 0
}

func (cam *camera) onReaders(ev *pb.EntityChangeEvent) bool {
	if ev.T == pb.EntityChange_EntityChangeUpdated && ev.Entity != nil {
		cam.setReaders(ev.Entity.GetStream())
	}
	return true
}
