// Package mediaserver delivers the raw streams of entities to clients in a
// form they can play. It exists for the frontend: a client opens one WebRTC
// session (SessionServer) and subscribes to (entity, component) pairs, the
// component being video_frame or image; every subscription becomes a video
// track whose frames the server sends: live ones as they arrive, synced
// and replayed ones paced on one clock for the whole session. RTSPServer offers the same streams to RTSP clients as they are,
// without transcoding.
//
// The server is a read-only client of the engine's API (Conn): it reads an
// entity to learn the codec of its video (VideoComponent.codec), and reads
// the component's samples. It never writes. The content type of a sample,
// the codec of a video frame or the format of an image, decides how it is
// played:
//
//	video/H264  passes through (Annex B access units)
//	image/jpeg  is encoded to H264, or VP8 on a node without an H264
//	            encoder (outputCodec)
//
// Anything else is refused. The Conn reads as the client, so the engine's
// policy decides what each client may watch. The package depends on
// nothing of the engine, so that it can be replaced by a separate process
// with the same edges: an HTTP (and RTSP) endpoint, and the engine's API.
package mediaserver

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
	"github.com/projectqai/hydris/pkg/media/webcodecs"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	contentTypeH264 = "video/H264"
	contentTypeJPEG = "image/jpeg"

	// h264Clock is the RTP clock of H264.
	h264Clock = 90000
)

// Conn is how the server reaches the engine, as one client.
type Conn struct {
	// GetEntity reads an entity's current state.
	GetEntity func(ctx context.Context, id string) (*pb.Entity, error)
	// Read reads the samples of a component of an entity.
	Read Reader
	// Watch watches the entities a filter matches: their state first, then
	// their changes. nil: synced playback is not offered.
	Watch Watcher
	// History reaches the recorded history. nil: no replay.
	History *HistoryConn
	// Pictures hands out every decoded picture of a component, in order,
	// from a decoder shared with others (FrameServer.Pictures), for synced
	// playback, which draws detections into them. nil: a session decodes
	// the component itself.
	Pictures func(ctx context.Context, entity string, component pb.EntityComponent) (next func() (*Picture, error), err error)
	// Analyzing says whether a detector takes frames of a component of an
	// entity now (FrameServer.Grabbing): its stream is analyzed, and played
	// synced, even while nothing is found in it. nil: a stream is analyzed
	// while detections name its frames.
	Analyzing func(entity string, component pb.EntityComponent) bool
}

// Watcher opens a watch of the world. next blocks for the next event and
// fails once the watch ended.
type Watcher func(ctx context.Context, filter *pb.EntityFilter) (next func() (*pb.EntityChangeEvent, error), err error)

// GRPCConn reaches the engine with gRPC clients.
func GRPCConn(world pb.WorldServiceClient, streams pb.StreamServiceClient) *Conn {
	return &Conn{
		GetEntity: func(ctx context.Context, id string) (*pb.Entity, error) {
			resp, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: id})
			if err != nil {
				return nil, err
			}
			return resp.Entity, nil
		},
		Read: GRPCReader(streams),
		Watch: func(ctx context.Context, filter *pb.EntityFilter) (func() (*pb.EntityChangeEvent, error), error) {
			w, err := world.WatchEntities(ctx, &pb.ListEntitiesRequest{Filter: filter})
			if err != nil {
				return nil, err
			}
			return w.Recv, nil
		},
	}
}

// ConnectConn reaches the engine with Connect clients, e.g. on a remote
// node.
func ConnectConn(world _goconnect.WorldServiceClient, streams _goconnect.StreamServiceClient) *Conn {
	return &Conn{
		GetEntity: func(ctx context.Context, id string) (*pb.Entity, error) {
			resp, err := world.GetEntity(ctx, connect.NewRequest(&pb.GetEntityRequest{Id: id}))
			if err != nil {
				return nil, err
			}
			return resp.Msg.Entity, nil
		},
		Read: ConnectReader(streams),
		Watch: func(ctx context.Context, filter *pb.EntityFilter) (func() (*pb.EntityChangeEvent, error), error) {
			w, err := world.WatchEntities(ctx, connect.NewRequest(&pb.ListEntitiesRequest{Filter: filter}))
			if err != nil {
				return nil, err
			}
			return func() (*pb.EntityChangeEvent, error) {
				if w.Receive() {
					return w.Msg(), nil
				}
				err := w.Err()
				_ = w.Close()
				if err == nil {
					err = fmt.Errorf("watch ended")
				}
				return nil, err
			}, nil
		},
	}
}

