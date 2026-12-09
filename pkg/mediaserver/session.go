package mediaserver

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/projectqai/hydris/pkg/media/annexb"
	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// A client watches video over one WebRTC peer connection, its session,
// however many streams it shows. The server sends every frame itself:
// live frames as they arrive, synced and replayed ones on one clock for the
// whole session, so those stay in step with each other (see Timing).
//
// Signaling:
//
//  1. The client creates a peer connection with a data channel "control"
//     and no media, and POSTs its offer (application/sdp) to the session
//     endpoint. The answer comes back with status 201. ICE is not trickled.
//  2. Everything after that is JSON text on the control channel:
//
//     client → server
//     {"op":"subscribe","sub":"<id>","entity":"<entity id>","component":"video_frame|image","mode":"synced|aligned|live"}
//     {"op":"unsubscribe","sub":"<id>"}
//     {"op":"answer","sdp":"..."}
//
//     server → client
//     {"op":"offer","sdp":"..."}
//     {"op":"state","sub":"<id>","state":"pending|playing|gap|ended|error","error":"...","mode":"synced|live","delay_ms":340}
//     {"op":"detections","sub":"<id>","rtp":<RTP time of the frame they go with>,"detections":[{"id","label","confidence","x","y","width","height","frame_width","frame_height","mask"?:{"x","y","width","height","bits"}}]}
//
//     A subscription is of one component of an entity (ParseComponent:
//     video_frame when empty). It is one sendonly video track whose MediaStream id is
//     the subscription id. The server adds and removes tracks and makes the
//     offers; the client only answers. "ended" and "error" are final: the
//     subscription and its track are gone, and the client subscribes again
//     to retry.
//  3. The session ends when the control channel closes or the peer
//     connection fails.
//
// Modes: a subscription is "synced" unless it asks for "live" or "aligned".
// Aligned plays in step like synced (its state says "synced"), the frames as
// they are, with no detections drawn in, for a view that shows none. A synced
// subscription whose stream is analyzed (detections name its frames in
// DetectionComponent.frame) shows each frame with the detections made
// from the analyzed frame nearest to it: it plays later by the stream's
// latency (StreamComponent latency_ms) plus half the interval of analyzed
// frames, and before each frame
// the server sends a "detections" message with what to draw on it, when
// that changed. Without detections it plays its frames as they are, but
// still in step: every synced subscription of every session of the server
// plays each frame at its fresh plus one delay (see playout), the largest
// any of them needs (how late its frames reach the engine, how late its
// detections), so every view shows its cameras at the same instant. Only a stream the server cannot decode plays live: the
// client draws its detections. Its state says
// which it does, and again when that or its synced delay changes (a live
// one has no delay_ms: it plays as frames arrive); "live" subscriptions get no
// detections and draw what the world says (detection entities). No frame
// is held back longer than maxSyncedDelay.
//
// Timing: a frame's time is its sample's fresh. A live frame is sent as
// soon as it arrives: the server holds nothing back, and the browser's
// jitter buffer evens out how unevenly frames come. Its RTP timestamp
// follows its fresh on a clock of its own track (kept monotonic), so the
// decoder plays at the rate the frames were made, and no other stream's
// latency, skew or spike delays it. A synced frame is sent at fresh + what
// its detections need (detections.active) + a margin, the largest of the
// server's synced subscriptions; synced (and replayed) RTP timestamps are
// the fresh on one session clock, so RTCP sender reports map those tracks
// to the same wall clock. A synced frame that is already late, like the
// retained group of pictures a subscription starts with, goes out at once.

const (
	// the latency a synced frame is held for (StreamComponent latency_ms)
	// is already what is usual of late, jitter included, not a minimum:
	// the margin only covers getting from the engine to here. A frame
	// whose detections come later still plays when due, with those of the
	// analyzed frame nearest to it so far
	minPlayoutDelay   = 20 * time.Millisecond
	playoutMargin     = 10 * time.Millisecond
	rtpPayloadMax     = 1200
	subscriptionQueue = 90 // frames the engine queues per subscription before it skips to a keyframe
	// images the engine queues for a transcoder: only the newest. Every
	// image stands alone, so one encoded later than it arrived is only
	// late; a transcoder slower than its camera skips images instead of
	// falling behind by its whole queue
	transcodeQueue    = 1
	disconnectedGrace = 15 * time.Second
	// delayReport: a playing subscription's state is sent again when its
	// delay moved this much from the one sent
	delayReport      = 20 * time.Millisecond
	maxSubscriptions = 64
)

// SessionServer serves WebRTC sessions over HTTP.
type SessionServer struct {
	API *webrtc.API

	// Open returns how a session reaches the engine, for the request that
	// opens it: as the client, so that the engine's policy decides what it
	// may watch. An error refuses the session.
	Open func(r *http.Request) (*Conn, error)

	Logger *slog.Logger

	// the delay every session's synced subscriptions play at
	playoutOnce sync.Once
	playout     *playout

	// what the server encodes, once for every subscription (shared.go)
	encMu    sync.Mutex
	encoders map[encodeKey]*sharedEncoder
}

