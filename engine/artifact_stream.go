package engine

// Artifacts located at recorded samples (ArtifactLocation
// stream:<entity>/<component>?from=..[&until=..]), served by GET
// /artifacts/{id} as a file of them (a sample holds a bare stream, never
// a file):
//
//	audio_frame     PCM (the artifact's AudioComponent, else that of the
//	                entity it locates, as it was at from) as audio/wav,
//	                interleaved, each frame's signal (its samples) joined.
//	                ?mix=mono mixes the channels (or those of
//	                ?channels=0-8,12) to one, 16-bit; ?gain=<dB> amplifies,
//	                ?normalize=1 scales the loudest sample to full scale.
//	                A codec's packets joined where that is a file (mp3,
//	                AAC in ADTS, FLAC), of its media type
//	image           an encoded image as recorded; a raw one as image/png
//	any other       the samples' data, joined, as the content_type
//
// The samples are read from the history, as reading the stream is checked.
// An artifact of the past (scrubbing) is found by ?at=<RFC 3339 or unix
// ns>: as it was then, if it lived then.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
)

const (
	streamLocationScheme = "stream:"
	// maxStreamArtifact bounds what one artifact of samples joins
	maxStreamArtifact = 512 << 20
)

// streamLocation is a parsed stream: location.
type streamLocation struct {
	entity    string
	component pb.EntityComponent
	from, to  uint64 // ns, fresh; to == from: the one sample
}

// streamLocationOf is an artifact's first stream: location, ok false when
// it has none.
func streamLocationOf(a *pb.ArtifactComponent) (streamLocation, bool, error) {
	for _, l := range a.GetLocation() {
		rest, ok := strings.CutPrefix(l.GetUrl(), streamLocationScheme)
		if !ok {
			continue
		}
		path, query, _ := strings.Cut(rest, "?")
		i := strings.LastIndexByte(path, '/')
		if i <= 0 {
			return streamLocation{}, true, fmt.Errorf("stream location %q: no entity/component", l.GetUrl())
		}
		loc := streamLocation{entity: path[:i], component: pb.EntityComponent(history.ComponentNumber(path[i+1:]))}
		if loc.component == 0 {
			return loc, true, fmt.Errorf("stream location %q: no component %q", l.GetUrl(), path[i+1:])
		}
		q, err := url.ParseQuery(query)
		if err != nil {
			return loc, true, err
		}
		if loc.from, err = parseTimeParam(q.Get("from")); err != nil || loc.from == 0 {
			return loc, true, fmt.Errorf("stream location %q: from", l.GetUrl())
		}
		loc.to = loc.from
		if u := q.Get("until"); u != "" {
			if loc.to, err = parseTimeParam(u); err != nil || loc.to < loc.from {
				return loc, true, fmt.Errorf("stream location %q: until", l.GetUrl())
			}
		}
		return loc, true, nil
	}
	return streamLocation{}, false, nil
}

// parseTimeParam reads RFC 3339 or unix ns.
func parseTimeParam(s string) (uint64, error) {
	if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		return n, nil
	}
	// a zone offset's + not escaped in a URL reads as a space
	t, err := time.Parse(time.RFC3339Nano, strings.ReplaceAll(s, " ", "+"))
	if err != nil {
		return 0, err
	}
	return uint64(t.UnixNano()), nil //nolint:gosec // after 1970
}

// artifactAt is the artifact entity id as it was at t, from the history,
// nil when it did not live then.
func (s *WorldServer) artifactAt(r *http.Request, id string, t uint64) *pb.Entity {
	if s.history == nil {
		return nil
	}
	ents, _, err := s.history.LatestAt(r.Context(), t, history.Fresh)
	if err != nil {
		return nil
	}
	for _, e := range ents {
		if e.GetId() == id && e.GetArtifact() != nil {
			return e
		}
	}
	return nil
}

// entityAt is the entity id as it was at t (fresh), from the history, nil
// when it did not live then.
func (s *WorldServer) entityAt(r *http.Request, id string, t uint64) *pb.Entity {
	ents, _, err := s.history.LatestAt(r.Context(), t, history.Fresh)
	if err != nil {
		return nil
	}
	for _, e := range ents {
		if e.GetId() == id {
			return e
		}
	}
	return nil
}

