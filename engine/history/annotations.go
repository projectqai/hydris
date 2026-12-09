package history

// Detections as Foxglove image annotations, for exports: a recording opened
// in Foxglove draws each frame's detections over it.
//
// Detections live in the world's history: entities with a
// DetectionComponent citing the sample they were found in (frame: entity,
// component and from = the sample's fresh). An export collects them as it
// goes, holding each sample back until its detections are in
// (exportLookahead), and writes, right after each recorded sample that was
// cited, a foxglove.ImageAnnotations of its detections on the sample's
// topic plus "/annotations" (metadata annotates naming the sample's
// topic): a box (a closed line) and a label per
// detection. Its timestamp is the sample's fresh, as the sample's
// CompressedVideo or CompressedImage has it, so Foxglove pairs each frame
// with its own detections; one topic per stream, since an annotation does
// not say which image it is for.

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg" // sizes of recorded images
	_ "image/png"
	"math"
	"sort"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/foxglove/mcap/go/mcap"
	"github.com/projectqai/hydris/pkg/media/annexb"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// AnnotationsSuffix follows the topic of a stream to name the topic of its
// annotations.
const AnnotationsSuffix = "/annotations"

var annotationsSchema = buildAnnotationsSchema()

func buildAnnotationsSchema() *mcap.Schema {
	type F = descriptorpb.FieldDescriptorProto
	opt, rep := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL, descriptorpb.FieldDescriptorProto_LABEL_REPEATED
	field := func(name string, n int32, label descriptorpb.FieldDescriptorProto_Label, t descriptorpb.FieldDescriptorProto_Type, typeName string) *F {
		f := &F{Name: proto.String(name), JsonName: proto.String(name), Number: proto.Int32(n), Label: label.Enum(), Type: t.Enum()}
		if typeName != "" {
			f.TypeName = proto.String(typeName)
		}
		return f
	}
	msg := descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	dbl := descriptorpb.FieldDescriptorProto_TYPE_DOUBLE
	str := descriptorpb.FieldDescriptorProto_TYPE_STRING
	ts := ".google.protobuf.Timestamp"
	file := func(name string, deps []string, m *descriptorpb.DescriptorProto) *descriptorpb.FileDescriptorProto {
		return &descriptorpb.FileDescriptorProto{
			Name: proto.String("foxglove/" + name + ".proto"), Package: proto.String("foxglove"),
			Dependency: deps, Syntax: proto.String("proto3"), MessageType: []*descriptorpb.DescriptorProto{m},
		}
	}
	color := file("Color", nil, &descriptorpb.DescriptorProto{Name: proto.String("Color"), Field: []*F{
		field("r", 1, opt, dbl, ""), field("g", 2, opt, dbl, ""), field("b", 3, opt, dbl, ""), field("a", 4, opt, dbl, ""),
	}})
	point2 := file("Point2", nil, &descriptorpb.DescriptorProto{Name: proto.String("Point2"), Field: []*F{
		field("x", 1, opt, dbl, ""), field("y", 2, opt, dbl, ""),
	}})
	kv := file("KeyValuePair", nil, &descriptorpb.DescriptorProto{Name: proto.String("KeyValuePair"), Field: []*F{
		field("key", 1, opt, str, ""), field("value", 2, opt, str, ""),
	}})
	common := []string{"foxglove/Color.proto", "foxglove/KeyValuePair.proto", "foxglove/Point2.proto", "google/protobuf/timestamp.proto"}
	enumVal := func(name string, n int32) *descriptorpb.EnumValueDescriptorProto {
		return &descriptorpb.EnumValueDescriptorProto{Name: proto.String(name), Number: proto.Int32(n)}
	}
	points := file("PointsAnnotation", common, &descriptorpb.DescriptorProto{
		Name: proto.String("PointsAnnotation"),
		Field: []*F{
			field("timestamp", 1, opt, msg, ts),
			field("type", 2, opt, descriptorpb.FieldDescriptorProto_TYPE_ENUM, ".foxglove.PointsAnnotation.Type"),
			field("points", 3, rep, msg, ".foxglove.Point2"),
			field("outline_color", 4, opt, msg, ".foxglove.Color"),
			field("outline_colors", 5, rep, msg, ".foxglove.Color"),
			field("fill_color", 6, opt, msg, ".foxglove.Color"),
			field("thickness", 7, opt, dbl, ""),
			field("metadata", 8, rep, msg, ".foxglove.KeyValuePair"),
		},
		EnumType: []*descriptorpb.EnumDescriptorProto{{Name: proto.String("Type"), Value: []*descriptorpb.EnumValueDescriptorProto{
			enumVal("UNKNOWN", 0), enumVal("POINTS", 1), enumVal("LINE_LOOP", 2), enumVal("LINE_STRIP", 3), enumVal("LINE_LIST", 4),
		}}},
	})
	text := file("TextAnnotation", common, &descriptorpb.DescriptorProto{Name: proto.String("TextAnnotation"), Field: []*F{
		field("timestamp", 1, opt, msg, ts),
		field("position", 2, opt, msg, ".foxglove.Point2"),
		field("text", 3, opt, str, ""),
		field("font_size", 4, opt, dbl, ""),
		field("text_color", 5, opt, msg, ".foxglove.Color"),
		field("background_color", 6, opt, msg, ".foxglove.Color"),
		field("metadata", 7, rep, msg, ".foxglove.KeyValuePair"),
	}})
	circle := file("CircleAnnotation", common, &descriptorpb.DescriptorProto{Name: proto.String("CircleAnnotation"), Field: []*F{
		field("timestamp", 1, opt, msg, ts),
		field("position", 2, opt, msg, ".foxglove.Point2"),
		field("diameter", 3, opt, dbl, ""),
		field("thickness", 4, opt, dbl, ""),
		field("fill_color", 5, opt, msg, ".foxglove.Color"),
		field("outline_color", 6, opt, msg, ".foxglove.Color"),
		field("metadata", 7, rep, msg, ".foxglove.KeyValuePair"),
	}})
	image := file("ImageAnnotations", []string{
		"foxglove/CircleAnnotation.proto", "foxglove/KeyValuePair.proto", "foxglove/PointsAnnotation.proto",
		"foxglove/TextAnnotation.proto", "google/protobuf/timestamp.proto",
	}, &descriptorpb.DescriptorProto{Name: proto.String("ImageAnnotations"), Field: []*F{
		field("circles", 1, rep, msg, ".foxglove.CircleAnnotation"),
		field("points", 2, rep, msg, ".foxglove.PointsAnnotation"),
		field("texts", 3, rep, msg, ".foxglove.TextAnnotation"),
		field("metadata", 4, rep, msg, ".foxglove.KeyValuePair"),
		field("timestamp", 5, opt, msg, ts),
	}})
	set := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{
		protodesc.ToFileDescriptorProto(timestamppb.File_google_protobuf_timestamp_proto),
		color, point2, kv, points, text, circle, image,
	}}
	if _, err := protodesc.NewFiles(set); err != nil {
		panic("history: foxglove annotations schema: " + err.Error())
	}
	b, err := proto.Marshal(set)
	if err != nil {
		panic("history: foxglove annotations schema: " + err.Error())
	}
	return &mcap.Schema{ID: 4, Name: "foxglove.ImageAnnotations", Encoding: "protobuf", Data: b}
}

