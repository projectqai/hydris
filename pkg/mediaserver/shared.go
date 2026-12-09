package mediaserver

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/attribute"
)

// What the server encodes itself (pictures with detections drawn in, images
// turned into H264) is encoded once per stream and way of timing, however
// many subscriptions of however many sessions play it: a shared encoder.
// Each subscription is a feed of it. A feed that joins, falls behind or
// asks for a keyframe (PLI, FIR) gets the next picture as a keyframe; until
// then it is sent nothing it could not decode.
//
// The encoder reads as the session that started it. A session joining one
// that runs reads once as itself first (authorizeRead), so a feed is only
// ever what its session could read.

const (
	// encodeAnnotated: decoded pictures with their detections drawn in
	encodeAnnotated = "annotated"
	// encodeTranscoded: images (JPEG) as H264
	encodeTranscoded = "transcoded"
)

// encodeKey names a shared encoder.
type encodeKey struct {
	entity    string
	component pb.EntityComponent
	kind      string
	// annotated: each picture held until it is due, drawn with the
	// detections in by then (in step), or drawn and sent at once (live)
	inStep bool
	// codec is what it encodes (outputCodec)
	codec string
}

// encodedUnit is an access unit of a shared encoder.
type encodedUnit struct {
	nalus [][]byte
	key   bool
	fresh time.Time // the sample's fresh; zero: it has none
}

// feedQueue is how many access units wait for a feed that is behind; more
// and it loses them, and waits for a keyframe.
const feedQueue = 8

type sharedEncoder struct {
	srv *SessionServer
	key encodeKey

	ready   chan struct{} // closed once started, or failed to
	openErr error         // why it failed to start (before ready)

	cancel context.CancelFunc
	done   chan struct{} // closed when it ends
	err    error         // why it ended (before done)

	wantKey atomic.Bool // the next picture is to be a keyframe

	mu    sync.Mutex
	feeds map[*encodedFeed]struct{}
}

// encodedFeed is one subscription's share of a shared encoder.
type encodedFeed struct {
	enc     *sharedEncoder
	ch      chan encodedUnit
	needKey bool         // it gets nothing until a keyframe (enc.mu)
	bitrate atomic.Int64 // what its receiver says it takes (REMB), bits/s; 0: unknown
}

// encoderStart starts what a shared encoder runs: called once, with the
// encoder's own context. run produces until ctx ends or it fails.
type encoderStart func(ctx context.Context, e *sharedEncoder) (run func() error, err error)

// joinEncoder joins the shared encoder of key, starting it with start if
// none runs. authorize checks that the joining session may read what it
// encodes; it is not called for the session that starts it, whose own read
// is the check.
func (srv *SessionServer) joinEncoder(ctx context.Context, key encodeKey, authorize func(ctx context.Context) error, start encoderStart) (*encodedFeed, error) {
	for {
		srv.encMu.Lock()
		e, running := srv.encoders[key]
		if !running {
			if srv.encoders == nil {
				srv.encoders = make(map[encodeKey]*sharedEncoder)
			}
			e = &sharedEncoder{srv: srv, key: key, ready: make(chan struct{}), done: make(chan struct{}), feeds: make(map[*encodedFeed]struct{})}
			srv.encoders[key] = e
		}
		srv.encMu.Unlock()

		if !running {
			// the first feed is there before it runs: it is not stopped
			// for having none
			f := e.addFeed()
			e.startWith(start)
			if e.openErr != nil {
				return nil, e.openErr
			}
			return f, nil
		}
		select {
		case <-e.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if e.openErr != nil {
			continue // it failed to start: start one afresh
		}
		if authorize != nil {
			if err := authorize(ctx); err != nil {
				return nil, err
			}
		}
		srv.encMu.Lock()
		current := srv.encoders[key] == e
		var f *encodedFeed
		if current {
			f = e.addFeed()
		}
		srv.encMu.Unlock()
		if current {
			return f, nil
		}
		// it stopped meanwhile: join the next one
	}
}

func (e *sharedEncoder) startWith(start encoderStart) {
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	run, err := start(ctx, e)
	if err != nil {
		cancel()
		e.openErr = err
		e.forget()
		close(e.ready)
		close(e.done)
		return
	}
	close(e.ready)
	go func() {
		err := run()
		if err == nil {
			err = errors.New("encoder ended")
		}
		e.err = err
		e.forget()
		cancel()
		close(e.done)
	}()
}

// forget removes it from the server's encoders, if it is still there.
func (e *sharedEncoder) forget() {
	e.srv.encMu.Lock()
	if e.srv.encoders[e.key] == e {
		delete(e.srv.encoders, e.key)
	}
	e.srv.encMu.Unlock()
}

func (e *sharedEncoder) addFeed() *encodedFeed {
	f := &encodedFeed{enc: e, ch: make(chan encodedUnit, feedQueue), needKey: true}
	e.mu.Lock()
	e.feeds[f] = struct{}{}
	e.mu.Unlock()
	e.requestKeyframe()
	return f
}

// requestKeyframe makes the next picture a keyframe. However many ask
// before it is encoded, it is one.
func (e *sharedEncoder) requestKeyframe() { e.wantKey.Store(true) }

// takeKeyframeRequest reports whether a keyframe was asked for since the
// last call.
func (e *sharedEncoder) takeKeyframeRequest() bool { return e.wantKey.Swap(false) }

// bitrate is what to stay under: the least any feed's receiver says it
// takes, 0 when none says.
func (e *sharedEncoder) bitrate() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	var least int64
	for f := range e.feeds {
		if b := f.bitrate.Load(); b > 0 && (least == 0 || b < least) {
			least = b
		}
	}
	return least
}