// ParseComponent reads the name of a component a client subscribes to:
// "video_frame" or "image"; empty is video_frame.
func ParseComponent(name string) (pb.EntityComponent, error) {
	switch name {
	case "", "video_frame":
		return pb.EntityComponent_EntityComponentVideoFrame, nil
	case "image":
		return pb.EntityComponent_EntityComponentImage, nil
	}
	return 0, fmt.Errorf("component %q: want video_frame or image", name)
}

// declaredContentType is the content type an entity declares for the
// samples of a component: the codec of its video for video_frame, "" when
// it declares none (an image carries its own codec).
func (c *Conn) declaredContentType(ctx context.Context, entityID string, component pb.EntityComponent) (string, error) {
	e, err := c.GetEntity(ctx, entityID)
	if err != nil {
		return "", err
	}
	if component == pb.EntityComponent_EntityComponentVideoFrame {
		return videoContentType(e.GetVideo().GetCodec()), nil
	}
	return "", nil
}

// videoContentType is the media type the server speaks of a video's
// codec string (VideoComponent.codec), the codec string itself for a codec
// it does not know, so that it is refused by name.
func videoContentType(codec string) string {
	if ct := webcodecs.ContentType(codec); ct != "" {
		return ct
	}
	return codec
}

// sample is one value of a stream as the server plays it: the body of a
// video frame or of an image, and what it carries.
type sample struct {
	ref         *pb.Reference // entity, component, and from = its fresh
	contentType string
	body        []byte
	keyframe    bool
}

// time is the sample's time, its fresh.
func (f *sample) time() time.Time { return f.ref.GetFrom().AsTime() }

// toSample takes the sample of a component out of a value read, nil when
// the value carries none. declared is what the entity declares (see
// declaredContentType); a video frame that comes with its VideoComponent
// says its codec itself.
func toSample(e *pb.Entity, component pb.EntityComponent, declared string) *sample {
	ref := &pb.Reference{EntityId: e.GetId(), Component: &component, From: e.GetLifetime().GetFresh()}
	switch component {
	case pb.EntityComponent_EntityComponentVideoFrame:
		vf := e.GetVideoFrame()
		if vf == nil {
			return nil
		}
		ct := declared
		if c := e.GetVideo().GetCodec(); c != "" {
			ct = videoContentType(c)
		}
		return &sample{ref: ref, contentType: ct, body: vf.GetBody(), keyframe: vf.GetKeyframe()}
	case pb.EntityComponent_EntityComponentImage:
		img := e.GetImage()
		if img == nil {
			return nil
		}
		ct := img.GetCodec().GetType()
		if img.GetPixels() != nil {
			ct = "image/x-raw" // not played
		}
		return &sample{ref: ref, contentType: ct, body: img.GetData(), keyframe: true}
	}
	return nil
}

// playable reports whether the server can play a content type.
func playable(ct string) bool {
	return strings.HasPrefix(ct, contentTypeH264) || strings.HasPrefix(ct, contentTypeJPEG)
}

// samples reads the samples of a component from a read's values, with
// the response they came in.
func samples(next func() (*pb.StreamReadResponse, error), component pb.EntityComponent, declared string) func() ([]*sample, *pb.StreamReadResponse, error) {
	return func() ([]*sample, *pb.StreamReadResponse, error) {
		resp, err := next()
		if err != nil {
			return nil, nil, err
		}
		fs := make([]*sample, 0, len(resp.GetValues()))
		for _, v := range resp.GetValues() {
			if f := toSample(v, component, declared); f != nil {
				fs = append(fs, f)
			}
		}
		return fs, resp, nil
	}
}

// Reader opens a read-only session of a component of an entity
// (StreamService.OpenRead). next blocks for the next values and fails once
// the read ended.
type Reader func(ctx context.Context, req *pb.OpenStream) (next func() (*pb.StreamReadResponse, error), err error)

// readScope opens a read of one component of an entity.
func readScope(entity string, component pb.EntityComponent, buffer uint32) *pb.OpenStream {
	return &pb.OpenStream{
		Read:   []*pb.StreamScope{{EntityId: entity, Component: component}},
		Buffer: uint32Ptr(buffer),
	}
}

// values returns the values of a session's responses, skipping the rest.
func values(recv func() (*pb.StreamResponse, error)) func() (*pb.StreamReadResponse, error) {
	return func() (*pb.StreamReadResponse, error) {
		for {
			r, err := recv()
			if err != nil {
				return nil, err
			}
			if v := r.GetValues(); v != nil {
				return v, nil
			}
		}
	}
}

