package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func recordSample(t *testing.T, w *WorldServer, e *pb.Entity, component pb.EntityComponent, at time.Time) {
	t.Helper()
	e.Lifetime = &pb.Lifetime{Fresh: timestamppb.New(at)}
	data, err := history.SampleEvent(e, at)
	if err != nil {
		t.Fatal(err)
	}
	w.history.RecordSample(e, int32(component), at, data)
}

func getArtifact(t *testing.T, w *WorldServer, id, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/artifacts/"+id+query, nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	handleArtifactGet(w).ServeHTTP(rec, req)
	return rec
}

// An artifact located at recorded samples is served from the history as
// its content type asks: audio frames joined into a WAV file, mixed to
// one channel on request; a raw image as PNG. Once expired it is served
// only for a time it lived.
func TestStreamArtifact(t *testing.T) {
	w := recordingWorld(t, "testnode")
	t0 := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	// two frames of two channels of s16: channel 0 counts up, channel 1 is
	// its negative
	for f := range 2 {
		var data []byte
		for i := range 4 {
			v := int16(f*4 + i + 1)
			data = binary.LittleEndian.AppendUint16(data, uint16(v))
			data = binary.LittleEndian.AppendUint16(data, uint16(-v))
		}
		recordSample(t, w, &pb.Entity{Id: "mic", AudioFrame: &pb.AudioFrameComponent{Data: data}}, pb.EntityComponent_EntityComponentAudioFrame, t0.Add(time.Duration(f)*time.Second))
	}
	raw := []byte{255, 0, 0, 0, 255, 0} // 2×1 rgb8: red, green
	recordSample(t, w, &pb.Entity{Id: "spec", Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatRGB}}, Width: proto.Uint32(2), Height: proto.Uint32(1), Data: raw}},
		pb.EntityComponent_EntityComponentImage, t0)
	w.history.Flush()

	audio := &pb.AudioComponent{Encoding: &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{Format: pb.SampleFormat_SampleFormatS16}}, SampleRate: 8000, Channels: 2, ChannelNames: []string{"a", "b"}}
	loc := func(s string) []*pb.ArtifactLocation { return []*pb.ArtifactLocation{{Url: s}} }
	pushTo(t, w,
		&pb.Entity{Id: "ev.wav", Audio: audio, Artifact: &pb.ArtifactComponent{ContentType: "audio/wav",
			Location: loc(fmt.Sprintf("stream:mic/audio_frame?from=%s&until=%s", t0.Format(time.RFC3339Nano), t0.Add(time.Second).Format(time.RFC3339Nano)))}},
		// the microphone says what its audio is; an artifact that does
		// not is served as that
		&pb.Entity{Id: "mic", Audio: audio, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(t0.Add(-time.Second))}},
		&pb.Entity{Id: "ev.one", Artifact: &pb.ArtifactComponent{ContentType: "audio/wav",
			Location: loc(fmt.Sprintf("stream:mic/audio_frame?from=%d", t0.UnixNano()))}},
		&pb.Entity{Id: "ev.png", Artifact: &pb.ArtifactComponent{ContentType: "image/png",
			Location: loc(fmt.Sprintf("stream:spec/image?from=%d", t0.UnixNano()))}},
	)

	got := getArtifact(t, w, "ev.wav", "")
	body := got.Body.Bytes()
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "audio/wav" || string(body[:4]) != "RIFF" ||
		binary.LittleEndian.Uint16(body[22:]) != 2 || binary.LittleEndian.Uint32(body[24:]) != 8000 || len(body) != 44+2*4*2*2 {
		t.Fatalf("wav: %d %q, %d bytes %q", got.Code, got.Header().Get("Content-Type"), len(body), body)
	}
	if v := int16(binary.LittleEndian.Uint16(body[44+7*2*2:])); v != 8 { //nolint:gosec // a sample
		t.Errorf("the last frame's channel 0: %d", v)
	}

	// mixed: a and -a make silence; channel 0 alone is a
	got = getArtifact(t, w, "ev.wav", "?mix=mono")
	if b := got.Body.Bytes(); len(b) != 44+8*2 || binary.LittleEndian.Uint16(b[22:]) != 1 || binary.LittleEndian.Uint16(b[44:]) != 0 {
		t.Errorf("mono: %d bytes", len(b))
	}
	got = getArtifact(t, w, "ev.wav", "?channels=0")
	if b := got.Body.Bytes(); len(b) != 44+8*2 || int16(binary.LittleEndian.Uint16(b[44+2*7:])) != 8 { //nolint:gosec // a sample
		t.Errorf("channel 0: %d bytes", len(b))
	}

	// the one sample at from
	got = getArtifact(t, w, "ev.one", "")
	if got.Code != http.StatusOK || got.Body.Len() != 44+16 || got.Header().Get("Content-Type") != "audio/wav" {
		t.Errorf("one frame: %d %q, %d bytes", got.Code, got.Header().Get("Content-Type"), got.Body.Len())
	}

	got = getArtifact(t, w, "ev.png", "")
	img, err := png.Decode(bytes.NewReader(got.Body.Bytes()))
	if err != nil || got.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("png: %v %q", err, got.Header().Get("Content-Type"))
	}
	if r, g, _, _ := img.At(0, 0).RGBA(); r != 0xffff || g != 0 {
		t.Errorf("png pixel 0: %v", img.At(0, 0))
	}

	// expired: not served now, served for when it lived
	time.Sleep(20 * time.Millisecond)
	lived := time.Now()
	if _, err := w.ExpireEntity(context.Background(), connect.NewRequest(&pb.ExpireEntityRequest{Id: "ev.wav"})); err != nil {
		t.Fatal(err)
	}
	w.GC()
	w.history.Flush()
	if got := getArtifact(t, w, "ev.wav", ""); got.Code != http.StatusNotFound {
		t.Errorf("expired, now: %d", got.Code)
	}
	if got := getArtifact(t, w, "ev.wav", fmt.Sprintf("?at=%d", lived.UnixNano())); got.Code != http.StatusOK {
		t.Errorf("expired, at a time it lived: %d %q", got.Code, got.Body.String())
	}
	if got := getArtifact(t, w, "ev.wav", fmt.Sprintf("?at=%d", time.Now().UnixNano())); got.Code != http.StatusNotFound {
		t.Errorf("expired, at a time after: %d", got.Code)
	}
}

