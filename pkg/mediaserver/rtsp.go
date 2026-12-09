package mediaserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmjpeg"
	"github.com/pion/rtp"
	"github.com/projectqai/hydris/pkg/media/annexb"
	pb "github.com/projectqai/proto/go"
)

// RTSPServer serves components of entities over RTSP, for players and for
// other nodes: rtsp://host:port/media/rtsp/{entityId}?component={component},
// the component video_frame (the default) or image (see ParseComponent).
// H264 video is served as H264 and JPEG images as RTP/JPEG, as they are.
// It is one more reader of the component.
type RTSPServer struct {
	conn        *Conn
	server      *gortsplib.Server
	checkAccess func(remoteAddr string) bool

	mu      sync.Mutex
	streams map[string]*rtspStream
	// session → the stream it holds. The stream, not its key: a stream that
	// ended is replaced under the same key, and closing a session of the
	// old one must not release the new one.
	sessions map[*gortsplib.ServerSession]*rtspStream
}

type rtspStream struct {
	key      string
	stream   *gortsplib.ServerStream
	cancel   context.CancelFunc
	refCount int
}

// describeTimeout is how long DESCRIBE waits for the first frame: an H264
// description carries the parameter sets of a keyframe.
const describeTimeout = 10 * time.Second

// NewRTSPServer creates an RTSP server reaching the engine through conn.
// checkAccess is called per connection with the client's remote address.
func NewRTSPServer(conn *Conn, checkAccess func(remoteAddr string) bool) *RTSPServer {
	return &RTSPServer{
		conn:        conn,
		checkAccess: checkAccess,
		streams:     make(map[string]*rtspStream),
		sessions:    make(map[*gortsplib.ServerSession]*rtspStream),
	}
}

// Start starts the RTSP server on ln. UDP RTP/RTCP need consecutive
// even/odd ports: the nearest even port at or above the TCP port.
func (rs *RTSPServer) Start(ln net.Listener) error {
	addr := ln.Addr().(*net.TCPAddr)
	rtpPort := addr.Port
	if rtpPort%2 != 0 {
		rtpPort++
	}
	newServer := func(rtpAddr, rtcpAddr string) *gortsplib.Server {
		return &gortsplib.Server{
			Handler:        rs,
			RTSPAddress:    addr.String(),
			UDPRTPAddress:  rtpAddr,
			UDPRTCPAddress: rtcpAddr,
			Listen: func(_, _ string) (net.Listener, error) {
				return ln, nil
			},
		}
	}
	rs.server = newServer(fmt.Sprintf(":%d", rtpPort), fmt.Sprintf(":%d", rtpPort+1))
	err := rs.server.Start()
	if err == nil {
		return nil
	}
	// UDP is optional: the ports may be taken, and Wine fails all UDP binds.
	// gortsplib binds UDP before calling Listen, so ln is unused and a fresh
	// server can serve TCP-interleaved only.
	slog.Warn("rtsp: UDP RTP/RTCP unavailable; serving TCP-interleaved only", "error", err)
	rs.server = newServer("", "")
	return rs.server.Start()
}

// Close shuts down the RTSP server.
func (rs *RTSPServer) Close() {
	if rs.server != nil {
		rs.server.Close()
	}
	rs.mu.Lock()
	for _, st := range rs.streams {
		st.cancel()
	}
	rs.mu.Unlock()
}

// parsePath extracts the entity and component from paths like
// media/rtsp/{entityId} and media/rtsp/{entityId}/trackID=0, with
// ?component={component}.
func parsePath(path, query string) (entityID string, component pb.EntityComponent, err error) {
	path = strings.TrimPrefix(path, "/")
	const prefix = "media/rtsp/"
	if !strings.HasPrefix(path, prefix) {
		return "", 0, fmt.Errorf("invalid RTSP path: %s", path)
	}
	entityID = strings.TrimPrefix(path, prefix)
	if i := strings.Index(entityID, "/trackID="); i >= 0 {
		entityID = entityID[:i]
	}
	if entityID == "" {
		return "", 0, fmt.Errorf("missing entity ID in path: %s", path)
	}
	q, _ := url.ParseQuery(query)
	if component, err = ParseComponent(q.Get("component")); err != nil {
		return "", 0, err
	}
	return entityID, component, nil
}