// sharedPlayout is the server's one playout delay, made on first use.
func (srv *SessionServer) sharedPlayout() *playout {
	srv.playoutOnce.Do(func() { srv.playout = newPlayout() })
	return srv.playout
}

func (srv *SessionServer) log() *slog.Logger {
	if srv.Logger != nil {
		return srv.Logger
	}
	return slog.Default()
}

func (srv *SessionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	conn, err := srv.Open(r)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	offer, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "failed to read offer", http.StatusBadRequest)
		return
	}
	answer, err := srv.open(string(offer), conn, sameHost(r.RemoteAddr))
	if err != nil {
		srv.log().Warn("media: session negotiation failed", "remote", r.RemoteAddr, "error", err)
		http.Error(w, "WebRTC negotiation failed", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/sdp")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(answer))
}

type controlMsg struct {
	Op     string `json:"op"`
	Sub    string `json:"sub,omitempty"`
	Entity string `json:"entity,omitempty"`
	// the component subscribed to, by name (ParseComponent)
	Component string `json:"component,omitempty"`
	Mode      string `json:"mode,omitempty"`
	// whether the server draws the detections into the pictures, apart from
	// how they are timed (mode) and from tracks; unset: synced draws them,
	// aligned and live do not
	DrawDetections *bool  `json:"draw_detections,omitempty"`
	DelayMs        *int64 `json:"delay_ms,omitempty"`
	// replay: the instant to play from (unix ms), whether to hold there,
	// and the speed (see replay.go)
	At     *int64 `json:"at,omitempty"`
	Paused bool   `json:"paused,omitempty"`
	// replay: "accepted" places the recording's frames by when this node
	// accepted them (as known); else by when they happened (fresh)
	Timeline string   `json:"timeline,omitempty"`
	Rate     *float64 `json:"rate,omitempty"`
	SDP      string   `json:"sdp,omitempty"`
	State    string   `json:"state,omitempty"`
	Error    string   `json:"error,omitempty"`
}

const (
	modeSynced = "synced"
	modeLive   = "live"
	// aligned plays in step like synced, but draws no detections in: the
	// frames as they are, each at its fresh plus the server's playout delay
	modeAligned = "aligned"
)

type session struct {
	srv  *SessionServer
	pc   *webrtc.PeerConnection
	conn *Conn
	log  *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	// the session clock of synced and replayed tracks: RTP time is
	// (fresh - epoch) at 90 kHz from rtpBase
	epoch   time.Time
	rtpBase uint32
	// the server's playout delay: a synced frame is shown this long after
	// its fresh, in this session as in every other
	delay *playout

	// local: the client runs on this host, so what it receives is not
	// short of bandwidth, whatever its estimate (REMB) says
	local bool

	mu          sync.Mutex
	dc          *webrtc.DataChannel
	subs        map[string]*subscription
	negotiating bool // an offer is out
	again       bool // tracks changed while it was
	closed      bool
}

type subscription struct {
	id, entity string
	component  pb.EntityComponent
	declared   string // the content type the entity declares for it
	codec      string // what its track sends: "h264" or "vp8" (outputCodec)
	track      *boundTrack
	sender     *webrtc.RTPSender
	cancel     context.CancelFunc

	// a subscription that may play synced follows the detections of its
	// stream
	dets       *detections
	synced     atomic.Bool  // it plays with detections drawn in now (playAnnotated)
	detLatency atomic.Int64 // how much later than its fresh its detections need a frame shown, ns (detections.active)
	lastFrame  int64        // the analyzed frame whose detections were sent last; -1: none sent
	undecoded  atomic.Bool  // its frames cannot be decoded here: it plays live
	// aligned: asked synced or aligned (not live, not a replay), so its
	// frames play in step with every other synced subscription, detections
	// drawn in or not
	aligned bool
	// draw: the detections are drawn into its pictures, when its stream is
	// analyzed and can be decoded here; live or in step alike
	draw bool
	// its stream's latency as the engine measures it (detections.streamLatency), ns
	streamLat atomic.Int64

	// replay subscriptions only (see replay.go)
	replay *replayCtl
	// a replay asked for live: played as recorded, without detections drawn in
	raw bool
	// the RTP time of the last frame sent, once one was
	lastTS uint32
	sentTS bool

	// its receiver asked for a keyframe (PLI, FIR): the next picture
	// encoded for it is one
	wantKey atomic.Bool
	// what its receiver says it takes (REMB), bits/s; 0: unknown, or a
	// receiver on this host (session.local), which is not held to it
	remb atomic.Int64
	// its receiver runs on this host: its REMB is not heeded
	local bool
}

// sameHost reports whether a request's remote address (host:port) is
// this host's: a loopback address or one of its interfaces'.
func sameHost(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

func (srv *SessionServer) open(offer string, conn *Conn, local bool) (string, error) {
	pc, err := srv.API.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return "", fmt.Errorf("create peer connection: %w", err)
	}
	var seed [4]byte
	_, _ = rand.Read(seed[:])
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{
		srv: srv, pc: pc, conn: conn, log: srv.log(),
		ctx: ctx, cancel: cancel, local: local,
		epoch: time.Now(), rtpBase: binary.BigEndian.Uint32(seed[:]),
		subs:  make(map[string]*subscription),
		delay: srv.sharedPlayout(),
	}
	s.delay.add(s)

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "control" {
			return
		}
		s.mu.Lock()
		s.dc = dc
		s.mu.Unlock()
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			if m.IsString {
				s.handle(m.Data)
			}
		})
		dc.OnClose(s.close)
	})
	var disconnected *time.Timer
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		switch st {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			s.close()
		case webrtc.PeerConnectionStateDisconnected:
			// may come back; give it a moment
			disconnected = time.AfterFunc(disconnectedGrace, func() {
				if s.pc.ConnectionState() == webrtc.PeerConnectionStateDisconnected {
					s.close()
				}
			})
		case webrtc.PeerConnectionStateConnected:
			if disconnected != nil {
				disconnected.Stop()
			}
		}
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		_ = pc.Close()
		return "", fmt.Errorf("set remote description: %w", err)
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		return "", fmt.Errorf("create answer: %w", err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		return "", fmt.Errorf("set local description: %w", err)
	}
	select {
	case <-gathered:
	case <-time.After(5 * time.Second):
		_ = pc.Close()
		return "", errors.New("ICE gathering timeout")
	}
	// a client that never opens its control channel is gone
	time.AfterFunc(30*time.Second, func() {
		s.mu.Lock()
		noControl := s.dc == nil
		s.mu.Unlock()
		if noControl {
			s.close()
		}
	})
	return pc.LocalDescription().SDP, nil
}

