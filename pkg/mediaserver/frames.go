package mediaserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"mime"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/pkg/media/annexb"
	"github.com/projectqai/hydris/pkg/media/jpegdec"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"go.opentelemetry.io/otel/attribute"
)

// FrameServer is the MediaService: it hands out decoded frames of a
// component of an entity (video_frame or image) one at a time, at the
// caller's pace (GrabFrame). Each component asked for is
// read and decoded once, by a grabber that keeps only its newest picture,
// for as long as someone keeps asking. A picture is JPEG encoded only when
// someone takes it.
//
// Video is decoded with a hal video decoder (hal.OpenVideoDecoder): every
// access unit gives its own picture or none, so each picture is known to
// be the frame it was decoded from.
// Its pictures are BT.601 full range (JFIF), as image/jpeg and the
// ycbcr420 planes take them, whatever the stream coded.
//
// A grabber reads with the server's own Conn; each call is checked with
// Authorize, as the caller, before it gets a frame.
type FrameServer struct {
	conn *Conn
	// Authorize says whether the caller of a request may read a component
	// of an entity. peerAddr is the request's. nil: everyone may.
	Authorize func(ctx context.Context, peerAddr, entityID string, component pb.EntityComponent) error
	Logger    *slog.Logger

	mu       sync.Mutex
	grabbers map[grabKey]*grabber
	callers  map[grabKey]*grabCalls // who asks for frames, by component
}

// grabCalls are the GrabFrame calls for one component: those running, and
// when the last one ended.
type grabCalls struct {
	running int
	ended   time.Time
}

var _ _goconnect.MediaServiceHandler = (*FrameServer)(nil)

const (
	// grabIdle is how long a grabber runs on after its last caller
	grabIdle = 30 * time.Second
	// grabWait is how long GrabFrame waits for a frame by default
	grabWait = 10 * time.Second
	// grabActive: a component someone asked for a frame of this recently
	// is being analyzed (Grabbing)
	grabActive = 3 * time.Second
)

type grabKey struct {
	entity    string
	component pb.EntityComponent
}

// NewFrameServer serves frames read through conn.
func NewFrameServer(conn *Conn) *FrameServer {
	return &FrameServer{conn: conn, grabbers: make(map[grabKey]*grabber), callers: make(map[grabKey]*grabCalls)}
}

// Grabbing says whether someone, a detector, is taking frames of a
// component of an entity now: a GrabFrame call for it runs, or one ended
// within grabActive. A detector that keeps finding nothing is still
// analyzing the stream.
func (s *FrameServer) Grabbing(entity string, component pb.EntityComponent) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.callers[grabKey{entity, component}]
	return c != nil && (c.running > 0 || time.Since(c.ended) <= grabActive)
}

// called notes a GrabFrame call for key; the returned func notes its end.
func (s *FrameServer) called(key grabKey) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.callers[key]
	if c == nil {
		c = &grabCalls{}
		s.callers[key] = c
	}
	c.running++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		c.running--
		c.ended = time.Now()
	}
}

func (s *FrameServer) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// Grabbable says why GrabFrame cannot decode a content type, nil when it
// can: JPEG images, and video a hal decoder on this node decodes.
func Grabbable(contentType string) error {
	kind, err := grabKindOf(contentType)
	if err != nil {
		return err
	}
	if kind != "jpeg" {
		return hal.VideoDecoderAvailable(kind)
	}
	return nil
}

// grabKindOf says how frames of a content type are decoded: "jpeg" as they
// are, "h264" or "h265" with a hal video decoder.
func grabKindOf(ct string) (string, error) {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mt = ct
	}
	switch strings.ToLower(mt) {
	case "image/jpeg", "video/mjpeg", "video/jpeg":
		return "jpeg", nil
	case "video/h264":
		return "h264", nil
	case "video/h265", "video/hevc":
		return "h265", nil
	case "":
		return "", errors.New("neither the sample nor its entity says what it carries")
	}
	return "", fmt.Errorf("cannot decode %s", ct)
}

