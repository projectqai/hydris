// Sources pull camera streams from where they come from: a camera stream (CameraComponent.streams[i]) declares where
// its media comes from. Sources deliver frames untouched: H264 access units, or JPEG images.

package camera

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aep/gaal"
	"github.com/aep/gaal/rtsp"
	"github.com/bluenviron/gohlslib/v2"
	"github.com/bluenviron/gohlslib/v2/pkg/codecs"
	"github.com/projectqai/hydris/pkg/media/annexb"
	"github.com/projectqai/hydris/pkg/onvif"
	pb "github.com/projectqai/proto/go"
)

// ContentTypeH264 and ContentTypeJPEG are what sources produce.
const (
	ContentTypeH264 = "video/H264"
	ContentTypeH265 = "video/H265"
	ContentTypeJPEG = "image/jpeg"

	h264Clock = 90000

	// imagePollInterval is how often a snapshot-only camera is fetched.
	imagePollInterval = time.Second
)

// ErrUnsupported is a camera stream no source can pull.
var ErrUnsupported = errors.New("unsupported camera stream")

// Frame is one frame as a camera source delivers it, untouched: an H264
// access unit in Annex B, or a JPEG image.
type Frame struct {
	ContentType string
	Body        []byte
	// Keyframe: decoding can start here. Every image is one.
	Keyframe bool
	// Config is the H264 SPS and PPS, on keyframes.
	Config []byte
	// Width and Height are the display size the SPS in effect says, on
	// keyframes; 0 when it is not known (no SPS that parses, or an image).
	Width, Height int
	// Captured is when the frame was captured, on our clock.
	Captured time.Time
}

// A Source pulls the frames of one camera stream until it fails or ctx is
// done.
type Source interface {
	Run(ctx context.Context, emit func(Frame)) error
}

// source is what each kind of source implements: H264 sources emit NAL
// units, image sources emit images.
type source interface {
	run(ctx context.Context, out *emitter) error
}

type sourceFunc struct{ source }

func (s sourceFunc) Run(ctx context.Context, emit func(Frame)) error {
	return s.run(ctx, &emitter{emit: emit})
}

// emitter turns what sources deliver into frames.
type emitter struct {
	emit    func(Frame)
	params  annexb.Params
	started bool
}

// h264 emits an access unit. Nothing is emitted before the first keyframe:
// it would not decode.
func (e *emitter) h264(nalus [][]byte, captured time.Time) {
	nalus, key, config := e.params.Prepare(nalus)
	if !e.started && !key {
		return
	}
	e.started = true
	f := Frame{ContentType: ContentTypeH264, Body: annexb.Join(nalus), Keyframe: key, Config: config, Captured: captured}
	if key {
		f.Width, f.Height = e.params.Width, e.params.Height
	}
	e.emit(f)
}

// image emits a JPEG.
func (e *emitter) image(img []byte, captured time.Time) {
	e.emit(Frame{ContentType: ContentTypeJPEG, Body: img, Keyframe: true, Captured: captured})
}

// ContentTypeOf is what a camera stream's frames will most likely be,
// before its source was reached: an RTSP camera can turn out to send JPEG.
// "" for a stream that cannot be pulled.
func ContentTypeOf(s *pb.MediaStream) string {
	// declared, so that a viewer is told it cannot be played instead of
	// waiting for frames that never come
	if isH265(s.Codec) {
		return ContentTypeH265
	}
	if _, err := NewSource(s, ""); err != nil {
		return ""
	}
	switch strings.ToUpper(s.Codec) {
	case "MJPEG", "JPEG":
		return ContentTypeJPEG
	case "H264":
		return ContentTypeH264
	}
	switch s.Protocol {
	case pb.MediaStreamProtocol_MediaStreamProtocolMjpeg, pb.MediaStreamProtocol_MediaStreamProtocolImage:
		return ContentTypeJPEG
	case pb.MediaStreamProtocol_MediaStreamProtocolRtsp, pb.MediaStreamProtocol_MediaStreamProtocolHls:
		return ContentTypeH264
	}
	if strings.EqualFold(s.Codec, "H264") {
		return ContentTypeH264
	}
	if u, err := url.Parse(s.Url); err == nil && (u.Scheme == "rtsp" || u.Scheme == "rtsps" || strings.HasSuffix(u.Path, ".m3u8")) {
		return ContentTypeH264
	}
	return ContentTypeJPEG
}