// annBox is a detection to draw, in pixels of the image it was found in.
type annBox struct {
	label          string
	confidence     float32
	x, y, w, h     float64
	frameW, frameH float64
}

type annKey struct {
	entity, component string
	fresh             int64
}

// Annotations are the detections of a history, by the frame they were
// found in.
type Annotations struct {
	frames map[annKey]map[string]annBox // frame → detection entity → box
}

// Len is the number of frames with annotations (analyzed frames).
func (a *Annotations) Len() int { return len(a.frames) }

func newAnnotations() *Annotations {
	return &Annotations{frames: map[annKey]map[string]annBox{}}
}

func (a *Annotations) frame(k annKey) map[string]annBox {
	f := a.frames[k]
	if f == nil {
		f = map[string]annBox{}
		a.frames[k] = f
	}
	return f
}

// citedComponent is the component a reference cites samples of, "" for one
// that names the entity itself.
func citedComponent(r *pb.Reference) string {
	if r.Component == nil {
		return ""
	}
	return ComponentName(int32(r.GetComponent()))
}

func (a *Annotations) add(e *pb.Entity) {
	det := e.GetDetection()
	fr := det.GetFrame()
	if fr.GetEntityId() == "" || !fr.GetFrom().IsValid() || det.GetImageBbox() == nil {
		return
	}
	bb := det.GetImageBbox()
	k := annKey{fr.GetEntityId(), citedComponent(fr), fr.GetFrom().AsTime().UnixNano()}
	a.frame(k)[e.GetId()] = annBox{
		label: e.GetLabel(), confidence: det.GetConfidence(),
		x: float64(bb.GetX()), y: float64(bb.GetY()), w: float64(bb.GetWidth()), h: float64(bb.GetHeight()),
		frameW: float64(bb.GetFrameWidth()), frameH: float64(bb.GetFrameHeight()),
	}
}