func (s *session) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for _, sub := range s.subs {
		sub.cancel()
	}
	s.subs = nil
	s.mu.Unlock()
	s.delay.remove(s)
	s.cancel()
	_ = s.pc.Close()
}

func (s *session) send(m any) {
	s.mu.Lock()
	dc := s.dc
	s.mu.Unlock()
	if dc == nil {
		return
	}
	b, _ := json.Marshal(m)
	_ = dc.SendText(string(b))
}

func (s *session) state(sub, state string, err error) {
	m := controlMsg{Op: "state", Sub: sub, State: state}
	if err != nil {
		m.Error = err.Error()
	}
	s.send(m)
}

// playing tells the client a subscription plays, and how. It returns the
// delay it said.
func (s *session) playing(sub *subscription) time.Duration {
	mode, delay := s.playout(sub)
	m := controlMsg{Op: "state", Sub: sub.id, State: "playing", Mode: mode}
	if mode == modeSynced {
		ms := delay.Milliseconds()
		m.DelayMs = &ms
	}
	s.send(m)
	return delay
}

// playout says how a subscription plays now: its mode and delay; synced,
// how late its frames go out, once some did; live, none.
func (s *session) playout(sub *subscription) (string, time.Duration) {
	// a replay is not timed by the delay: it says whether its recorded
	// detections are drawn in
	if sub.replay != nil {
		if sub.synced.Load() {
			return modeSynced, s.delay.current()
		}
		return modeLive, 0
	}
	if s.inStep(sub) {
		// the one delay every synced camera plays at. How late a camera
		// itself is, is its stream's latency (StreamComponent latency_ms),
		// which clients read from the world: not how late its first frames
		// went out, the group of pictures a subscription starts with, which
		// is seconds old and would read as a stall
		return modeSynced, s.delay.current()
	}
	return modeLive, 0
}

func (s *session) handle(data []byte) {
	var m controlMsg
	if err := json.Unmarshal(data, &m); err != nil {
		s.log.Debug("media: bad control message", "error", err)
		return
	}
	switch m.Op {
	case "subscribe":
		var replay *replayCtl
		if m.At != nil {
			replay = newReplayCtl(*m.At, m.Paused, rate(m.Rate), timeline(m.Timeline))
		}
		component, err := ParseComponent(m.Component)
		if err == nil {
			err = s.subscribe(m.Sub, m.Entity, component, m.Mode, m.DrawDetections, replay)
		}
		if err != nil {
			s.state(m.Sub, "error", err)
		}
	case "seek":
		if m.At == nil {
			return
		}
		if err := s.seek(m.Sub, *m.At, m.Paused, rate(m.Rate), timeline(m.Timeline)); err != nil {
			s.log.Debug("media: seek", "error", err)
		}
	case "unsubscribe":
		s.end(m.Sub, "ended", nil)
	case "answer":
		s.answered(m.SDP)
	}
}

// rate is a replay speed, 1 when unset.
func rate(r *float64) float64 {
	if r == nil || *r <= 0 {
		return 1
	}
	return *r
}