// NewSource picks how to pull one camera stream. baseURL resolves relative
// URLs. Everything here is pure Go and nothing is transcoded: RTSP (H264 or
// MJPEG), HLS (H264), HTTP MJPEG, HTTP snapshots polled, and bare H264 over
// HTTP.
func NewSource(s *pb.MediaStream, baseURL string) (Source, error) {
	src, err := newSource(s, baseURL)
	if err != nil || src == nil {
		return src, err
	}
	if l := s.GetLatencyMs(); l != 0 {
		src = shifted{src, time.Duration(l) * time.Millisecond}
	}
	if secrets := urlSecrets(s.Url); len(secrets) > 0 {
		src = scrubbed{src, secrets}
	}
	return src, nil
}

// shifted takes the stream's latency (MediaStream.latency_ms) off the time
// of every frame of a source.
type shifted struct {
	Source
	latency time.Duration
}

func (s shifted) Run(ctx context.Context, emit func(Frame)) error {
	return s.Source.Run(ctx, func(f Frame) {
		f.Captured = f.Captured.Add(-s.latency)
		emit(f)
	})
}

// scrubbed keeps the secrets of a source's URL out of its errors, which are
// logged: what a library put into one may be the whole URL.
type scrubbed struct {
	Source
	secrets []string
}

func (s scrubbed) Run(ctx context.Context, emit func(Frame)) error {
	err := s.Source.Run(ctx, emit)
	if err == nil {
		return nil
	}
	return scrubbedError{err, s.secrets}
}

type scrubbedError struct {
	err     error
	secrets []string
}

func (e scrubbedError) Error() string {
	msg := e.err.Error()
	for _, sec := range e.secrets {
		msg = strings.ReplaceAll(msg, sec, "xxxxx")
	}
	return msg
}

func (e scrubbedError) Unwrap() error { return e.err }

// urlSecrets are the secrets in a URL, raw and escaped: its password and
// the values of query parameters that look like one (see RedactURL).
func urlSecrets(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	var out []string
	add := func(v string) {
		if len(v) >= 3 {
			out = append(out, v)
			if esc := url.QueryEscape(v); esc != v {
				out = append(out, esc)
			}
		}
	}
	if u.User != nil {
		if p, ok := u.User.Password(); ok {
			add(p)
		}
	}
	for k, vs := range u.Query() {
		if sensitiveParam(k) {
			for _, v := range vs {
				add(v)
			}
		}
	}
	return out
}

func newSource(s *pb.MediaStream, baseURL string) (Source, error) {
	switch s.Protocol {
	case pb.MediaStreamProtocol_MediaStreamProtocolIframe:
		// a web page clients embed; nothing the engine can pull
		return nil, fmt.Errorf("%w: iframe", ErrUnsupported)
	case pb.MediaStreamProtocol_MediaStreamProtocolWebrtc:
		return nil, fmt.Errorf("%w: webrtc", ErrUnsupported)
	}
	if isH265(s.Codec) {
		return nil, fmt.Errorf("%w: H265 video, only H264 and MJPEG can be played", ErrUnsupported)
	}
	raw := s.Url
	if raw == "" {
		return nil, fmt.Errorf("%w: no url", ErrUnsupported)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}
	if !u.IsAbs() && baseURL != "" {
		if b, err := url.Parse(baseURL); err == nil {
			u = b.ResolveReference(u)
			raw = u.String()
		}
	}
	switch u.Scheme {
	case "rtsp", "rtsps":
		return sourceFunc{&rtspSource{url: raw}}, nil
	case "http", "https":
		switch {
		case s.Protocol == pb.MediaStreamProtocol_MediaStreamProtocolHls || strings.HasSuffix(u.Path, ".m3u8"):
			return sourceFunc{&hlsSource{url: raw}}, nil
		case s.Protocol == pb.MediaStreamProtocol_MediaStreamProtocolImage:
			return sourceFunc{&imageSource{feed: func(ctx context.Context, w io.Writer) error { return pollImages(ctx, raw, w) }}}, nil
		case strings.EqualFold(s.Codec, "H264"):
			return sourceFunc{&httpH264Source{url: raw}}, nil
		}
		// MJPEG, or anything that answers with images
		return sourceFunc{&imageSource{feed: func(ctx context.Context, w io.Writer) error { return fetchMJPEG(ctx, raw, w) }}}, nil
	}
	return nil, fmt.Errorf("%w: scheme %q", ErrUnsupported, u.Scheme)
}