// serveStreamArtifact serves an artifact entity e located at samples.
func (s *WorldServer) serveStreamArtifact(w http.ResponseWriter, r *http.Request, e *pb.Entity, loc streamLocation) {
	if s.history == nil {
		http.NotFound(w, r)
		return
	}
	if check, err := s.policyEval.StreamReadAuthorizer(r); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	} else if check != nil {
		if err := check(r.Context(), loc.entity, loc.component); err != nil {
			http.Error(w, "policy denied", http.StatusForbidden)
			return
		}
	}
	var frames []*pb.Entity
	size := 0
	err := s.history.ReadFrames(r.Context(), loc.entity, int32(loc.component), loc.from, loc.to, false, history.Fresh, 0, func(rec *history.Recorded) bool {
		frames = append(frames, rec.Frame)
		size += sampleSize(rec.Frame)
		return size <= maxStreamArtifact
	})
	switch {
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	case size > maxStreamArtifact:
		http.Error(w, "the artifact's samples are too large", http.StatusRequestEntityTooLarge)
		return
	case len(frames) == 0:
		http.NotFound(w, r)
		return
	}
	art := e.GetArtifact()
	var body []byte
	mediaType := art.GetContentType()
	switch loc.component {
	case pb.EntityComponent_EntityComponentAudioFrame:
		a := e.GetAudio()
		if a == nil {
			a = s.entityAt(r, loc.entity, loc.from).GetAudio()
		}
		body, mediaType, err = audioBody(a, frames, r.URL.Query())
	case pb.EntityComponent_EntityComponentImage:
		body, mediaType, err = imageBody(frames[0].GetImage())
	default:
		for _, f := range frames {
			body = append(body, sampleData(f)...)
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mediaType)
	// what was recorded then does not change; the artifact may, so revalidate
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

func sampleData(f *pb.Entity) []byte {
	switch {
	case f.GetAudioFrame() != nil:
		return f.GetAudioFrame().GetData()
	case f.GetImage() != nil:
		return f.GetImage().GetData()
	case f.GetVideoFrame() != nil:
		return f.GetVideoFrame().GetBody()
	case f.GetMcapMessage() != nil:
		return f.GetMcapMessage().GetData()
	}
	return nil
}

func sampleSize(f *pb.Entity) int { return len(sampleData(f)) }

// pcmFormat is how a frame of PCM holds its samples.
type pcmFormat struct {
	width  int  // bytes per sample
	valid  int  // significant bits, right-aligned
	planar bool // every sample of a channel together
	float  bool
	signed bool
}

// pcmOf is how samples of a format of validBits significant bits (0: all)
// are held, ok false for no format.
func pcmOf(format pb.SampleFormat, validBits uint32) (f pcmFormat, ok bool) {
	switch format {
	case pb.SampleFormat_SampleFormatU8, pb.SampleFormat_SampleFormatU8Planar:
		f = pcmFormat{width: 1}
	case pb.SampleFormat_SampleFormatS16, pb.SampleFormat_SampleFormatS16Planar:
		f = pcmFormat{width: 2, signed: true}
	case pb.SampleFormat_SampleFormatS32, pb.SampleFormat_SampleFormatS32Planar:
		f = pcmFormat{width: 4, signed: true}
	case pb.SampleFormat_SampleFormatF32, pb.SampleFormat_SampleFormatF32Planar:
		f = pcmFormat{width: 4, float: true}
	default:
		return f, false
	}
	switch format {
	case pb.SampleFormat_SampleFormatU8Planar, pb.SampleFormat_SampleFormatS16Planar,
		pb.SampleFormat_SampleFormatS32Planar, pb.SampleFormat_SampleFormatF32Planar:
		f.planar = true
	}
	f.valid = f.width * 8
	if v := int(validBits); f.signed && v > 0 && v < f.valid {
		f.valid = v
	}
	return f, true
}

// pcmFrame is a frame of PCM of n channels: count samples per channel of
// signal (the frame's samples, else all), of stride slots per channel.
type pcmFrame struct {
	data          []byte
	f             pcmFormat
	n             int
	stride, count int
}

func newPCMFrame(fr *pb.AudioFrameComponent, f pcmFormat, n int) pcmFrame {
	stride := len(fr.GetData()) / (n * f.width)
	count := stride
	if fr.Samples != nil {
		count = min(count, int(fr.GetSamples()))
	}
	return pcmFrame{data: fr.GetData(), f: f, n: n, stride: stride, count: count}
}

// raw is the word of channel c's sample i.
func (p pcmFrame) raw(c, i int) []byte {
	k := i*p.n + c
	if p.f.planar {
		k = c*p.stride + i
	}
	return p.data[k*p.f.width : (k+1)*p.f.width]
}

// value is channel c's sample i, of full scale 1.
func (p pcmFrame) value(c, i int) float64 {
	b := p.raw(c, i)
	switch {
	case p.f.float:
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
	case p.f.width == 1:
		return (float64(b[0]) - 128) / 128
	case p.f.width == 2:
		return math.Ldexp(float64(int16(binary.LittleEndian.Uint16(b))), 1-p.f.valid) //nolint:gosec // a sample
	}
	return math.Ldexp(float64(int32(binary.LittleEndian.Uint32(b))), 1-p.f.valid) //nolint:gosec // a sample
}

// appendInterleaved appends the frame's signal interleaved, as WAV holds
// it: the significant bits of a sample left-aligned in its word.
func (p pcmFrame) appendInterleaved(out []byte) []byte {
	shift := p.f.width*8 - p.f.valid
	for i := range p.count {
		for c := range p.n {
			b := p.raw(c, i)
			switch {
			case shift == 0:
				out = append(out, b...)
			case p.f.width == 2:
				out = binary.LittleEndian.AppendUint16(out, binary.LittleEndian.Uint16(b)<<shift)
			default:
				out = binary.LittleEndian.AppendUint32(out, binary.LittleEndian.Uint32(b)<<shift)
			}
		}
	}
	return out
}

// codecFile is how packets of a codec join to a file: its media type, and
// what comes before the packets. ok false for a codec whose packets need
// a container (Opus, Vorbis, AAC of an AudioSpecificConfig).
func codecFile(c *pb.AudioCodec) (mediaType string, header []byte, ok bool) {
	codec := strings.ToLower(c.GetCodec())
	switch {
	case codec == "mp3":
		return "audio/mpeg", nil, true
	case strings.HasPrefix(codec, "mp4a.") && len(c.GetDescription()) == 0:
		return "audio/aac", nil, true // ADTS
	case codec == "flac" && len(c.GetDescription()) > 0:
		return "audio/flac", c.GetDescription(), true // "fLaC" and STREAMINFO
	}
	return "", nil, false
}

// audioBody is audio frames as a file: a codec's packets as its file, PCM
// as audio/wav, as recorded or (?mix, ?channels) mixed to one.
func audioBody(a *pb.AudioComponent, frames []*pb.Entity, q url.Values) ([]byte, string, error) {
	if a == nil || a.GetChannels() == 0 || a.GetSampleRate() == 0 {
		return nil, "", errors.New("the artifact says no audio (AudioComponent)")
	}
	if c := a.GetCodec(); c != nil {
		mediaType, b, ok := codecFile(c)
		if !ok {
			return nil, "", fmt.Errorf("audio of codec %q: not served as a file", c.GetCodec())
		}
		if q.Get("mix") != "" || q.Get("channels") != "" {
			return nil, "", fmt.Errorf("audio of codec %q: not mixed", c.GetCodec())
		}
		for _, f := range frames {
			b = append(b, f.GetAudioFrame().GetData()...)
		}
		return b, mediaType, nil
	}
	f, ok := pcmOf(a.GetPcm().GetFormat(), a.GetPcm().GetValidBits())
	if !ok {
		return nil, "", errors.New("audio: neither PCM nor a codec")
	}
	n := int(a.GetChannels())
	pcm := make([]pcmFrame, 0, len(frames))
	for _, fr := range frames {
		pcm = append(pcm, newPCMFrame(fr.GetAudioFrame(), f, n))
	}
	return pcmBody(pcm, f, n, int(a.GetSampleRate()), q)
}

// pcmBody is frames of PCM of n channels at rate as audio/wav: as recorded,
// interleaved, or (?mix, ?channels) mixed to one.
func pcmBody(pcm []pcmFrame, f pcmFormat, n, rate int, q url.Values) ([]byte, string, error) {
	if q.Get("mix") == "" && q.Get("channels") == "" {
		var data []byte
		for _, p := range pcm {
			data = p.appendInterleaved(data)
		}
		return wavFile(data, n, rate, f.width*8, f.valid, f.float), "audio/wav", nil
	}
	chosen, err := parseChannels(q.Get("channels"), n)
	if err != nil {
		return nil, "", err
	}
	var x []float64
	for _, p := range pcm {
		for i := range p.count {
			var sum float64
			for _, c := range chosen {
				sum += p.value(c, i)
			}
			x = append(x, sum/float64(len(chosen)))
		}
	}
	gain := 1.0
	if g := q.Get("gain"); g != "" {
		db, err := strconv.ParseFloat(g, 64)
		if err != nil {
			return nil, "", fmt.Errorf("gain: %w", err)
		}
		gain = math.Pow(10, db/20)
	}
	if q.Get("normalize") == "1" {
		var peak float64
		for _, v := range x {
			peak = max(peak, math.Abs(v))
		}
		if peak > 0 {
			gain = 0.98 / peak
		}
	}
	out := make([]byte, 0, len(x)*2)
	for _, v := range x {
		v = max(-1, min(1, v*gain))
		out = binary.LittleEndian.AppendUint16(out, uint16(int16(math.Round(v*32767)))) //nolint:gosec // clipped
	}
	return wavFile(out, 1, rate, 16, 16, false), "audio/wav", nil
}

// parseChannels reads "0-8,12" (of n channels); all when empty.
func parseChannels(s string, n int) ([]int, error) {
	var out []int
	if s == "" {
		for c := range n {
			out = append(out, c)
		}
		return out, nil
	}
	for part := range strings.SplitSeq(s, ",") {
		a, b, isRange := strings.Cut(part, "-")
		lo, err := strconv.Atoi(strings.TrimSpace(a))
		hi := lo
		if err == nil && isRange {
			hi, err = strconv.Atoi(strings.TrimSpace(b))
		}
		if err != nil || lo < 0 || hi < lo || hi >= n {
			return nil, fmt.Errorf("channels %q: of 0-%d", s, n-1)
		}
		for c := lo; c <= hi; c++ {
			out = append(out, c)
		}
	}
	return out, nil
}

// wavFile is interleaved samples of bits (the valid of them left-aligned),
// or of 32-bit floats, in a RIFF WAVE file: WAVE_FORMAT_EXTENSIBLE beyond
// two channels or 16 bits, as the format asks.
func wavFile(data []byte, channels, rate, bits, valid int, float bool) []byte {
	le := binary.LittleEndian
	extensible := channels > 2 || bits > 16
	fmtLen := 16
	if extensible {
		fmtLen = 40
	}
	b := make([]byte, 0, 20+fmtLen+8+len(data))
	b = append(b, "RIFF"...)
	b = le.AppendUint32(b, uint32(4+8+fmtLen+8+len(data))) //nolint:gosec // bounded
	b = append(b, "WAVEfmt "...)
	b = le.AppendUint32(b, uint32(fmtLen)) //nolint:gosec // small
	if extensible {
		b = le.AppendUint16(b, 0xFFFE)
	} else if float {
		b = le.AppendUint16(b, 3) // IEEE float
	} else {
		b = le.AppendUint16(b, 1) // PCM
	}
	b = le.AppendUint16(b, uint16(channels))             //nolint:gosec // small
	b = le.AppendUint32(b, uint32(rate))                 //nolint:gosec // small
	b = le.AppendUint32(b, uint32(rate*channels*bits/8)) //nolint:gosec // small
	b = le.AppendUint16(b, uint16(channels*bits/8))      //nolint:gosec // small
	b = le.AppendUint16(b, uint16(bits))                 //nolint:gosec // small
	if extensible {
		b = le.AppendUint16(b, 22)
		b = le.AppendUint16(b, uint16(valid)) //nolint:gosec // small
		b = le.AppendUint32(b, 0)             // no speaker positions
		// KSDATAFORMAT_SUBTYPE_PCM, or _IEEE_FLOAT
		sub := byte(1)
		if float {
			sub = 3
		}
		b = append(b, sub, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71)
	}
	b = append(b, "data"...)
	b = le.AppendUint32(b, uint32(len(data))) //nolint:gosec // bounded
	return append(b, data...)
}

// imageBody is an image sample as a file: an encoded one as recorded, a
// raw one as PNG.
func imageBody(img *pb.ImageComponent) ([]byte, string, error) {
	raw := img.GetPixels()
	if raw == nil {
		return img.GetData(), img.GetCodec().GetType(), nil
	}
	w, h := int(img.GetWidth()), int(img.GetHeight())
	if w <= 0 || h <= 0 {
		return nil, "", errors.New("raw image: no size")
	}
	out, err := rawPicture(raw, w, h, img.GetData())
	if err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, out); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "image/png", nil
}