func (s *session) subscribe(id, entity string, component pb.EntityComponent, mode string, draw *bool, replay *replayCtl) error {
	if id == "" || entity == "" {
		return errors.New("subscribe needs sub and entity")
	}
	if mode != "" && mode != modeSynced && mode != modeLive && mode != modeAligned {
		return fmt.Errorf("mode %q: want %s, %s or %s", mode, modeSynced, modeLive, modeAligned)
	}
	if replay != nil && s.conn.History == nil {
		return errors.New("this server does not replay recordings")
	}
	declared, err := s.conn.declaredContentType(s.ctx, entity, component)
	if err != nil {
		if replay == nil {
			return err
		}
		// what was recorded may be of an entity gone since: its samples
		// say what they carry
		declared = ""
	}
	if declared != "" && !playable(declared) {
		return fmt.Errorf("cannot play %s", declared)
	}
	codec := outputCodec(component, declared)
	rtpTrack, err := webrtc.NewTrackLocalStaticRTP(trackCodec(codec), id+"/video", id)
	if err != nil {
		return err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("session closed")
	}
	if _, dup := s.subs[id]; dup {
		s.mu.Unlock()
		return fmt.Errorf("subscription %q exists", id)
	}
	if len(s.subs) >= maxSubscriptions {
		s.mu.Unlock()
		return errors.New("too many subscriptions")
	}
	track := &boundTrack{TrackLocalStaticRTP: rtpTrack, bound: make(chan struct{})}
	sender, err := s.pc.AddTrack(track)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("add track: %w", err)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	// what is drawn is apart from how it is timed: unless the client says,
	// synced draws, aligned and live do not
	drawn := mode == "" || mode == modeSynced
	if draw != nil {
		drawn = *draw
	}
	sub := &subscription{id: id, entity: entity, component: component, declared: declared, codec: codec, track: track, sender: sender, cancel: cancel, lastFrame: -1, replay: replay, raw: replay != nil && !drawn}
	sub.aligned = replay == nil && mode != modeLive
	sub.draw = drawn
	sub.local = s.local
	// drawing needs the stream's detections, and pictures this node can
	// decode (a stream it cannot plays without them; one whose entity does
	// not declare what it carries is found out by playing); playing in step
	// needs the stream's latency, which comes the same way
	decodable := (declared == "" || Grabbable(declared) == nil) && canEncode(codec)
	if replay == nil && s.conn.Watch != nil && ((drawn && decodable) || sub.aligned) {
		sub.dets = newDetections(entity, component)
		sub.dets.analyzing = analyzingOf(s.conn, entity, component)
	}
	s.subs[id] = sub
	s.mu.Unlock()

	if sub.dets != nil {
		go followDetections(ctx, sub.dets, s.conn.Watch, s.log)
	}
	go drainRTCP(sender, sub)
	s.state(id, "pending", nil)
	s.negotiate()
	go s.play(ctx, sub)
	return nil
}

// end removes a subscription and its track, and tells the client how it
// ended: "ended" when asked to, "error" when it failed. Either is final.
func (s *session) end(id, state string, err error) {
	s.mu.Lock()
	sub, ok := s.subs[id]
	if ok {
		delete(s.subs, id)
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	sub.cancel()
	if err := s.pc.RemoveTrack(sub.sender); err != nil {
		s.log.Debug("media: remove track", "error", err)
	}
	s.state(id, state, err)
	s.negotiate()
	s.updateSyncedDelay()
}

// negotiate sends an offer for the current tracks, or, while one is out,
// sends another once it is answered.
func (s *session) negotiate() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.negotiating {
		s.again = true
		s.mu.Unlock()
		return
	}
	s.negotiating = true
	s.mu.Unlock()

	offer, err := s.pc.CreateOffer(nil)
	if err == nil {
		err = s.pc.SetLocalDescription(offer)
	}
	if err != nil {
		s.log.Warn("media: renegotiation failed", "error", err)
		s.close()
		return
	}
	s.send(controlMsg{Op: "offer", SDP: s.pc.LocalDescription().SDP})
}

func (s *session) answered(sdp string) {
	if err := s.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sdp}); err != nil {
		s.log.Warn("media: bad answer", "error", err)
		s.close()
		return
	}
	s.mu.Lock()
	s.negotiating = false
	again := s.again
	s.again = false
	s.mu.Unlock()
	if again {
		s.negotiate()
	}
}

// boundTrack is a subscription's track that says when the peer connection
// has bound it, from when on what is written to it is sent. Before, a
// write is dropped without an error.
type boundTrack struct {
	*webrtc.TrackLocalStaticRTP
	once  sync.Once
	bound chan struct{}
	// captureTimeID is the RTP header extension ID of captureTimeURI the
	// receiver agreed to; 0: none
	captureTimeID atomic.Uint32
	// playoutDelayID is that of playoutDelayURI; 0: none
	playoutDelayID atomic.Uint32
}

func (t *boundTrack) Bind(c webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	p, err := t.TrackLocalStaticRTP.Bind(c)
	if err == nil {
		for _, e := range c.HeaderExtensions() {
			switch e.URI {
			case captureTimeURI:
				t.captureTimeID.Store(uint32(e.ID)) //nolint:gosec // an extension ID, 1-255
			case playoutDelayURI:
				t.playoutDelayID.Store(uint32(e.ID)) //nolint:gosec // an extension ID, 1-255
			}
		}
		t.once.Do(func() { close(t.bound) })
	}
	return p, err
}