// -- JPEG -----------------------------------------------------------------------

// imageSource emits the JPEG images that feed writes, one per Write, timed
// by when they arrived.
type imageSource struct {
	feed func(ctx context.Context, w io.Writer) error
}

func (s *imageSource) run(ctx context.Context, out *emitter) error {
	return s.feed(ctx, writerFunc(func(img []byte) (int, error) {
		// MJPEG streams may leave the Huffman tables out (jpegdht)
		out.image(gaal.AppendCompleteJPEG(nil, img), time.Now())
		return len(img), nil
	}))
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// -- RTSP -----------------------------------------------------------------------

// rtspSource reads an RTSP camera, H264 or MJPEG.
type rtspSource struct {
	url string
}

func (s *rtspSource) run(ctx context.Context, out *emitter) error {
	// The first H264 video track is read, or else the first MJPEG one. Tracks
	// are offered one by one, so when a camera lists MJPEG before H264 both
	// are set up and the MJPEG one goes unread.
	var found []string
	var h264, mjpeg bool
	c, err := rtsp.Dial(ctx, rtsp.Config{
		URL: s.url,
		Select: func(t rtsp.Track) bool {
			found = append(found, t.Format)
			switch {
			case t.Media != rtsp.Video:
			case t.Codec == gaal.H264 && !h264:
				h264 = true
				return true
			case t.Codec == gaal.MJPEG && !mjpeg:
				mjpeg = true
				return true
			}
			return false
		},
	})
	if errors.Is(err, rtsp.ErrNoTracks) {
		return fmt.Errorf("%w: RTSP stream has no H264 or MJPEG video, only %v (only H264 and MJPEG can be played)", ErrUnsupported, found)
	}
	if err != nil {
		return fmt.Errorf("RTSP: %w", err)
	}
	defer func() { _ = c.Close() }()

	track := -1
	for _, t := range c.Tracks() {
		if t.Codec == gaal.H264 || (t.Codec == gaal.MJPEG && track < 0) {
			track = t.Index
			if t.Codec == gaal.H264 {
				break
			}
		}
	}

	// gaal puts the parameter sets, in-band or from the SDP, in front of
	// every keyframe that lacks them
	rtpc := newRTPClock()
	for {
		p, err := c.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("RTSP: %w", err)
		}
		if p.Track == track {
			captured := rtpc.atNTP(p.RTPTimestamp, p.Wallclock, !p.Wallclock.IsZero(), p.Arrival)
			if p.Codec == gaal.H264 {
				// h264 copies what it keeps
				out.h264(annexb.Split(p.Data), captured)
			} else {
				out.image(append([]byte(nil), p.Data...), captured)
			}
		}
		p.Release()
	}
}

// rtpClock turns a source's media clock into capture times on the node's
// clock.
//
// A camera that keeps its clock on ours (one syncing to this node's NTP
// server) says in its RTCP sender reports when it captured each frame, and
// that time is used as it is. Other camera clocks are often unsynchronised,
// and their NTP time would make frames of different cameras incomparable, so
// it is used only while it is plausible: not after the frame arrived, and not
// long before.
//
// Otherwise the media clock is placed on ours by when frames arrive: at the
// frame that came soonest after its media time within the last clockWindow.
// A frame arriving late (jitter, a burst) moves nothing; a camera clock
// running slower or faster than ours is followed instead of drifting apart
// from it until the media clock is re-anchored. That time includes the
// camera's encoding and network delay, which the sender reports do not.
type rtpClock struct {
	started bool
	last    uint32
	ticks   int64     // unwrapped 90 kHz time since the first frame
	base    time.Time // our time at ticks 0
	// arrivals: how long after its media time each recent frame arrived,
	// ascending by when; their minimum is the offset in use
	arrivals []clockArrival
	prev     time.Time
}

type clockArrival struct {
	at   time.Time
	late time.Duration
}

// clockWindow is how far back the soonest arrival is looked for.
const clockWindow = 10 * time.Second

func newRTPClock() *rtpClock { return &rtpClock{} }

// ntpEarly and ntpLate bound how far a sender report's time for a frame may
// lie before and after its arrival to be believed: a camera clock on ours is
// a few milliseconds off at most, and a frame takes well under a second from
// capture to us.
const (
	ntpLate  = 50 * time.Millisecond
	ntpEarly = 2 * time.Second
)