func (rs *RTSPServer) getOrCreate(entityID string, component pb.EntityComponent) (*rtspStream, error) {
	key := fmt.Sprintf("%s\x00%d", entityID, component)
	rs.mu.Lock()
	if st, ok := rs.streams[key]; ok {
		rs.mu.Unlock()
		return st, nil
	}
	rs.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	declared, err := rs.conn.declaredContentType(ctx, entityID, component)
	if err != nil {
		cancel()
		return nil, err
	}
	read, err := rs.conn.Read(ctx, readScope(entityID, component, subscriptionQueue))
	if err != nil {
		cancel()
		return nil, err
	}
	next := samples(read, component, declared)

	// the first sample decodable on its own says what the stream carries,
	// and an H264 one brings the parameter sets for the description
	first, err := firstFrame(ctx, next)
	if err != nil {
		cancel()
		return nil, err
	}
	ct := first.contentType
	var forma format.Format
	var packetize func(body []byte) ([]*rtp.Packet, error)
	switch {
	case strings.HasPrefix(ct, contentTypeH264):
		var params annexb.Params
		params.Prepare(annexb.Split(first.body))
		h := &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: params.SPS, PPS: params.PPS}
		enc, err := h.CreateEncoder()
		if err != nil {
			cancel()
			return nil, err
		}
		forma, packetize = h, func(body []byte) ([]*rtp.Packet, error) { return enc.Encode(annexb.Split(body)) }
	case strings.HasPrefix(ct, contentTypeJPEG):
		m := &format.MJPEG{}
		enc, err := m.CreateEncoder()
		if err != nil {
			cancel()
			return nil, err
		}
		forma, packetize = m, func(body []byte) ([]*rtp.Packet, error) { return encodeJPEG(enc, body) }
	default:
		cancel()
		return nil, fmt.Errorf("cannot serve %q over RTSP", ct)
	}
	medi := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{forma}}
	ss := &gortsplib.ServerStream{Server: rs.server, Desc: &description.Session{Medias: []*description.Media{medi}}}
	if err := ss.Initialize(); err != nil {
		cancel()
		return nil, fmt.Errorf("init server stream: %w", err)
	}
	st := &rtspStream{key: key, stream: ss, cancel: cancel}

	rs.mu.Lock()
	if existing, ok := rs.streams[key]; ok {
		rs.mu.Unlock()
		cancel()
		ss.Close()
		return existing, nil
	}
	rs.streams[key] = st
	rs.mu.Unlock()

	// a client that described but never set up does not keep it open
	time.AfterFunc(describeTimeout, func() {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		if rs.streams[key] == st && st.refCount == 0 {
			st.cancel()
			delete(rs.streams, key)
		}
	})

	go func() {
		defer func() {
			rs.mu.Lock()
			if rs.streams[key] == st {
				delete(rs.streams, key)
			}
			rs.mu.Unlock()
			ss.Close()
		}()
		err := relayFrames(ctx, next, first, func(f *sample) error {
			pkts, err := packetize(f.body)
			if err != nil {
				return nil // a broken frame: skip it
			}
			return writeRTP(ss, medi, pkts, f)
		})
		if ctx.Err() == nil {
			slog.Warn("rtsp: stream ended", "entity", entityID, "component", component, "error", err)
		}
	}()
	return st, nil
}

// writeRTP sends a sample's packets, timed by its fresh on a 90 kHz clock
// (the clock of both H264 and JPEG over RTP).
func writeRTP(ss *gortsplib.ServerStream, medi *description.Media, pkts []*rtp.Packet, f *sample) error {
	captured := time.Now()
	if f.ref.GetFrom() != nil {
		captured = f.time()
	}
	ts := uint32(captured.UnixNano() / 1000 * h264Clock / 1000000)
	for _, p := range pkts {
		p.Timestamp = ts
		if err := ss.WritePacketRTPWithNTP(medi, p, captured); err != nil {
			return err
		}
	}
	return nil
}

// encodeJPEG packetises a JPEG; RTP/JPEG takes only baseline 4:2:0, so
// anything else is re-encoded first.
func encodeJPEG(enc *rtpmjpeg.Encoder, img []byte) ([]*rtp.Packet, error) {
	pkts, err := enc.Encode(img)
	if err == nil {
		return pkts, nil
	}
	m, err := jpeg.Decode(bytes.NewReader(img))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, m, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return enc.Encode(buf.Bytes())
}