// emit hands an access unit to every feed. One that is behind loses it, and
// what follows until the next keyframe, which is asked for.
func (e *sharedEncoder) emit(u encodedUnit) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for f := range e.feeds {
		if f.needKey && !u.key {
			continue
		}
		select {
		case f.ch <- u:
			f.needKey = false
		default:
			f.needKey = true
			e.wantKey.Store(true)
		}
	}
}

// next is the feed's next access unit. It fails once the encoder ended, or
// ctx did.
func (f *encodedFeed) next(ctx context.Context) (encodedUnit, error) {
	select {
	case u := <-f.ch:
		return u, nil
	case <-f.enc.done:
		return encodedUnit{}, f.enc.err
	case <-ctx.Done():
		return encodedUnit{}, ctx.Err()
	}
}

// close leaves the encoder, and stops it after its last feed.
func (f *encodedFeed) close() {
	e := f.enc
	e.srv.encMu.Lock()
	e.mu.Lock()
	delete(e.feeds, f)
	last := len(e.feeds) == 0
	e.mu.Unlock()
	if last && e.srv.encoders[e.key] == e {
		delete(e.srv.encoders, e.key)
	}
	e.srv.encMu.Unlock()
	if last && e.cancel != nil {
		e.cancel()
	}
}

// nextFor is next for a subscription: its receiver's keyframe requests and
// bitrate reach the encoder before each access unit.
func (f *encodedFeed) nextFor(ctx context.Context, sub *subscription) (encodedUnit, error) {
	if sub.wantKey.Swap(false) {
		f.enc.requestKeyframe()
	}
	f.bitrate.Store(sub.remb.Load())
	return f.next(ctx)
}

// authorizeRead checks that conn may read a component, by opening a read of
// it and closing it again: the engine's policy decides at open.
func authorizeRead(ctx context.Context, conn *Conn, entity string, component pb.EntityComponent, pictures bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if pictures && conn.Pictures != nil {
		_, err := conn.Pictures(ctx, entity, component)
		return err
	}
	_, err := conn.Read(ctx, readScope(entity, component, 1))
	return err
}