// atNTP is atNow, but takes the sender reports' time for the frame (ntp, if
// ok) when it is plausible.
func (c *rtpClock) atNTP(ts uint32, ntp time.Time, ok bool, now time.Time) time.Time {
	t := c.estimate(ts, now)
	if age := now.Sub(ntp); ok && age >= -ntpLate && age <= ntpEarly {
		t = ntp
	}
	return c.monotone(t)
}

func (c *rtpClock) atNow(ts uint32, now time.Time) time.Time {
	return c.monotone(c.estimate(ts, now))
}

// monotone is t, or just after the last time given out if t is not after it.
func (c *rtpClock) monotone(t time.Time) time.Time {
	if !c.prev.IsZero() && !t.After(c.prev) {
		t = c.prev.Add(time.Microsecond)
	}
	c.prev = t
	return t
}

// estimate is the capture time of the frame at media time ts arriving now,
// placed by arrivals.
func (c *rtpClock) estimate(ts uint32, now time.Time) time.Time {
	if !c.started {
		c.base, c.last, c.started = now, ts, true
	}
	c.ticks += int64(int32(ts - c.last))
	c.last = ts
	media := c.base.Add(time.Duration(c.ticks) * time.Second / h264Clock)
	late := now.Sub(media)
	// the source restarted its timestamps or jumped: anchor anew
	if late > 2*time.Second || late < -2*time.Second {
		c.base, c.ticks, media, late = now, 0, now, 0
		c.arrivals = c.arrivals[:0]
	}
	n := 0
	for n < len(c.arrivals) && now.Sub(c.arrivals[n].at) > clockWindow {
		n++
	}
	c.arrivals = append(c.arrivals[n:], clockArrival{at: now, late: late})
	soonest := late
	for _, a := range c.arrivals {
		soonest = min(soonest, a.late)
	}
	return media.Add(soonest)
}

// -- HLS --------------------------------------------------------------------------

// hlsSource reads an HLS stream's H264 video and passes it through.
type hlsSource struct {
	url string
}

func (s *hlsSource) run(ctx context.Context, out *emitter) error {
	c := &gohlslib.Client{URI: s.url, HTTPClient: httpClient}
	warned := false
	var anchor time.Time
	var dts0 int64
	var clockRate int64
	c.OnTracks = func(tracks []*gohlslib.Track) error {
		for _, tr := range tracks {
			if _, ok := tr.Codec.(*codecs.H264); !ok {
				continue
			}
			clockRate = int64(tr.ClockRate)
			c.OnDataH26x(tr, func(pts, dts int64, au [][]byte) {
				if pts != dts && !warned {
					warned = true
					slog.Warn("media: HLS stream reorders frames (B-frames); WebRTC decoders show them out of order", "url", s.url)
				}
				// timed by decoding order, which is the order frames are sent
				if anchor.IsZero() {
					anchor, dts0 = time.Now(), dts
				}
				out.h264(au, anchor.Add(time.Duration((dts-dts0)*int64(time.Second)/clockRate)))
			})
			return nil
		}
		return fmt.Errorf("%w: HLS stream has no H264 video", ErrUnsupported)
	}
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait2() }()
	select {
	case <-ctx.Done():
		c.Close()
		<-done
		return ctx.Err()
	case err := <-done:
		if err == nil {
			err = errors.New("HLS source ended")
		}
		return err
	}
}

// -- HTTP -----------------------------------------------------------------------

var httpClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialTLSContext:        dialTLS,
	ResponseHeaderTimeout: 10 * time.Second,
}}

// dialTLS connects over TLS, verifying the server's certificate unless
// the connection lands on the local network (loopback, private or
// link-local address). Cameras there serve self-signed certificates that
// nothing could verify, and a name to verify against is meaningless for
// a bare LAN address anyway. The decision is made on the address actually
// dialed, so a public name never skips verification.
func dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(addr)
	cfg := &tls.Config{ServerName: host}
	if tcp, ok := conn.RemoteAddr().(*net.TCPAddr); ok && localNetwork(tcp.IP) {
		cfg.InsecureSkipVerify = true
	}
	tc := tls.Client(conn, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	return tc, nil
}