// take is Message, and forgets the sample: it is written once.
func (a *Annotations) take(entity, component string, fresh time.Time, width, height int) ([]byte, bool) {
	data, ok := a.Message(entity, component, fresh, width, height)
	delete(a.frames, annKey{entity, component, fresh.UnixNano()})
	return data, ok
}

// Message is the annotation of the sample of entity's component at fresh,
// its boxes scaled to a stream of width × height when known (0: as found).
// ok is false for a sample no detection cites.
func (a *Annotations) Message(entity, component string, fresh time.Time, width, height int) (data []byte, ok bool) {
	captured := fresh
	boxes, ok := a.frames[annKey{entity, component, fresh.UnixNano()}]
	if !ok {
		return nil, false
	}
	ids := make([]string, 0, len(boxes))
	for id := range boxes {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var b []byte
	b = protowire.AppendTag(b, 5, protowire.BytesType)
	b = protowire.AppendBytes(b, encTimestamp(captured))
	green := encColor(0, 1, 0, 1)
	for _, id := range ids {
		d := boxes[id]
		sx, sy := 1.0, 1.0
		if width > 0 && height > 0 && d.frameW > 0 && d.frameH > 0 {
			sx, sy = float64(width)/d.frameW, float64(height)/d.frameH
		}
		x0, y0, x1, y1 := d.x*sx, d.y*sy, (d.x+d.w)*sx, (d.y+d.h)*sy
		var p []byte
		p = protowire.AppendTag(p, 2, protowire.VarintType)
		p = protowire.AppendVarint(p, 2) // LINE_LOOP
		for _, pt := range [][2]float64{{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1}} {
			p = protowire.AppendTag(p, 3, protowire.BytesType)
			p = protowire.AppendBytes(p, encPoint(pt[0], pt[1]))
		}
		p = protowire.AppendTag(p, 4, protowire.BytesType)
		p = protowire.AppendBytes(p, green)
		p = appendDouble(p, 7, 2)
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, p)

		label := d.label
		if label == "" {
			label = id
		}
		if d.confidence > 0 {
			label = fmt.Sprintf("%s %d%%", label, int(math.Round(float64(d.confidence)*100)))
		}
		var t []byte
		t = protowire.AppendTag(t, 2, protowire.BytesType)
		t = protowire.AppendBytes(t, encPoint(x0, y0))
		t = protowire.AppendTag(t, 3, protowire.BytesType)
		t = protowire.AppendString(t, label)
		t = appendDouble(t, 4, 14)
		t = protowire.AppendTag(t, 5, protowire.BytesType)
		t = protowire.AppendBytes(t, green)
		t = protowire.AppendTag(t, 6, protowire.BytesType)
		t = protowire.AppendBytes(t, encColor(0, 0, 0, 0.6))
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendBytes(b, t)
	}
	return b, true
}

func appendDouble(b []byte, n protowire.Number, v float64) []byte {
	b = protowire.AppendTag(b, n, protowire.Fixed64Type)
	return protowire.AppendFixed64(b, math.Float64bits(v))
}

func encPoint(x, y float64) []byte { return appendDouble(appendDouble(nil, 1, x), 2, y) }

func encColor(r, g, b, a float64) []byte {
	return appendDouble(appendDouble(appendDouble(appendDouble(nil, 1, r), 2, g), 3, b), 4, a)
}

func encTimestamp(t time.Time) []byte {
	var b []byte
	if s := t.Unix(); s != 0 {
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(s)) //nolint:gosec // two's complement, as protobuf
	}
	if n := t.Nanosecond(); n != 0 {
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(n))
	}
	return b
}

// FrameSize is the picture size a recorded message says, when it says one:
// video keyframes by their SPS, images by their header.
func FrameSize(schemaName string, data []byte) (width, height int, ok bool) {
	switch schemaName {
	case videoSchema.Name:
		_, body, format, ok := parseFoxglove(true, data)
		if !ok || !videoKeyframe(format, body) {
			return 0, 0, false
		}
		for _, n := range annexb.Split(body) {
			if len(n) == 0 {
				continue
			}
			if format == "h264" && n[0]&0x1f == 7 {
				var sps h264.SPS
				if sps.Unmarshal(n) == nil {
					return sps.Width(), sps.Height(), true
				}
			}
			if format == "h265" && (n[0]>>1)&0x3f == 33 {
				var sps h265.SPS
				if sps.Unmarshal(n) == nil {
					return sps.Width(), sps.Height(), true
				}
			}
		}
		return 0, 0, false
	case imageSchema.Name:
		_, body, _, ok := parseFoxglove(false, data)
		if !ok {
			return 0, 0, false
		}
		ic, _, err := image.DecodeConfig(bytes.NewReader(body))
		if err != nil {
			return 0, 0, false
		}
		return ic.Width, ic.Height, true
	}
	return 0, 0, false
}
