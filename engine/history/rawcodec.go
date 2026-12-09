package history

// Foxglove types. An export with Foxglove selected writes samples as the
// Foxglove type there is for them, so Foxglove opens it as it is; an import
// reads them back:
//
//	video_frame (H.264, H.265)  foxglove.CompressedVideo; a keyframe is
//	                            told by its bitstream (an IDR) on import
//	image, compressed           foxglove.CompressedImage
//	image, raw                  foxglove.RawImage
//	audio_frame (PCM s16)       foxglove.RawAudio
//	geo (import only)           foxglove.LocationFix
//
// Video keyframes carry their parameter sets (SPS/PPS, and VPS for H265):
// Foxglove needs them in every keyframe.

import (
	"math"
	"mime"
	"strings"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/pkg/media/annexb"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type fxField struct {
	name     string
	num      int32
	typ      descriptorpb.FieldDescriptorProto_Type
	repeated bool
}

const (
	tMsg = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	tStr = descriptorpb.FieldDescriptorProto_TYPE_STRING
	tByt = descriptorpb.FieldDescriptorProto_TYPE_BYTES
	tF32 = descriptorpb.FieldDescriptorProto_TYPE_FIXED32
	tDbl = descriptorpb.FieldDescriptorProto_TYPE_DOUBLE
)

// MCAP schemas of the Foxglove channels an export writes
var (
	videoSchema = foxgloveSchema("CompressedVideo", []fxField{
		{"timestamp", 1, tMsg, false}, {"frame_id", 2, tStr, false}, {"data", 3, tByt, false}, {"format", 4, tStr, false}})
	imageSchema = foxgloveSchema("CompressedImage", []fxField{
		{"timestamp", 1, tMsg, false}, {"frame_id", 4, tStr, false}, {"data", 2, tByt, false}, {"format", 3, tStr, false}})
	rawImageSchema = foxgloveSchema("RawImage", []fxField{
		{"timestamp", 1, tMsg, false}, {"frame_id", 7, tStr, false}, {"width", 2, tF32, false}, {"height", 3, tF32, false},
		{"encoding", 4, tStr, false}, {"step", 5, tF32, false}, {"data", 6, tByt, false}})
	audioSchema = foxgloveSchema("RawAudio", []fxField{
		{"timestamp", 1, tMsg, false}, {"data", 2, tByt, false}, {"format", 3, tStr, false},
		{"sample_rate", 4, tF32, false}, {"number_of_channels", 5, tF32, false}})
)

// foxgloveSchema is the schema of a foxglove message of the given fields
// (a message field is a google.protobuf.Timestamp).
func foxgloveSchema(msg string, fields []fxField) *mcap.Schema {
	var fs []*descriptorpb.FieldDescriptorProto
	for _, f := range fields {
		label := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
		if f.repeated {
			label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		}
		fd := &descriptorpb.FieldDescriptorProto{
			Name: proto.String(f.name), JsonName: proto.String(f.name), Number: proto.Int32(f.num),
			Label: label.Enum(), Type: f.typ.Enum(),
		}
		if f.typ == tMsg {
			fd.TypeName = proto.String(".google.protobuf.Timestamp")
		}
		fs = append(fs, fd)
	}
	file := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("foxglove/" + msg + ".proto"),
		Package:     proto.String("foxglove"),
		Dependency:  []string{"google/protobuf/timestamp.proto"},
		Syntax:      proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String(msg), Field: fs}},
	}
	set := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{
		protodesc.ToFileDescriptorProto(timestamppb.File_google_protobuf_timestamp_proto), file,
	}}
	if _, err := protodesc.NewFiles(set); err != nil {
		panic("history: foxglove schema: " + err.Error())
	}
	b, err := proto.Marshal(set)
	if err != nil {
		panic("history: foxglove schema: " + err.Error())
	}
	return &mcap.Schema{Name: "foxglove." + msg, Encoding: "protobuf", Data: b}
}

// foxgloveFormat is the Foxglove format of a content type, and whether it
// is video; "" for one it has none for.
func foxgloveFormat(ct string) (format string, video bool) {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mt = ct
	}
	switch strings.ToLower(mt) {
	case "video/h264":
		return "h264", true
	case "video/h265", "video/hevc":
		return "h265", true
	case "image/jpeg":
		return "jpeg", false
	case "image/png":
		return "png", false
	case "image/webp":
		return "webp", false
	case "image/avif":
		return "avif", false
	}
	return "", false
}