// captureTimeURI is the RTP header extension that says when a frame was
// captured (libwebrtc's abs-capture-time): its fresh. A player reports it
// with each frame it shows, so a viewer can tell how late after capture it
// shows a camera's frames, the whole way. It changes nothing of how a frame
// is played.
const captureTimeURI = "http://www.webrtc.org/experiments/rtp-hdrext/abs-capture-time"

// playoutDelayURI is libwebrtc's RTP header extension that bounds how long
// a player holds a frame before showing it: 12 bits of minimum and 12 of
// maximum, in 10 ms. A frame the server held until it is due (synced, in
// step) is sent with both 0: the player shows it as soon as it is decoded,
// without a jitter buffer or render delay of its own on top of the
// server's. A frame played as it arrives is sent without it.
const playoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// sendable waits until frames written to sub reach the client: its track is
// bound and the connection is up. False: ctx ended first.
func (s *session) sendable(ctx context.Context, sub *subscription) bool {
	select {
	case <-sub.track.bound:
	case <-ctx.Done():
		return false
	}
	for s.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
	return true
}

// keyRequestInterval is how often a receiver's keyframe requests are
// heeded: a keyframe costs several pictures' worth of bits.
const keyRequestInterval = time.Second

// drainRTCP reads what the receiver of a subscription's track says. The
// interceptors act on NACKs and receiver reports; keyframe requests (PLI,
// FIR) and the receiver's bitrate estimate (REMB) reach what encodes for
// the subscription (sub.wantKey, sub.remb). Video passed on as it came
// cannot honour a keyframe request: its keyframes are its producer's, and
// the producer is shared by every reader of the stream, on this node and
// others; the receiver recovers at the stream's next keyframe.
func drainRTCP(sender *webrtc.RTPSender, sub *subscription) {
	var last time.Time
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		last = sub.heedRTCP(pkts, last, time.Now())
	}
}

// heedRTCP takes what a subscription's receiver says at now: a keyframe
// request unless one was heeded since lastKey, its bitrate estimate unless
// it runs on this host. It returns when a keyframe request was heeded
// last.
func (sub *subscription) heedRTCP(pkts []rtcp.Packet, lastKey, now time.Time) time.Time {
	for _, p := range pkts {
		switch p := p.(type) {
		case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
			if now.Sub(lastKey) >= keyRequestInterval {
				lastKey = now
				sub.wantKey.Store(true)
			}
		case *rtcp.ReceiverEstimatedMaximumBitrate:
			// a receiver on this host is not short of bandwidth: its
			// estimate only follows what it was sent, and capping to it
			// would hold the picture down to where it started
			if !sub.local {
				sub.remb.Store(int64(p.Bitrate))
			}
		}
	}
	return lastKey
}

// play reads the subscription's component and sends its frames until the
// subscription ends. A read only fails for good reasons (denied, the
// producer cannot produce, a format we cannot play), so a failure ends the
// subscription.
func (s *session) play(ctx context.Context, sub *subscription) {
	var err error
	if sub.replay != nil {
		err = s.replayLoop(ctx, sub)
	} else {
		err = s.readOnce(ctx, sub)
	}
	if ctx.Err() != nil {
		return
	}
	s.log.Debug("media: subscription ended", "entity", sub.entity, "component", sub.component, "error", err)
	s.end(sub.id, "error", err)
}

// errModeChanged: the subscription goes from live to synced or back, and
// plays on the other way.
var errModeChanged = errors.New("mode changed")

func (s *session) readOnce(ctx context.Context, sub *subscription) error {
	enc, err := newRTPEncoder(sub.codec)
	if err != nil {
		return err
	}
	// the read starts with the frames kept since the last keyframe, sent at
	// once: only once they reach the client, or the picture waits for the
	// next keyframe
	if !s.sendable(ctx, sub) {
		return ctx.Err()
	}
	for {
		var err error
		if s.updateSync(sub); sub.synced.Load() {
			err = s.playAnnotated(ctx, sub, enc)
			if connect.CodeOf(err) == connect.CodeFailedPrecondition {
				// not decodable here: its frames as they are, nothing drawn
				s.log.Debug("media: cannot draw detections in, playing the frames as they are", "entity", sub.entity, "component", sub.component, "error", err)
				sub.undecoded.Store(true)
				continue
			}
		} else {
			err = s.playRaw(ctx, sub, enc)
		}
		if !errors.Is(err, errModeChanged) {
			return err
		}
	}
}