// annotatedEncoder starts a shared encoder of pictures with detections
// drawn in, reading as conn.
func (srv *SessionServer) annotatedEncoder(conn *Conn, entity string, component pb.EntityComponent, declared string, inStep bool, codec string) encoderStart {
	return func(ctx context.Context, e *sharedEncoder) (func() error, error) {
		next, done, err := picturesOf(ctx, conn, entity, component, declared)
		if err != nil {
			return nil, err
		}
		dets := newDetections(entity, component)
		dets.analyzing = analyzingOf(conn, entity, component)
		go followDetections(ctx, dets, conn.Watch, srv.log())
		delay := srv.sharedPlayout()
		return func() error {
			defer done()
			b := &burner{}
			b.codec = codec
			defer b.close()
			for {
				p, err := next()
				if err != nil {
					return err
				}
				fresh := p.Ref.GetFrom()
				if fresh == nil {
					continue
				}
				// waiting for this encoder, after the decode
				taken := time.Now()
				stageSpan(p.Ref, "media.queue", p.Decoded)
				// in step: held until it is due, its detections in by
				// then; live: at once, with the detections known now
				var settled time.Time
				if inStep {
					var ok bool
					if settled, ok = waitDetections(ctx, dets, delay, fresh.AsTime()); !ok {
						return ctx.Err()
					}
				}
				analyzed, boxes := dets.at(fresh.AsTime())
				if inStep {
					// settled_ms: when its detections were known, after its
					// capture; -1: not before it was due
					settledMs := int64(-1)
					if !settled.IsZero() {
						settledMs = settled.Sub(fresh.AsTime()).Milliseconds()
					}
					stageSpan(p.Ref, "media.hold", taken, attribute.Int64("hydris.media.delay_ms", delay.current().Milliseconds()),
						attribute.Int64("hydris.media.settled_ms", settledMs),
						attribute.Int("hydris.media.boxes", len(boxes)),
						// whose detections it is drawn with: its own (0), the
						// nearest analyzed frame's, or none
						attribute.Bool("hydris.media.analyzed", analyzed != 0),
						attribute.Int64("hydris.media.detections_off_ms", time.Duration(analyzed-fresh.AsTime().UnixNano()).Milliseconds()))
				}
				if e.takeKeyframeRequest() {
					b.forceKeyframe()
				}
				b.target = e.bitrate()
				nalus, key, err := b.burn(p, boxes)
				if err != nil {
					return err
				}
				if nalus != nil {
					e.emit(encodedUnit{nalus: nalus, key: key, fresh: fresh.AsTime()})
				}
			}
		}, nil
	}
}

// transcodedEncoder starts a shared encoder of a component's JPEG images
// (or MJPEG video) as H264, reading as conn: the pictures of the stream's
// shared decoder, the newest each time it is ready for one. A picture is
// decoded once for this, the annotated view and GrabFrame together.
func (srv *SessionServer) transcodedEncoder(conn *Conn, entity string, component pb.EntityComponent, declared string, codec string) encoderStart {
	return func(ctx context.Context, e *sharedEncoder) (func() error, error) {
		next, done, err := picturesOf(ctx, conn, entity, component, declared)
		if err != nil {
			return nil, err
		}
		newest := newestOf(ctx, next)
		return func() error {
			defer done()
			enc := &picEncoder{codec: codec}
			defer enc.close()
			for {
				// each image is encoded against the last one encoded, not
				// the last one read: images passed over break nothing
				p, err := newest()
				if err != nil {
					return err
				}
				m, err := p.YCbCr420()
				if err != nil {
					continue // a broken image: no frame
				}
				if e.takeKeyframeRequest() {
					enc.forceKeyframe()
				}
				enc.target = e.bitrate()
				var fresh time.Time
				if f := p.Ref.GetFrom(); f != nil {
					fresh = f.AsTime()
				}
				nalus, key, err := enc.encode(m, fresh)
				if err != nil {
					return err
				}
				if nalus != nil {
					e.emit(encodedUnit{nalus: nalus, key: key, fresh: fresh})
				}
			}
		}, nil
	}
}

// newestOf reads pictures from next as they come and hands out the newest
// one each call, waiting for one when none came since the last: a reader
// that takes longer than pictures come skips to the latest.
func newestOf(ctx context.Context, next func() (*Picture, error)) func() (*Picture, error) {
	ready := make(chan struct{}, 1)
	var (
		mu     sync.Mutex
		newest *Picture
		failed error
	)
	go func() {
		for {
			p, err := next()
			mu.Lock()
			if err != nil {
				failed = err
			} else {
				newest = p
			}
			mu.Unlock()
			select {
			case ready <- struct{}{}:
			default:
			}
			if err != nil {
				return
			}
		}
	}()
	return func() (*Picture, error) {
		for {
			mu.Lock()
			p, err := newest, failed
			newest = nil
			mu.Unlock()
			if p != nil {
				return p, nil
			}
			if err != nil {
				return nil, err
			}
			select {
			case <-ready:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
}