// GrabFrame implements MediaService.GrabFrame.
func (s *FrameServer) GrabFrame(ctx context.Context, req *connect.Request[pb.GrabFrameRequest]) (*connect.Response[pb.GrabFrameResponse], error) {
	m := req.Msg
	if m.GetEntityId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("entity_id is required"))
	}
	component := pb.EntityComponent_EntityComponentVideoFrame
	if m.Component != nil {
		component = m.GetComponent()
	}
	switch component {
	case pb.EntityComponent_EntityComponentVideoFrame, pb.EntityComponent_EntityComponentImage:
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("cannot grab frames of %s: only video_frame and image", component))
	}
	if s.Authorize != nil {
		if err := s.Authorize(ctx, req.Peer().Addr, m.GetEntityId(), component); err != nil {
			return nil, err
		}
	}
	wait := grabWait
	if m.WaitMs != nil {
		wait = time.Duration(m.GetWaitMs()) * time.Millisecond
	}
	var after time.Time
	if m.After != nil {
		after = m.GetAfter().AsTime()
	}

	var planes bool
	switch m.GetFormat() {
	case pb.PictureFormat_PictureFormatUnspecified, pb.PictureFormat_PictureFormatJpeg:
	case pb.PictureFormat_PictureFormatYCbCr420:
		planes = true
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unknown picture format %d", m.GetFormat()))
	}
	maxWidth := int(m.GetMaxWidth())

	key := grabKey{m.GetEntityId(), component}
	defer s.called(key)()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		g := s.grabber(key)
		f, changed, err := g.newer(after)
		if f != nil {
			start := time.Now()
			resp := &pb.GrabFrameResponse{Frame: f.ref}
			var w, h int
			var err error
			if planes {
				var p *pb.YCbCr420
				p, w, h, err = f.ycbcr420(maxWidth)
				resp.Picture = &pb.GrabFrameResponse_Ycbcr420{Ycbcr420: p}
			} else {
				var b []byte
				b, w, h, err = f.asJPEG(maxWidth)
				resp.Picture = &pb.GrabFrameResponse_Jpeg{Jpeg: b}
			}
			if err != nil {
				return nil, connect.NewError(connect.CodeInternal, err)
			}
			// from its decode to its scaled copy ready to send: how long it
			// waited for the caller, and the scaling and packing
			stageSpan(f.ref, "media.grab", f.pic.Decoded, attribute.Bool("hydris.media.planes", planes), attribute.Int("hydris.media.max_width", maxWidth),
				attribute.Int("hydris.frame.width", w), attribute.Int("hydris.frame.height", h),
				attribute.Int64("hydris.media.waited_ms", start.Sub(f.pic.Decoded).Milliseconds()))
			resp.Width, resp.Height = uint32(w), uint32(h) //nolint:gosec // image size
			return connect.NewResponse(resp), nil
		}
		if err != nil {
			s.drop(key, g)
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, connect.NewError(connect.CodeCanceled, ctx.Err())
		case <-timer.C:
			return nil, connect.NewError(connect.CodeDeadlineExceeded, fmt.Errorf("no new frame on %s %s within %v", key.entity, key.component, wait))
		case <-changed:
		}
	}
}