// playRaw plays the component's samples as they are, each as soon as it
// arrives, until it ends or the subscription turns synced.
func (s *session) playRaw(ctx context.Context, sub *subscription, enc rtpEncoder) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tclock := &trackClock{}
	next, done, err := s.rawUnits(ctx, sub)
	if err != nil {
		return err
	}
	defer done()
	playing, sawKey := false, false
	var said time.Duration // the delay the client was told
	for {
		us, missed, err := next()
		if err != nil {
			return err
		}
		if missed {
			sawKey = false // the engine skipped ahead; wait for the keyframe it skipped to
		}
		for _, u := range us {
			if !sawKey {
				if !u.key {
					continue
				}
				sawKey = true
			}
			t := u.fresh
			if t.IsZero() {
				t = time.Now()
			}
			if s.updateSync(sub) && sub.synced.Load() {
				return errModeChanged
			}
			ts := tclock.at(sub, t)
			paced := s.inStep(sub) && !u.fresh.IsZero()
			if paced {
				// in step with every other synced subscription:
				// held until its time, on the session clock
				if !s.holdUntil(ctx, sub, t) {
					return ctx.Err()
				}
				ts = s.rtpTime(t)
			}
			if err := s.writeFrameAt(sub, enc, u.nalus, ts, u.fresh, paced); err != nil {
				return err
			}
			if _, delay := s.playout(sub); !playing || (delay-said).Abs() >= delayReport {
				playing = true
				said = s.playing(sub)
			}
		}
	}
}

// playAnnotated plays the component's pictures with their detections drawn
// in (see annotate.go), each one once its detections are there, until it
// ends or its stream is no longer analyzed.
func (s *session) playAnnotated(ctx context.Context, sub *subscription, enc rtpEncoder) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// encoded once for every subscription of the stream timed alike, in
	// step or live (shared.go): in step, each picture held until it is due,
	// its detections in by then; live, at once, with the detections known
	// now (those of the analyzed frame nearest to it so far)
	inStep := s.inStep(sub)
	key := encodeKey{entity: sub.entity, component: sub.component, kind: encodeAnnotated, inStep: inStep, codec: sub.codec}
	feed, err := s.srv.joinEncoder(ctx, key,
		func(ctx context.Context) error { return authorizeRead(ctx, s.conn, sub.entity, sub.component, true) },
		s.srv.annotatedEncoder(s.conn, sub.entity, sub.component, sub.declared, inStep, sub.codec))
	if err != nil {
		return err
	}
	defer feed.close()
	tclock := &trackClock{}
	playing := false
	var said time.Duration // the delay the client was told
	for {
		u, err := feed.nextFor(ctx, sub)
		if err != nil {
			return err
		}
		if s.updateSync(sub); !sub.synced.Load() || s.inStep(sub) != inStep {
			return errModeChanged
		}
		if sub.dets != nil && !u.fresh.IsZero() {
			sub.dets.frame(u.fresh) // the stream's frame rate, for its delay
		}
		ts := tclock.at(sub, u.fresh)
		if inStep {
			ts = s.rtpTime(u.fresh)
		}
		if err := s.writeFrameAt(sub, enc, u.nalus, ts, u.fresh, inStep); err != nil {
			return err
		}
		if _, delay := s.playout(sub); !playing || (delay-said).Abs() >= delayReport {
			playing = true
			said = s.playing(sub)
		}
	}
}

// waitDetections holds a frame of that time (its fresh) until it is due:
// the synced playout delay after it, the one every synced subscription of
// the session plays at, so that its cameras show the same instant. What
// to draw on it is known by then: its own detections, or for a frame the
// detectors pass over, those of the analyzed frame nearest to it.
// settled is when what to draw was known; zero when it was not before the
// frame was due. False: ctx ended first.
func waitDetections(ctx context.Context, dets *detections, delay *playout, accepted time.Time) (settled time.Time, ok bool) {
	timer := time.NewTimer(time.Until(accepted.Add(delay.current())))
	defer timer.Stop()
	due := false
wait:
	for {
		more := dets.settled(accepted)
		if more == nil {
			settled = time.Now()
			break
		}
		select {
		case <-ctx.Done():
			return time.Time{}, false
		case <-timer.C:
			due = true
			break wait
		case <-more:
		}
	}
	// its detections are in before it is due: not shown sooner than the
	// other synced cameras show theirs
	if !due {
		select {
		case <-ctx.Done():
			return time.Time{}, false
		case <-timer.C:
		}
	}
	return settled, true
}