// PCM of any WebCodecs sample format is served interleaved, as WAV holds
// it: planar frames interleaved, each cut to its samples, the significant
// bits of a 24-bit sample left-aligned; mixed, at its full scale.
func TestAudioBodyPCM(t *testing.T) {
	// 2 channels of 24 bits in s32, planar, 4 slots of which 3 are signal
	wf := &pb.AudioComponent{SampleRate: 48000, Channels: 2, Encoding: &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{
		Format: pb.SampleFormat_SampleFormatS32Planar, ValidBits: proto.Uint32(24)}}}
	var data []byte
	for c := range 2 {
		for i := range 4 {
			v := int32(i + 1)
			if c == 1 {
				v = -(1 << 23) // full scale negative
			}
			data = binary.LittleEndian.AppendUint32(data, uint32(v)) //nolint:gosec // a sample
		}
	}
	frames := []*pb.Entity{{AudioFrame: &pb.AudioFrameComponent{Data: data, Samples: proto.Uint32(3)}}}
	body, mt, err := audioBody(wf, frames, url.Values{})
	if err != nil || mt != "audio/wav" {
		t.Fatal(mt, err)
	}
	le := binary.LittleEndian
	// WAVE_FORMAT_EXTENSIBLE: a 68-byte header, 32 bits of which 24 valid
	if len(body) != 68+3*2*4 || le.Uint16(body[20:]) != 0xFFFE || le.Uint16(body[34:]) != 32 || le.Uint16(body[38:]) != 24 {
		t.Fatalf("%d bytes: %x", len(body), body[:68])
	}
	pcm := body[68:]
	for i := range 3 {
		if a, b := int32(le.Uint32(pcm[8*i:])), int32(le.Uint32(pcm[8*i+4:])); a != int32(i+1)<<8 || b != -(1<<31) { //nolint:gosec // a sample
			t.Errorf("sample %d: %d %d", i, a, b)
		}
	}
	// channel 1 alone, mixed: full scale
	body, _, err = audioBody(wf, frames, url.Values{"channels": {"1"}})
	if err != nil || len(body) != 44+3*2 || int16(le.Uint16(body[44:])) != -32767 { //nolint:gosec // a sample
		t.Fatalf("channel 1: %v, %d bytes %x", err, len(body), body[44:])
	}

	// f32, interleaved: IEEE float (KSDATAFORMAT_SUBTYPE_IEEE_FLOAT)
	wf.Encoding = &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{Format: pb.SampleFormat_SampleFormatF32}}
	wf.Channels = 1
	f32 := le.AppendUint32(nil, math.Float32bits(0.5))
	body, _, err = audioBody(wf, []*pb.Entity{{AudioFrame: &pb.AudioFrameComponent{Data: f32}}}, url.Values{})
	if err != nil || le.Uint16(body[20:]) != 0xFFFE || body[44] != 3 || le.Uint16(body[34:]) != 32 || !bytes.Equal(body[68:], f32) {
		t.Fatalf("f32: %v %x", err, body)
	}
}