// contentTypeOf is the content type of a Foxglove format.
func contentTypeOf(format string) string {
	switch format {
	case "h264":
		return "video/H264"
	case "h265":
		return "video/H265"
	}
	return "image/" + format
}

// fxPixels are the Foxglove RawImage encodings a raw image has, with their
// bytes per pixel
var fxPixels = map[string]struct {
	format pb.ImagePixelFormat
	size   uint32
}{
	"rgb8":  {pb.ImagePixelFormat_ImagePixelFormatRGB, 3},
	"bgr8":  {pb.ImagePixelFormat_ImagePixelFormatBGR, 3},
	"rgba8": {pb.ImagePixelFormat_ImagePixelFormatRGBA, 4},
	"bgra8": {pb.ImagePixelFormat_ImagePixelFormatBGRA, 4},
	"mono8": {pb.ImagePixelFormat_ImagePixelFormatGRAY8, 1},
}

// fxEncoding is the Foxglove RawImage encoding of a raw image's pixel
// format, and its bytes per pixel; "" for one Foxglove has none for.
func fxEncoding(f pb.ImagePixelFormat) (string, uint32) {
	for enc, p := range fxPixels {
		if p.format == f {
			return enc, p.size
		}
	}
	return "", 0
}

// pcmS16 says whether audio is 16-bit interleaved PCM, all bits used.
func pcmS16(a *pb.AudioComponent) bool {
	p := a.GetPcm()
	return p.GetFormat() == pb.SampleFormat_SampleFormatS16 && (p.ValidBits == nil || p.GetValidBits() == 16)
}

// streamParams are the parameter sets seen on one video stream.
type streamParams struct {
	h264 annexb.Params
	h265 annexb.H265Params
}

// sampleOf reads a recorded sample: the event, and its time (the entity's
// Lifetime.fresh, else the event's now).
func sampleOf(data []byte) (*pb.EntityChangeEvent, uint64, bool) {
	var ev pb.EntityChangeEvent
	if proto.Unmarshal(data, &ev) != nil || ev.GetEntity() == nil {
		return nil, 0, false
	}
	t := ns(ev.GetNow().AsTime())
	if f := ev.GetEntity().GetLifetime().GetFresh(); f.IsValid() {
		t = ns(f.AsTime())
	}
	return &ev, t, true
}

// fxWriter builds a Foxglove message.
type fxWriter []byte

func (w *fxWriter) ts(n protowire.Number, t time.Time) {
	*w = protowire.AppendTag(*w, n, protowire.BytesType)
	*w = protowire.AppendBytes(*w, encTimestamp(t))
}

func (w *fxWriter) bytes(n protowire.Number, b []byte) {
	*w = protowire.AppendTag(*w, n, protowire.BytesType)
	*w = protowire.AppendBytes(*w, b)
}

func (w *fxWriter) str(n protowire.Number, s string) { w.bytes(n, []byte(s)) }

func (w *fxWriter) u32(n protowire.Number, v uint32) {
	*w = protowire.AppendTag(*w, n, protowire.Fixed32Type)
	*w = protowire.AppendFixed32(*w, v)
}