// firstFrame waits for the first frame a player can start with: an H264
// keyframe, or any image.
func firstFrame(ctx context.Context, next func() ([]*sample, *pb.StreamReadResponse, error)) (*sample, error) {
	found := make(chan *sample, 1)
	failed := make(chan error, 1)
	go func() {
		for {
			fs, _, err := next()
			if err != nil {
				failed <- err
				return
			}
			for _, f := range fs {
				if startsStream(f) {
					found <- f
					return
				}
			}
		}
	}()
	select {
	case f := <-found:
		return f, nil
	case err := <-failed:
		return nil, err
	case <-time.After(describeTimeout):
		return nil, errors.New("no frame to start with")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// startsStream reports whether a player can start at a frame.
func startsStream(f *sample) bool {
	if strings.HasPrefix(f.contentType, contentTypeH264) {
		return f.keyframe
	}
	return true
}

// relayFrames sends the first frame and every one after it, skipping to the
// next frame a player can start at after the engine dropped frames.
func relayFrames(ctx context.Context, next func() ([]*sample, *pb.StreamReadResponse, error), first *sample, send func(*sample) error) error {
	if err := send(first); err != nil {
		return err
	}
	synced := true
	for ctx.Err() == nil {
		fs, resp, err := next()
		if err != nil {
			return err
		}
		if resp.GetMissed() > 0 {
			synced = false
		}
		for _, f := range fs {
			if !synced {
				if !startsStream(f) {
					continue
				}
				synced = true
			}
			if err := send(f); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// OnConnOpen rejects connections the access policy denies.
func (rs *RTSPServer) OnConnOpen(ctx *gortsplib.ServerHandlerOnConnOpenCtx) {
	if rs.checkAccess == nil {
		return
	}
	addr := ctx.Conn.NetConn().RemoteAddr().String()
	if !rs.checkAccess(addr) {
		slog.Debug("rtsp: rejecting connection denied by policy", "addr", addr)
		ctx.Conn.Close()
	}
}

// OnDescribe handles DESCRIBE requests.
func (rs *RTSPServer) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	entityID, component, err := parsePath(ctx.Path, ctx.Query)
	if err != nil {
		return &base.Response{StatusCode: base.StatusBadRequest}, nil, nil
	}
	st, err := rs.getOrCreate(entityID, component)
	if err != nil {
		slog.Debug("rtsp: describe failed", "entity", entityID, "component", component, "error", err)
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, st.stream, nil
}

// OnSetup handles SETUP requests.
func (rs *RTSPServer) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	entityID, component, err := parsePath(ctx.Path, ctx.Query)
	if err != nil {
		return &base.Response{StatusCode: base.StatusBadRequest}, nil, nil
	}
	st, err := rs.hold(ctx.Session, entityID, component)
	if err != nil {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, st.stream, nil
}

// hold makes session a holder of the stream of (entityID, component). A
// stream that ended between getOrCreate and here is not held: the next
// one is made instead.
func (rs *RTSPServer) hold(session *gortsplib.ServerSession, entityID string, component pb.EntityComponent) (*rtspStream, error) {
	for range 2 {
		st, err := rs.getOrCreate(entityID, component)
		if err != nil {
			return nil, err
		}
		rs.mu.Lock()
		if held, ok := rs.sessions[session]; ok {
			rs.mu.Unlock()
			return held, nil
		}
		if rs.streams[st.key] == st {
			rs.sessions[session] = st
			st.refCount++
			rs.mu.Unlock()
			return st, nil
		}
		rs.mu.Unlock()
	}
	return nil, errors.New("stream ended while setting up")
}

// OnPlay handles PLAY requests.
func (rs *RTSPServer) OnPlay(_ *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// OnSessionClose stops reading a component after its last session.
func (rs *RTSPServer) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	rs.release(ctx.Session)
}

// release ends session's hold on its stream, and stops the stream after
// its last holder.
func (rs *RTSPServer) release(session *gortsplib.ServerSession) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	st, ok := rs.sessions[session]
	if !ok {
		return
	}
	delete(rs.sessions, session)
	if st.refCount--; st.refCount <= 0 {
		st.cancel()
		if rs.streams[st.key] == st {
			delete(rs.streams, st.key)
		}
	}
}

var _ gortsplib.ServerHandlerOnConnOpen = (*RTSPServer)(nil)
var _ gortsplib.ServerHandlerOnDescribe = (*RTSPServer)(nil)
var _ gortsplib.ServerHandlerOnSetup = (*RTSPServer)(nil)
var _ gortsplib.ServerHandlerOnPlay = (*RTSPServer)(nil)
var _ gortsplib.ServerHandlerOnSessionClose = (*RTSPServer)(nil)