// A codec's packets are served joined where that is a file of the codec,
// and refused where it needs a container.
func TestAudioBodyCodec(t *testing.T) {
	codec := func(c string, desc []byte) *pb.AudioComponent {
		return &pb.AudioComponent{SampleRate: 48000, Channels: 1, Encoding: &pb.AudioComponent_Codec{Codec: &pb.AudioCodec{Codec: c, Description: desc}}}
	}
	frames := []*pb.Entity{{AudioFrame: &pb.AudioFrameComponent{Data: []byte("p1")}}, {AudioFrame: &pb.AudioFrameComponent{Data: []byte("p2")}}}
	if b, mt, err := audioBody(codec("mp3", nil), frames, url.Values{}); err != nil || mt != "audio/mpeg" || string(b) != "p1p2" {
		t.Errorf("mp3: %q %q %v", b, mt, err)
	}
	if b, mt, err := audioBody(codec("flac", []byte("fLaC....")), frames, url.Values{}); err != nil || mt != "audio/flac" || string(b) != "fLaC....p1p2" {
		t.Errorf("flac: %q %q %v", b, mt, err)
	}
	if _, _, err := audioBody(codec("opus", []byte("OpusHead")), frames, url.Values{}); err == nil {
		t.Error("opus packets joined are no file")
	}
	if _, _, err := audioBody(codec("mp3", nil), frames, url.Values{"mix": {"mono"}}); err == nil {
		t.Error("mp3 mixed")
	}
}

// Raw images of planar and four-byte formats become PNG.
func TestImageBodyRaw(t *testing.T) {
	// 2×2 I420 of limited range: luma 16 (black), 235 (white), 81, 145;
	// neutral chroma
	i420 := &pb.ImageComponent{Width: proto.Uint32(2), Height: proto.Uint32(2), Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatI420}},
		Data: []byte{16, 235, 81, 145, 128, 128}}
	b, mt, err := imageBody(i420)
	if err != nil || mt != "image/png" {
		t.Fatal(mt, err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if r0, _, _, _ := img.At(0, 0).RGBA(); r0 > 0x0100 {
		t.Errorf("black: %v", img.At(0, 0))
	}
	if r1, _, _, _ := img.At(1, 0).RGBA(); r1 < 0xfe00 {
		t.Errorf("white: %v", img.At(1, 0))
	}
	// 1×2 BGRX of a padded stride
	bgrx := &pb.ImageComponent{Width: proto.Uint32(1), Height: proto.Uint32(2), Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatBGRX, Strides: []uint32{8}}},
		Data: []byte{0, 0, 255, 0, 9, 9, 9, 9, 255, 0, 0, 0}}
	b, _, err = imageBody(bgrx)
	if err != nil {
		t.Fatal(err)
	}
	img, _ = png.Decode(bytes.NewReader(b))
	if r, _, bl, _ := img.At(0, 0).RGBA(); r != 0xffff || bl != 0 {
		t.Errorf("red: %v", img.At(0, 0))
	}
	if r, _, bl, _ := img.At(0, 1).RGBA(); r != 0 || bl != 0xffff {
		t.Errorf("blue: %v", img.At(0, 1))
	}
	// 2×2 NV12 whose planes are aligned apart: the UV plane at 8, after
	// padding; luma black, white / white, black
	nv12 := &pb.ImageComponent{Width: proto.Uint32(2), Height: proto.Uint32(2),
		Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatNV12, Offsets: []uint32{0, 8}}},
		Data:     []byte{16, 235, 235, 16, 0xEE, 0xEE, 0xEE, 0xEE, 128, 128}}
	b, _, err = imageBody(nv12)
	if err != nil {
		t.Fatal(err)
	}
	img, _ = png.Decode(bytes.NewReader(b))
	if r, g, bl, _ := img.At(1, 0).RGBA(); r < 0xfe00 || g < 0xfe00 || bl < 0xfe00 {
		t.Errorf("white, past the padding: %v", img.At(1, 0))
	}
	if r, _, _, _ := img.At(1, 1).RGBA(); r > 0x0100 {
		t.Errorf("black: %v", img.At(1, 1))
	}
	if _, _, err := imageBody(&pb.ImageComponent{Width: proto.Uint32(2), Height: proto.Uint32(2), Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatNV12, Offsets: []uint32{0, 9}}}, Data: make([]byte, 10)}); err == nil {
		t.Error("a plane past the data")
	}
	if _, _, err := imageBody(&pb.ImageComponent{Width: proto.Uint32(2), Height: proto.Uint32(2), Encoding: &pb.ImageComponent_Pixels{Pixels: &pb.ImagePixels{Format: pb.ImagePixelFormat_ImagePixelFormatRGB}}, Data: []byte{1}}); err == nil {
		t.Error("short data")
	}
}