// Pictures hands out every picture decoded from a component of an entity,
// in order, from the decoder GrabFrame takes its frames from: a component
// is decoded once however many want it. The caller is not checked (the
// media server's sessions check their clients themselves). next fails once
// the component's read failed, or ctx ended.
func (s *FrameServer) Pictures(ctx context.Context, entity string, component pb.EntityComponent) (func() (*Picture, error), error) {
	key := grabKey{entity, component}
	ch := make(chan *Picture, pictureQueue)
	var g *grabber
	for {
		g = s.grabber(key)
		g.mu.Lock()
		failed := g.err
		if failed == nil {
			if g.subs == nil {
				g.subs = make(map[chan *Picture]struct{})
			}
			g.subs[ch] = struct{}{}
		}
		g.mu.Unlock()
		if failed == nil {
			break
		}
		s.drop(key, g) // a failed one: start afresh
	}
	go func() {
		<-ctx.Done()
		g.mu.Lock()
		if _, ok := g.subs[ch]; ok {
			delete(g.subs, ch)
			g.lastUsed = time.Now()
		}
		g.mu.Unlock()
	}()
	return func() (*Picture, error) {
		select {
		case p, ok := <-ch:
			if ok {
				return p, nil
			}
			g.mu.Lock()
			err := g.err
			g.mu.Unlock()
			return nil, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, nil
}

// grabber returns the running grabber of a component, starting one if there is
// none, and marks it used.
func (s *FrameServer) grabber(key grabKey) *grabber {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.grabbers[key]
	if !ok {
		ctx, cancel := context.WithCancel(context.Background())
		g = &grabber{key: key, cancel: cancel, changed: make(chan struct{})}
		s.grabbers[key] = g
		go s.run(ctx, g)
	}
	g.touch()
	return g
}

// drop forgets a grabber that failed, so that the next call starts afresh.
func (s *FrameServer) drop(key grabKey, g *grabber) {
	s.mu.Lock()
	if s.grabbers[key] == g {
		delete(s.grabbers, key)
	}
	s.mu.Unlock()
	g.cancel()
}

func (s *FrameServer) run(ctx context.Context, g *grabber) {
	defer g.cancel()
	errc := make(chan error, 1)
	go func() { errc <- g.read(ctx, s.conn) }()

	tick := time.NewTicker(grabIdle / 3)
	defer tick.Stop()
	for {
		select {
		case err := <-errc:
			if ctx.Err() == nil {
				s.log().Debug("media: grabber ended", "entity", g.key.entity, "component", g.key.component, "error", err)
			}
			g.fail(err)
			return
		case <-tick.C:
			if g.idle() > grabIdle {
				s.mu.Lock()
				if s.grabbers[g.key] == g {
					delete(s.grabbers, g.key)
				}
				s.mu.Unlock()
				g.cancel()
				<-errc
				return
			}
		}
	}
}

// grabbed is a frame: a decoded picture, or a JPEG image as it came. It is
// handed out in the format and at the size asked for (GrabFrameRequest),
// each made when first asked for and kept for the next caller.
type grabbed struct {
	ref           *pb.Reference
	pic           *Picture
	width, height int // its size

	mu     sync.Mutex
	levels []*image.YCbCr       // levels[k]: the picture in 4:2:0, halved k times
	jpegs  map[int][]byte       // by level
	planes map[int]*pb.YCbCr420 // by level
}

// halvings is how often the picture is halved to be at most maxWidth wide
// (0: as wide as it is).
func (f *grabbed) halvings(maxWidth int) int {
	k := 0
	for w, h := f.width, f.height; maxWidth > 0 && w > maxWidth && w >= 2 && h >= 2; w, h = w/2, h/2 {
		k++
	}
	return k
}

// level is the picture in 4:2:0 halved k times. Called with mu held.
func (f *grabbed) level(k int) (*image.YCbCr, error) {
	if len(f.levels) == 0 {
		m, err := f.pic.YCbCr420()
		if err != nil {
			return nil, err
		}
		f.levels = append(f.levels, m)
	}
	for len(f.levels) <= k {
		f.levels = append(f.levels, halve(f.levels[len(f.levels)-1]))
	}
	return f.levels[k], nil
}

// asJPEG is the picture JPEG encoded, at most maxWidth wide, and its size.
// A frame that came as JPEG and fits is returned as it came.
func (f *grabbed) asJPEG(maxWidth int) ([]byte, int, int, error) {
	k := f.halvings(maxWidth)
	if k == 0 && f.pic.JPEG != nil {
		return f.pic.JPEG, f.width, f.height, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.level(k)
	if err != nil {
		return nil, 0, 0, err
	}
	b, ok := f.jpegs[k]
	if !ok {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, m, &jpeg.Options{Quality: 85}); err != nil {
			return nil, 0, 0, err
		}
		if f.jpegs == nil {
			f.jpegs = make(map[int][]byte)
		}
		b = buf.Bytes()
		f.jpegs[k] = b
	}
	return b, m.Rect.Dx(), m.Rect.Dy(), nil
}

// ycbcr420 is the picture as tightly packed 4:2:0 planes, at most maxWidth
// wide, and its size: a caller that asks for it decodes nothing again.
func (f *grabbed) ycbcr420(maxWidth int) (*pb.YCbCr420, int, int, error) {
	k := f.halvings(maxWidth)
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.level(k)
	if err != nil {
		return nil, 0, 0, err
	}
	p, ok := f.planes[k]
	if !ok {
		if f.planes == nil {
			f.planes = make(map[int]*pb.YCbCr420)
		}
		p = packI420(m)
		f.planes[k] = p
	}
	return p, m.Rect.Dx(), m.Rect.Dy(), nil
}

// packI420 copies a 4:2:0 picture's planes without row padding.
func packI420(m *image.YCbCr) *pb.YCbCr420 {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	cw, ch := (w+1)/2, (h+1)/2
	y, cb, cr := make([]byte, w*h), make([]byte, cw*ch), make([]byte, cw*ch)
	for row := 0; row < h; row++ {
		i := m.YOffset(m.Rect.Min.X, m.Rect.Min.Y+row)
		copy(y[row*w:(row+1)*w], m.Y[i:i+w])
	}
	for row := 0; row < ch; row++ {
		i := m.COffset(m.Rect.Min.X, m.Rect.Min.Y+2*row)
		copy(cb[row*cw:(row+1)*cw], m.Cb[i:i+cw])
		copy(cr[row*cw:(row+1)*cw], m.Cr[i:i+cw])
	}
	return &pb.YCbCr420{Y: y, Cb: cb, Cr: cr}
}

// halve scales a 4:2:0 picture to half its size, averaging 2×2 samples.
func halve(m *image.YCbCr) *image.YCbCr {
	w, h := m.Rect.Dx()/2, m.Rect.Dy()/2
	out := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	avg := func(src []byte, stride, x, y int) byte {
		i := y*stride + x
		return byte((int(src[i]) + int(src[i+1]) + int(src[i+stride]) + int(src[i+stride+1]) + 2) / 4)
	}
	for y := range h {
		for x := range w {
			out.Y[y*out.YStride+x] = avg(m.Y, m.YStride, 2*x, 2*y)
		}
	}
	cw, ch := (w+1)/2, (h+1)/2
	for y := range ch {
		for x := range cw {
			if 2*x+1 < (m.Rect.Dx()+1)/2 && 2*y+1 < (m.Rect.Dy()+1)/2 {
				out.Cb[y*out.CStride+x] = avg(m.Cb, m.CStride, 2*x, 2*y)
				out.Cr[y*out.CStride+x] = avg(m.Cr, m.CStride, 2*x, 2*y)
			} else {
				out.Cb[y*out.CStride+x] = m.Cb[2*y*m.CStride+2*x]
				out.Cr[y*out.CStride+x] = m.Cr[2*y*m.CStride+2*x]
			}
		}
	}
	return out
}

// grabber reads one component and keeps its newest decoded frame, and hands
// every one to its subscribers (Pictures).
type grabber struct {
	key    grabKey
	cancel context.CancelFunc

	mu       sync.Mutex
	newest   *grabbed
	err      error
	changed  chan struct{} // closed and replaced when newest or err changes
	lastUsed time.Time
	subs     map[chan *Picture]struct{}
}

// pictureQueue is how many decoded pictures wait for a subscriber that is
// behind; more are dropped. A synced encoder is behind by design: it holds
// each picture until it is due, the playout delay after its fresh, so the
// queue holds that delay's pictures (2 s at 30 fps). Subscribers share the
// pictures, they are not copied: the memory is that of the pictures the
// furthest behind holds, not per subscriber. Sessions share one encoder
// per stream and timing (shared.go), so a component has at most a couple
// of subscribers.
const pictureQueue = 64

// subscribers is how many take every picture (Pictures).
func (g *grabber) subscribers() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.subs)
}