// encodeFoxglove is the Foxglove message a recorded sample is exported as,
// nil when there is none for it. codec is the entity's video codec,
// audio its audio, as the world says.
func encodeFoxglove(e *pb.Entity, fresh time.Time, codec string, audio *pb.AudioComponent, ps *streamParams) (*mcap.Schema, []byte) {
	var w fxWriter
	switch {
	case e.GetVideoFrame() != nil:
		format, video := foxgloveFormat(codec)
		if !video {
			return nil, nil
		}
		nalus := annexb.Split(e.GetVideoFrame().GetBody())
		if format == "h264" {
			nalus, _, _ = ps.h264.Prepare(nalus)
		} else {
			nalus, _ = ps.h265.Prepare(nalus)
		}
		w.ts(1, fresh)
		w.str(2, e.GetId())
		w.bytes(3, annexb.Join(nalus))
		w.str(4, format)
		return videoSchema, w
	case e.GetImage() != nil:
		img := e.GetImage()
		if raw := img.GetPixels(); raw != nil {
			enc, px := fxEncoding(raw.GetFormat())
			if enc == "" {
				return nil, nil
			}
			step := img.GetWidth() * px
			if len(raw.GetStrides()) > 0 {
				step = raw.GetStrides()[0]
			}
			w.ts(1, fresh)
			w.str(7, e.GetId())
			w.u32(2, img.GetWidth())
			w.u32(3, img.GetHeight())
			w.str(4, enc)
			w.u32(5, step)
			data := img.GetData()
			// Foxglove's raw images are one plane, from the first byte
			if off := raw.GetOffsets(); len(off) > 0 && int(off[0]) <= len(data) {
				data = data[off[0]:]
			}
			w.bytes(6, data)
			return rawImageSchema, w
		}
		format, video := foxgloveFormat(img.GetCodec().GetType())
		if format == "" || video {
			return nil, nil
		}
		w.ts(1, fresh)
		w.str(4, e.GetId())
		w.bytes(2, img.GetData())
		w.str(3, format)
		return imageSchema, w
	case e.GetAudioFrame() != nil:
		// PCM s16 only: RawAudio holds no other
		if audio == nil || !pcmS16(audio) {
			return nil, nil
		}
		data := e.GetAudioFrame().GetData()
		// a short frame's padding is not signal
		if f := e.GetAudioFrame(); f.Samples != nil {
			data = data[:min(len(data), int(f.GetSamples())*int(audio.GetChannels())*2)]
		}
		w.ts(1, fresh)
		w.bytes(2, data)
		w.str(3, "pcm-s16")
		w.u32(4, audio.GetSampleRate())
		w.u32(5, audio.GetChannels())
		return audioSchema, w
	}
	return nil, nil
}

// fxFields are the fields of a Foxglove message: each field's last value,
// and the packed or repeated doubles.
type fxFields struct {
	bytes   map[protowire.Number][]byte
	nums    map[protowire.Number]uint64
	doubles map[protowire.Number][]float64
}

func parseFx(data []byte) (fxFields, bool) {
	f := fxFields{bytes: map[protowire.Number][]byte{}, nums: map[protowire.Number]uint64{}, doubles: map[protowire.Number][]float64{}}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return f, false
		}
		data = data[n:]
		switch typ {
		case protowire.BytesType:
			v, n := protowire.ConsumeBytes(data)
			if n < 0 {
				return f, false
			}
			f.bytes[num], data = v, data[n:]
		case protowire.VarintType:
			v, n := protowire.ConsumeVarint(data)
			if n < 0 {
				return f, false
			}
			f.nums[num], data = v, data[n:]
		case protowire.Fixed32Type:
			v, n := protowire.ConsumeFixed32(data)
			if n < 0 {
				return f, false
			}
			f.nums[num], data = uint64(v), data[n:]
		case protowire.Fixed64Type:
			v, n := protowire.ConsumeFixed64(data)
			if n < 0 {
				return f, false
			}
			f.nums[num], data = v, data[n:]
			f.doubles[num] = append(f.doubles[num], math.Float64frombits(v))
		default:
			n := protowire.ConsumeFieldValue(num, typ, data)
			if n < 0 {
				return f, false
			}
			data = data[n:]
		}
	}
	return f, true
}

func (f fxFields) str(n protowire.Number) string { return string(f.bytes[n]) }

func (f fxFields) double(n protowire.Number) (float64, bool) {
	v, ok := f.nums[n]
	return math.Float64frombits(v), ok
}

// packedDoubles are a packed repeated double field, or its unpacked
// values.
func (f fxFields) packedDoubles(n protowire.Number) []float64 {
	if b, ok := f.bytes[n]; ok {
		var out []float64
		for len(b) >= 8 {
			v, k := protowire.ConsumeFixed64(b)
			if k < 0 {
				break
			}
			out, b = append(out, math.Float64frombits(v)), b[k:]
		}
		return out
	}
	return f.doubles[n]
}

func (f fxFields) time(n protowire.Number) uint64 {
	b, ok := f.bytes[n]
	if !ok {
		return 0
	}
	var t timestamppb.Timestamp
	if proto.Unmarshal(b, &t) != nil || !t.IsValid() {
		return 0
	}
	return ns(t.AsTime())
}

// fxSample is what a Foxglove message of a channel decodes to: the
// component values on the channel's entity, and its own time (0: none).
type fxSample struct {
	t     uint64
	video *pb.VideoFrameComponent
	codec string // of the video
	image *pb.ImageComponent
	wave  *pb.AudioFrameComponent
	audio *pb.AudioComponent
	geo   *pb.GeoSpatialComponent
}