// localNetwork says whether ip is on the local network.
func localNetwork(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// RedactURL drops the secrets from a URL: its password, and the values
// of query parameters that look like one (password, pwd, token, key, ...),
// so that it can be logged.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(url)"
	}
	if u.User != nil {
		if _, has := u.User.Password(); has {
			u.User = url.UserPassword(u.User.Username(), "xxxxx")
		}
	}
	q := u.Query()
	changed := false
	for k := range q {
		if sensitiveParam(k) {
			q.Set(k, "xxxxx")
			changed = true
		}
	}
	if changed {
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// sensitiveParam says whether a query parameter looks like it holds a
// secret.
func sensitiveParam(k string) bool {
	l := strings.ToLower(k)
	for _, s := range []string{"pass", "pwd", "token", "secret", "key", "auth", "sig"} {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

// redacted is err with the URL it names redacted (see RedactURL).
func redacted(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return &url.Error{Op: ue.Op, URL: RedactURL(ue.URL), Err: ue.Err}
	}
	return err
}

// httpGet fetches a URL, answering basic and digest challenges with the
// credentials in it.
func httpGet(ctx context.Context, raw string) (*http.Response, error) {
	var user, pass string
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, redacted(err)
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, redacted(err)
	}
	if resp.StatusCode == http.StatusUnauthorized && user != "" {
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		if !strings.HasPrefix(strings.ToLower(challenge), "digest") {
			return nil, fmt.Errorf("HTTP %s", resp.Status)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", onvif.DigestAuthHeader("GET", raw, user, pass, challenge))
		if resp, err = httpClient.Do(req); err != nil {
			return nil, redacted(err)
		}
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return resp, nil
}

// pollImages fetches a snapshot URL over and over and writes each image.
func pollImages(ctx context.Context, raw string, w io.Writer) error {
	t := time.NewTicker(imagePollInterval)
	defer t.Stop()
	failures := 0
	for {
		err := func() error {
			resp, err := httpGet(ctx, raw)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			img, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
			if err != nil {
				return err
			}
			_, err = w.Write(img)
			return err
		}()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if failures++; failures >= 5 {
				return err
			}
		} else {
			failures = 0
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// fetchMJPEG reads an HTTP MJPEG stream, multipart or bare, and writes each
// image. A URL that answers with a single image is polled.
func fetchMJPEG(ctx context.Context, raw string, w io.Writer) error {
	resp, err := httpGet(ctx, raw)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "image/") {
		resp.Body.Close()
		return pollImages(ctx, raw, w)
	}
	if _, params, err := mime.ParseMediaType(ct); err == nil && params["boundary"] != "" {
		mr := multipart.NewReader(resp.Body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				return fmt.Errorf("read multipart: %w", err)
			}
			img, err := io.ReadAll(io.LimitReader(part, 16<<20))
			_ = part.Close()
			if err != nil {
				return fmt.Errorf("read frame: %w", err)
			}
			if len(img) == 0 {
				continue
			}
			if _, err := w.Write(img); err != nil {
				return err
			}
		}
	}
	return splitJPEGs(resp.Body, w)
}

// splitJPEGs copies a bare MJPEG byte stream, one image per write.
func splitJPEGs(r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 512<<10)
	var img bytes.Buffer
	in := false
	tmp := make([]byte, 32<<10)
	soi := []byte{0xFF, 0xD8}
	for {
		n, err := br.Read(tmp)
		data := tmp[:n]
		for len(data) > 0 {
			if !in {
				i := bytes.Index(data, soi)
				if i < 0 {
					break
				}
				in = true
				img.Reset()
				data = data[i:]
			}
			if i := bytes.Index(data[min(2, len(data)):], soi); i >= 0 {
				img.Write(data[:i+2])
				if _, werr := w.Write(img.Bytes()); werr != nil {
					return werr
				}
				in = false
				data = data[i+2:]
			} else {
				img.Write(data)
				data = nil
			}
		}
		if err != nil {
			return err
		}
	}
}

// httpH264Source reads a bare H264 Annex B stream over HTTP.
type httpH264Source struct {
	url string
}

func (s *httpH264Source) run(ctx context.Context, out *emitter) error {
	resp, err := httpGet(ctx, s.url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return annexb.Read(resp.Body, func(nalus [][]byte) { out.h264(nalus, time.Now()) })
}

func isH265(codec string) bool {
	switch strings.ToUpper(strings.ReplaceAll(codec, ".", "")) {
	case "H265", "HEVC":
		return true
	}
	return false
}