// rawPicture is a raw image's pixels as a picture.
func rawPicture(raw *pb.ImagePixels, w, h int, data []byte) (image.Image, error) {
	cw, ch := (w+1)/2, (h+1)/2
	// planes: bytes per pixel (a chroma pair of NV12: 2) and rows
	var planes [][2]int
	switch raw.GetFormat() {
	case pb.ImagePixelFormat_ImagePixelFormatRGB, pb.ImagePixelFormat_ImagePixelFormatBGR:
		planes = [][2]int{{3 * w, h}}
	case pb.ImagePixelFormat_ImagePixelFormatRGBA, pb.ImagePixelFormat_ImagePixelFormatRGBX,
		pb.ImagePixelFormat_ImagePixelFormatBGRA, pb.ImagePixelFormat_ImagePixelFormatBGRX:
		planes = [][2]int{{4 * w, h}}
	case pb.ImagePixelFormat_ImagePixelFormatGRAY8:
		planes = [][2]int{{w, h}}
	case pb.ImagePixelFormat_ImagePixelFormatI420:
		planes = [][2]int{{w, h}, {cw, ch}, {cw, ch}}
	case pb.ImagePixelFormat_ImagePixelFormatNV12:
		planes = [][2]int{{w, h}, {2 * cw, ch}}
	default:
		return nil, fmt.Errorf("raw image of pixel format %v: not served", raw.GetFormat())
	}
	// each plane's rows, from its offset and stride
	rows := make([]func(y int) []byte, len(planes))
	off := 0
	for i, pl := range planes {
		stride := pl[0]
		if i < len(raw.GetStrides()) && int(raw.GetStrides()[i]) >= pl[0] {
			stride = int(raw.GetStrides()[i])
		}
		if i < len(raw.GetOffsets()) {
			off = int(raw.GetOffsets()[i])
		}
		if len(data) < off+(pl[1]-1)*stride+pl[0] {
			return nil, errors.New("raw image: its data is shorter than its size")
		}
		base, rowLen := off, pl[0]
		rows[i] = func(y int) []byte { return data[base+y*stride : base+y*stride+rowLen] }
		off += pl[1] * stride
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	switch raw.GetFormat() {
	case pb.ImagePixelFormat_ImagePixelFormatI420, pb.ImagePixelFormat_ImagePixelFormatNV12:
		for y := range h {
			luma := rows[0](y)
			for x := range w {
				var cb, cr byte
				if raw.GetFormat() == pb.ImagePixelFormat_ImagePixelFormatI420 {
					cb, cr = rows[1](y / 2)[x/2], rows[2](y / 2)[x/2]
				} else {
					uv := rows[1](y / 2)
					cb, cr = uv[x/2*2], uv[x/2*2+1]
				}
				out.SetRGBA(x, y, limitedRGB(luma[x], cb, cr))
			}
		}
		return out, nil
	}
	for y := range h {
		row := rows[0](y)
		for x := range w {
			var c color.RGBA
			switch raw.GetFormat() {
			case pb.ImagePixelFormat_ImagePixelFormatRGB:
				c = color.RGBA{row[3*x], row[3*x+1], row[3*x+2], 255}
			case pb.ImagePixelFormat_ImagePixelFormatBGR:
				c = color.RGBA{row[3*x+2], row[3*x+1], row[3*x], 255}
			case pb.ImagePixelFormat_ImagePixelFormatRGBX:
				c = color.RGBA{row[4*x], row[4*x+1], row[4*x+2], 255}
			case pb.ImagePixelFormat_ImagePixelFormatBGRX:
				c = color.RGBA{row[4*x+2], row[4*x+1], row[4*x], 255}
			case pb.ImagePixelFormat_ImagePixelFormatRGBA:
				c = color.RGBA{row[4*x], row[4*x+1], row[4*x+2], row[4*x+3]}
			case pb.ImagePixelFormat_ImagePixelFormatBGRA:
				c = color.RGBA{row[4*x+2], row[4*x+1], row[4*x], row[4*x+3]}
			default:
				c = color.RGBA{row[x], row[x], row[x], 255}
			}
			out.SetRGBA(x, y, c)
		}
	}
	return out, nil
}

// limitedRGB is a pixel of BT.601 YCbCr of limited range (luma 16-235,
// chroma 16-240), as video has it, in RGB.
func limitedRGB(y, cb, cr byte) color.RGBA {
	l := (float64(y) - 16) * 255 / 219
	u := (float64(cb) - 128) * 255 / 224
	v := (float64(cr) - 128) * 255 / 224
	c := func(f float64) uint8 { return uint8(max(0, min(255, math.Round(f)))) }
	return color.RGBA{c(l + 1.402*v), c(l - 0.344136*u - 0.714136*v), c(l + 1.772*u), 255}
}