func (g *grabber) touch() {
	g.mu.Lock()
	g.lastUsed = time.Now()
	g.mu.Unlock()
}

func (g *grabber) idle() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.subs) > 0 {
		return 0
	}
	return time.Since(g.lastUsed)
}

// newer returns the newest frame if it is newer than after (any, if after
// is zero), else a channel closed at the next change and the error that
// stopped the grabber, if one did.
func (g *grabber) newer(after time.Time) (*grabbed, <-chan struct{}, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lastUsed = time.Now()
	if f := g.newest; f != nil && (after.IsZero() || f.ref.GetFrom().AsTime().After(after)) {
		return f, nil, nil
	}
	return nil, g.changed, g.err
}

func (g *grabber) publish(f *grabbed, pic *Picture) {
	g.mu.Lock()
	g.newest = f
	close(g.changed)
	g.changed = make(chan struct{})
	for ch := range g.subs {
		select {
		case ch <- pic:
		default: // behind: it loses this one rather than hold up the rest
		}
	}
	g.mu.Unlock()
}

func (g *grabber) fail(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		err = connect.NewError(connect.CodeUnavailable, errors.New("stream read ended"))
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		err = connect.NewError(connect.CodeUnavailable, err)
	}
	g.mu.Lock()
	g.err = err
	close(g.changed)
	g.changed = make(chan struct{})
	for ch := range g.subs {
		close(ch)
	}
	g.subs = nil
	g.mu.Unlock()
}