// rawUnits are the access units playRaw sends of a subscription: a video
// frame as it came, read by the subscription itself; images encoded by the
// shared encoder of the component (shared.go). missed: the engine skipped
// frames before these. done releases them.
func (s *session) rawUnits(ctx context.Context, sub *subscription) (next func() (units []encodedUnit, missed bool, err error), done func(), err error) {
	// images, and video that is JPEG (MJPEG), are encoded once for every
	// subscription, from the pictures the stream's shared decoder hands out
	if k, _ := grabKindOf(sub.declared); sub.component != pb.EntityComponent_EntityComponentVideoFrame || k == "jpeg" {
		key := encodeKey{entity: sub.entity, component: sub.component, kind: encodeTranscoded, codec: sub.codec}
		feed, err := s.srv.joinEncoder(ctx, key,
			func(ctx context.Context) error { return authorizeRead(ctx, s.conn, sub.entity, sub.component, false) },
			s.srv.transcodedEncoder(s.conn, sub.entity, sub.component, sub.declared, sub.codec))
		if err != nil {
			return nil, nil, err
		}
		return func() ([]encodedUnit, bool, error) {
			u, err := feed.nextFor(ctx, sub)
			if err != nil {
				return nil, false, err
			}
			return []encodedUnit{u}, false, nil
		}, feed.close, nil
	}
	read, err := s.conn.Read(ctx, readScope(sub.entity, sub.component, subscriptionQueue))
	if err != nil {
		return nil, nil, err
	}
	rd := samples(read, sub.component, sub.declared)
	conv := newConverter(sub.codec)
	return func() ([]encodedUnit, bool, error) {
		fs, resp, err := rd()
		if err != nil {
			return nil, false, err
		}
		// a keyframe request: video passed on as it came keeps its
		// producer's keyframes (drainRTCP); a JPEG video frame is encoded
		// here, and its next one is one
		if sub.wantKey.Swap(false) {
			conv.forceKeyframe()
		}
		conv.jpeg.target = sub.remb.Load()
		units := make([]encodedUnit, 0, len(fs))
		for _, f := range fs {
			nalus, key, err := conv.convert(f)
			if err != nil {
				return nil, false, err
			}
			if nalus == nil {
				continue
			}
			u := encodedUnit{nalus: nalus, key: key}
			if f.ref.GetFrom() != nil {
				u.fresh = f.time()
			}
			units = append(units, u)
		}
		return units, resp.GetMissed() > 0, nil
	}, conv.close, nil
}

// picturesOf are the decoded pictures of a component, read as conn: from
// the shared decoder when the Conn has one (Conn.Pictures), else decoded
// here. done releases them.
func picturesOf(ctx context.Context, conn *Conn, entity string, component pb.EntityComponent, declared string) (next func() (*Picture, error), done func(), err error) {
	if conn.Pictures != nil {
		next, err := conn.Pictures(ctx, entity, component)
		return next, func() {}, err
	}
	read, err := conn.Read(ctx, readScope(entity, component, subscriptionQueue))
	if err != nil {
		return nil, nil, err
	}
	rd := samples(read, component, declared)
	dec := &frameDecoder{}
	var queue []*Picture
	return func() (*Picture, error) {
		for len(queue) == 0 {
			fs, resp, err := rd()
			if err != nil {
				return nil, err
			}
			if resp.GetMissed() > 0 {
				dec.skipped()
			}
			for _, f := range fs {
				p, err := dec.decode(f)
				if err != nil {
					return nil, err
				}
				if p != nil {
					queue = append(queue, p)
				}
			}
		}
		p := queue[0]
		queue = queue[1:]
		return p, nil
	}, dec.close, nil
}

// converter turns the samples of one component into the units of its
// track: H264 video as it is, images encoded as the track's codec.
type converter struct {
	params annexb.Params
	jpeg   jpegEncoder
}

func newConverter(codec string) *converter {
	c := &converter{}
	c.jpeg.codec = codec
	return c
}

// forceKeyframe makes the next image it encodes a keyframe. Video it passes
// on as it is keeps its own keyframes.
func (c *converter) forceKeyframe() { c.jpeg.forceKeyframe() }

func (c *converter) close() { c.jpeg.close() }

func (c *converter) convert(f *sample) (nalus [][]byte, keyframe bool, err error) {
	ct := f.contentType
	switch {
	case strings.HasPrefix(ct, contentTypeH264):
		if c.jpeg.codecName() != "h264" {
			return nil, false, fmt.Errorf("cannot play %s as %s", ct, c.jpeg.codecName())
		}
		nalus, keyframe, _ = c.params.Prepare(annexb.Split(f.body))
		return nalus, keyframe, nil
	case strings.HasPrefix(ct, contentTypeJPEG):
		var fresh time.Time
		if f.ref.GetFrom() != nil {
			fresh = f.time()
		}
		return c.jpeg.encode(f.body, fresh)
	case ct == "":
		return nil, false, errors.New("neither the sample nor its entity says what it carries")
	}
	return nil, false, fmt.Errorf("cannot play %s", ct)
}

// trackClock is the RTP clock of one live track: it starts where the
// track's last frame was (or anywhere) and follows the frames' fresh from
// there, never going back, so one stream's clock skew touches no other.
type trackClock struct {
	set    bool
	origin time.Time
	base   uint32
}

func (c *trackClock) at(sub *subscription, t time.Time) uint32 {
	if !c.set {
		c.set, c.origin = true, t
		if sub.sentTS {
			c.base = sub.lastTS + h264Clock/30 // continues the track after a mode change
		} else {
			var seed [4]byte
			_, _ = rand.Read(seed[:])
			c.base = binary.BigEndian.Uint32(seed[:])
		}
	}
	ts := c.base + uint32(int64(t.Sub(c.origin))*h264Clock/int64(time.Second)) //nolint:gosec // wraps as RTP time does
	if sub.sentTS && int32(ts-sub.lastTS) < 0 {                                //nolint:gosec // RTP time difference
		ts = sub.lastTS // a frame older than the last one: no going back
	}
	return ts
}