// decodeFoxglove reads a Foxglove message of the given kind; ok false
// when it does not parse as one.
func decodeFoxglove(schema string, data []byte) (s fxSample, ok bool) {
	f, ok := parseFx(data)
	if !ok {
		return s, false
	}
	switch schema {
	case schemaVideo:
		format := f.str(4)
		if format != "h264" && format != "h265" {
			return s, false
		}
		body := f.bytes[3]
		s.t, s.codec = f.time(1), contentTypeOf(format)
		s.video = &pb.VideoFrameComponent{Body: body, Keyframe: proto.Bool(videoKeyframe(format, body))}
	case schemaImage:
		format := f.str(3)
		if format == "" {
			return s, false
		}
		s.t = f.time(1)
		s.image = &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: contentTypeOf(format)}}, Data: f.bytes[2]}
	case schemaRawImage:
		px, known := fxPixels[f.str(4)]
		if !known {
			return s, false
		}
		s.t = f.time(1)
		s.image = &pb.ImageComponent{Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: px.format}}, Data: f.bytes[6],
			Width: proto.Uint32(uint32(f.nums[2])), Height: proto.Uint32(uint32(f.nums[3]))} //nolint:gosec // fixed32
		if step := uint32(f.nums[5]); step > 0 { //nolint:gosec // fixed32
			s.image.GetPixels().Strides = []uint32{step}
		}
	case schemaAudio:
		format := f.str(3)
		if format == "" {
			return s, false
		}
		s.t = f.time(1)
		s.wave = &pb.AudioFrameComponent{Data: f.bytes[2]}
		s.audio = &pb.AudioComponent{SampleRate: uint32(f.nums[4]), Channels: uint32(f.nums[5])} //nolint:gosec // fixed32
		if format == "pcm-s16" {
			s.audio.Encoding = &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{Format: pb.SampleFormat_SampleFormatS16}}
		} else {
			// Foxglove's other formats are WebCodecs codec strings ("opus", "mp3")
			s.audio.Encoding = &pb.AudioComponent_Codec{Codec: &pb.AudioCodec{Codec: format}}
		}
	case schemaLocation:
		lat, ok1 := f.double(1)
		lon, ok2 := f.double(2)
		if !ok1 || !ok2 {
			return s, false
		}
		s.t = f.time(6)
		s.geo = &pb.GeoSpatialComponent{Latitude: lat, Longitude: lon}
		if alt, ok := f.double(3); ok {
			s.geo.Altitude = proto.Float64(alt)
		}
		if c := f.packedDoubles(4); len(c) == 9 && f.nums[5] != 0 {
			s.geo.Covariance = &pb.CovarianceMatrix{Mxx: proto.Float64(c[0]), Mxy: proto.Float64(c[1]), Mxz: proto.Float64(c[2]),
				Myy: proto.Float64(c[4]), Myz: proto.Float64(c[5]), Mzz: proto.Float64(c[8])}
		}
	default:
		return s, false
	}
	return s, true
}

// videoKeyframe says whether an access unit is one a decoder can start at.
func videoKeyframe(format string, au []byte) bool {
	for _, n := range annexb.Split(au) {
		if len(n) == 0 {
			continue
		}
		if format == "h264" && n[0]&0x1f == 5 {
			return true
		}
		if format == "h265" {
			if t := (n[0] >> 1) & 0x3f; t >= 16 && t <= 21 {
				return true
			}
		}
	}
	return false
}

// videoSize is the display size the SPS in an access unit says (H264 or
// H265 by content type), 0, 0 when it carries none that parses.
func videoSize(contentType string, au []byte) (width, height int) {
	for _, n := range annexb.Split(au) {
		switch {
		case len(n) == 0:
		case contentType == "video/H264" && n[0]&0x1f == 7:
			return annexb.SPSSize(n)
		case contentType == "video/H265" && (n[0]>>1)&0x3f == 33:
			return annexb.H265SPSSize(n)
		}
	}
	return 0, 0
}

// parseFoxglove reads a foxglove.CompressedVideo, or CompressedImage: its
// timestamp, data and format.
func parseFoxglove(video bool, data []byte) (ts *timestamppb.Timestamp, body []byte, format string, ok bool) {
	f, ok := parseFx(data)
	if !ok {
		return nil, nil, "", false
	}
	fData, fFormat := protowire.Number(3), protowire.Number(4)
	if !video {
		fData, fFormat = 2, 3
	}
	if t := f.time(1); t > 0 {
		ts = tsOf(t)
	}
	return ts, f.bytes[fData], f.str(fFormat), true
}