// read reads the component and decodes its samples until ctx ends or the
// read fails.
func (g *grabber) read(ctx context.Context, conn *Conn) error {
	declared, err := conn.declaredContentType(ctx, g.key.entity, g.key.component)
	if err != nil {
		return err
	}
	req := readScope(g.key.entity, g.key.component, subscriptionQueue)
	req.HeartbeatIntervalMs = uint32Ptr(0)
	next, err := conn.Read(ctx, req)
	if err != nil {
		return err
	}
	dec := &frameDecoder{}
	defer dec.close()
	for {
		resp, err := next()
		if err != nil {
			return err
		}
		if resp.GetMissed() > 0 {
			dec.skipped() // the engine skipped ahead: what follows refers to frames we never got
		}
		for _, v := range resp.GetValues() {
			f := toSample(v, g.key.component, declared)
			if f == nil {
				continue
			}
			if f.contentType == "" && len(f.body) > 0 {
				// a producer declares what it writes before its first
				// frame, but maybe after this read began (a camera and
				// its detector starting together): ask again
				if d, err := conn.declaredContentType(ctx, g.key.entity, g.key.component); err == nil && d != "" {
					declared = d
					f = toSample(v, g.key.component, declared)
				}
			}
			start := time.Now()
			pic, err := dec.decode(f)
			if err != nil {
				return err
			}
			if pic != nil {
				pic.Decoded = time.Now()
				stageSpan(pic.Ref, "media.decode", start, attribute.String("hydris.media.codec", dec.kind),
					attribute.Int("hydris.frame.bytes", len(f.body)), attribute.Int("hydris.media.subscribers", g.subscribers()))
				g.publish(&grabbed{ref: pic.Ref, pic: pic, width: pic.Width, height: pic.Height}, pic)
			}
		}
	}
}