// GRPCReader reads with a gRPC stream client.
func GRPCReader(c pb.StreamServiceClient) Reader {
	return func(ctx context.Context, req *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
		s, err := c.OpenRead(ctx, req)
		if err != nil {
			return nil, err
		}
		return values(s.Recv), nil
	}
}

// ConnectReader reads with a Connect stream client, e.g. one to a remote
// node.
func ConnectReader(c _goconnect.StreamServiceClient) Reader {
	return func(ctx context.Context, req *pb.OpenStream) (func() (*pb.StreamReadResponse, error), error) {
		s, err := c.OpenRead(ctx, connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		return values(func() (*pb.StreamResponse, error) {
			if s.Receive() {
				return s.Msg(), nil
			}
			err := s.Err()
			_ = s.Close()
			if err == nil {
				err = fmt.Errorf("stream read ended")
			}
			return nil, err
		}), nil
	}
}

// NewWebRTCAPI builds the WebRTC stack. ICE goes through the given UDP
// socket and TCP listener when set, so that all media shares one port;
// either may be nil.
func NewWebRTCAPI(udp net.PacketConn, tcp net.Listener) (*webrtc.API, error) {
	return newWebRTCAPI(udp, tcp, webrtc.SettingEngine{})
}

func newWebRTCAPI(udp net.PacketConn, tcp net.Listener, se webrtc.SettingEngine) (*webrtc.API, error) {
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		return nil, err
	}
	// when each frame was captured (see captureTimeURI)
	if err := me.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: captureTimeURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	// how long a player may hold a frame (see playoutDelayURI)
	if err := me.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: playoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	// NACK, sender reports, TWCC: sender reports carry the clock tracks are
	// synchronised by
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		return nil, err
	}
	if tcp != nil {
		se.SetICETCPMux(ice.NewTCPMuxDefault(ice.TCPMuxParams{Listener: tcp}))
	}
	if udp != nil {
		se.SetICEUDPMux(ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: udp}))
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)), nil
}

func uint32Ptr(v uint32) *uint32 { return &v }

// HistoryConn is how the server reaches the recorded history, for replay.
type HistoryConn struct {
	// Read reads the recorded samples of a component from from, or from the
	// keyframe at or before it, each with the detections made from it
	// (HistoryService.ReadStream). next fails with io.EOF at the end of
	// what is recorded, or of the frames whose detections are all in.
	// from and the order are on timeline: when the samples happened
	// (fresh) or when this node accepted them.
	Read func(ctx context.Context, entity string, component pb.EntityComponent, from time.Time, keyframe bool, timeline pb.HistoryTimeline) (next func() ([]*pb.RecordedSample, error), err error)
}

// GRPCHistory reaches the history with a gRPC client.
func GRPCHistory(c pb.HistoryServiceClient) *HistoryConn {
	return &HistoryConn{
		Read: func(ctx context.Context, entity string, component pb.EntityComponent, from time.Time, keyframe bool, timeline pb.HistoryTimeline) (func() ([]*pb.RecordedSample, error), error) {
			s, err := c.ReadStream(ctx, &pb.HistoryReadStreamRequest{EntityId: entity, Component: component, From: timestamppb.New(from), Keyframe: keyframe, Timeline: timeline})
			if err != nil {
				return nil, err
			}
			return func() ([]*pb.RecordedSample, error) {
				r, err := s.Recv()
				if err != nil {
					return nil, err
				}
				return r.GetSamples(), nil
			}, nil
		},
	}
}

// ConnectHistory reaches the history with a Connect client, e.g. one to a
// remote node.
func ConnectHistory(c _goconnect.HistoryServiceClient) *HistoryConn {
	return &HistoryConn{
		Read: func(ctx context.Context, entity string, component pb.EntityComponent, from time.Time, keyframe bool, timeline pb.HistoryTimeline) (func() ([]*pb.RecordedSample, error), error) {
			s, err := c.ReadStream(ctx, connect.NewRequest(&pb.HistoryReadStreamRequest{EntityId: entity, Component: component, From: timestamppb.New(from), Keyframe: keyframe, Timeline: timeline}))
			if err != nil {
				return nil, err
			}
			return func() ([]*pb.RecordedSample, error) {
				if s.Receive() {
					return s.Msg().GetSamples(), nil
				}
				err := s.Err()
				_ = s.Close()
				if err == nil {
					err = io.EOF
				}
				return nil, err
			}, nil
		},
	}
}