// rtpTime is the RTP time of a synced frame of time t, on the session clock.
func (s *session) rtpTime(t time.Time) uint32 {
	return s.rtpBase + uint32(int64(t.Sub(s.epoch))*h264Clock/int64(time.Second)) //nolint:gosec // wraps as RTP time does
}

// writeFrameAt sends an access unit with RTP time ts.
// writeFrameAt sends a frame of RTP time ts, captured at captured (zero:
// not known). paced: the server held it until it is due, so the player is
// asked to show it as soon as it is decoded (see playoutDelayURI).
func (s *session) writeFrameAt(sub *subscription, enc rtpEncoder, nalus [][]byte, ts uint32, captured time.Time, paced bool) error {
	if !captured.IsZero() {
		_, span := tracing.FrameSpan(context.Background(), sub.entity, captured, "media.send", trace.WithAttributes(
			attribute.String("hydris.media.subscription", sub.id), attribute.String("hydris.media.codec", sub.codec),
			attribute.Bool("hydris.media.synced", sub.synced.Load())))
		defer span.End()
	}
	pkts, err := enc.Encode(nalus)
	if err != nil {
		return nil // a broken frame: skip it
	}
	sub.lastTS, sub.sentTS = ts, true
	if id := sub.track.captureTimeID.Load(); id != 0 && !captured.IsZero() && len(pkts) > 0 {
		// when it was captured, on its first packet: a player reports how
		// long after that it showed it
		b, err := rtp.NewAbsCaptureTimeExtension(captured).Marshal()
		if err == nil {
			err = pkts[0].SetExtension(uint8(id), b) //nolint:gosec // an extension ID, 1-255
		}
		if err != nil {
			return err
		}
	}
	if id := sub.track.playoutDelayID.Load(); id != 0 && paced && len(pkts) > 0 {
		// min and max 0: the server already played it out
		if err := pkts[0].SetExtension(uint8(id), []byte{0, 0, 0}); err != nil { //nolint:gosec // an extension ID, 1-255
			return err
		}
	}
	for _, p := range pkts {
		p.Timestamp = ts
		if err := sub.track.WriteRTP(p); err != nil {
			if errors.Is(err, io.ErrClosedPipe) {
				return nil // not bound (yet): the frame is lost, the next keyframe fixes it
			}
			return err
		}
	}
	return nil
}

// inStep tells whether sub's plain frames play in step with the session's
// synced subscriptions: it asked synced, and its frames can be decoded here
// (else the client draws detections onto them as they come, and it plays
// live).
func (s *session) inStep(sub *subscription) bool {
	return sub.aligned && !sub.undecoded.Load()
}

// updateSyncedDelay sets the server's playout delay again (see playout),
// now that what this session needs may have changed.
func (s *session) updateSyncedDelay() { s.delay.update() }

// need is how late after its fresh this session's synced subscriptions need
// a frame shown, the largest of them: one with detections needs its
// detections' latency, one without its stream's, how late its frames reach
// the engine (StreamComponent latency_ms). Not how late they reach the
// session: the session holds frames back itself, and that would push the
// delay up to its cap. Live ones play as frames arrive and need nothing.
func (s *session) need() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	var need time.Duration
	for _, sub := range s.subs {
		switch {
		case !s.inStep(sub): // live: as frames arrive, drawn in or not
		case sub.synced.Load():
			// with its margin (detections.active)
			need = max(need, time.Duration(sub.detLatency.Load()))
		default:
			// how late frames reach the engine, and the way here
			need = max(need, time.Duration(sub.streamLat.Load())+playoutMargin)
		}
	}
	return need
}

// holdUntil waits until a frame of time fresh is due: at fresh plus the
// server's playout delay. A frame already past that goes at once. False:
// ctx ended first.
func (s *session) holdUntil(ctx context.Context, sub *subscription, fresh time.Time) bool {
	if wait := time.Until(fresh.Add(s.delay.current())); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return true
}

// followDetections keeps a view of a stream's detections current until ctx
// ends.
func followDetections(ctx context.Context, dets *detections, w Watcher, log *slog.Logger) {
	for ctx.Err() == nil {
		err := dets.watch(ctx, w)
		if ctx.Err() != nil {
			return
		}
		log.Debug("media: detection watch ended", "entity", dets.camera, "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// updateSync decides whether sub plays synced now, from its detections.
// It reports whether that changed.
func (s *session) updateSync(sub *subscription) bool {
	if sub.dets == nil {
		return false
	}
	ok, latency := sub.dets.active()
	ok = ok && !sub.undecoded.Load() && sub.draw
	prevLatency := time.Duration(sub.detLatency.Swap(int64(latency)))
	stream := sub.dets.streamLatency()
	prevStream := time.Duration(sub.streamLat.Swap(int64(stream)))
	changed := sub.synced.Swap(ok) != ok
	if changed || prevLatency != latency || prevStream != stream {
		s.updateSyncedDelay()
	}
	if changed {
		sub.lastFrame = -1
	}
	return changed
}