// Picture is a decoded frame of a stream: the picture of a video frame, or
// a JPEG image as it came.
type Picture struct {
	// the sample it was decoded from: entity, component and from = its
	// fresh
	Ref *pb.Reference
	// the picture of a video frame; nil for a JPEG image. Shared: not to
	// be written.
	Image *image.YCbCr
	// a JPEG image as it came, and its size
	JPEG          []byte
	Width, Height int
	// Decoded is when it was decoded here
	Decoded time.Time

	once    sync.Once
	decoded *image.YCbCr // the JPEG, decoded
	decErr  error
}

// YCbCr420 is the picture in 4:2:0: a video frame's as it is, a JPEG
// image decoded when first asked for, once for all who share the Picture
// (the plain and the annotated view of a stream, and GrabFrame). Shared:
// not to be written.
func (p *Picture) YCbCr420() (*image.YCbCr, error) {
	if p.Image != nil {
		return jpegdec.To420(p.Image), nil
	}
	p.once.Do(func() { p.decoded, p.decErr = jpegdec.Decode420(p.JPEG) })
	return p.decoded, p.decErr
}

// frameDecoder decodes the samples of one component in order, as they come:
// video from a keyframe on (and again from the next after skipped), each
// access unit its own picture or none, and JPEG images as they are.
type frameDecoder struct {
	dec     hal.VideoDecoder
	kind    string
	h264ps  annexb.Params
	h265ps  annexb.H265Params
	started bool // a keyframe was decoded since the start or a skip
}

// skipped says frames were missed: decoding starts over at a keyframe.
func (d *frameDecoder) skipped() { d.started = false }

func (d *frameDecoder) close() {
	if d.dec != nil {
		d.dec.Close()
		d.dec = nil
	}
}

// decode decodes one frame: its picture, or nil when it gives none (yet).
// It fails for a stream it cannot decode.
func (d *frameDecoder) decode(f *sample) (*Picture, error) {
	if len(f.body) == 0 {
		return nil, nil
	}
	k, err := grabKindOf(f.contentType)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	if k == "jpeg" {
		ic, _, err := image.DecodeConfig(bytes.NewReader(f.body))
		if err != nil || !jpegComplete(f.body) {
			return nil, nil // a broken image, or one cut short
		}
		return &Picture{Ref: f.ref, JPEG: f.body, Width: ic.Width, Height: ic.Height}, nil
	}
	if d.kind != "" && k != d.kind {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("stream changed codec from %s to %s", d.kind, k))
	}
	d.kind = k
	nalus := annexb.Split(f.body)
	var key bool
	if k == "h264" {
		nalus, key, _ = d.h264ps.Prepare(nalus)
	} else {
		nalus, key = d.h265ps.Prepare(nalus)
	}
	if len(nalus) == 0 {
		return nil, nil
	}
	if !d.started {
		if !key {
			return nil, nil
		}
		d.started = true
	}
	if d.dec == nil {
		if d.dec, err = hal.OpenVideoDecoder(k); err != nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err)
		}
	}
	pic, err := d.dec.Decode(annexb.Join(nalus))
	if err != nil {
		// the decoder refused the stream (a hardware decoder may only do
		// so here, creating its session from the first keyframe's
		// parameter sets) and is unusable: like no decoder at all, the
		// stream cannot be decoded here, and what needs it plays without
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	if pic == nil {
		return nil, nil
	}
	return &Picture{Ref: f.ref, Image: pic, Width: pic.Rect.Dx(), Height: pic.Rect.Dy()}, nil
}

// jpegComplete says whether a JPEG image runs to its end (EOI) marker. A
// header alone decodes as a config, so an image cut short (an MJPEG frame
// that lost packets) passes image.DecodeConfig and fails only when decoded
// in full. Zero bytes after the marker, which some cameras pad frames to a
// buffer size with, are allowed.
func jpegComplete(b []byte) bool {
	b = bytes.TrimRight(b, "\x00")
	return len(b) >= 4 && b[len(b)-2] == 0xFF && b[len(b)-1] == 0xD9
}
