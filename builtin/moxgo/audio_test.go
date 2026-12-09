package moxgo

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// pcmBlock is n samples of a tone, 16-bit little endian.
func pcmBlock(n int, phase *float64) []byte {
	b := make([]byte, 2*n)
	for i := range n {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(int16(8000*math.Sin(*phase)))) //nolint:gosec // in range
		*phase += 2 * math.Pi * 440 / 16000
	}
	return b
}

// TestAudioPipelineEndToEnd runs a pipeline of an audio model against a fake
// moxgo server: it listens to the microphone it is given, sends the model
// clips as long as its chunk, as WAV, and writes what it heard as a
// detection per label citing the stretch of sound.
func TestAudioPipelineEndToEnd(t *testing.T) {
	startEngine(t)

	var clips atomic.Int32
	var badClip atomic.Value
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/List"):
			_, _ = w.Write([]byte(`{"models":[{"name":"birdnet","inputs":[{"name":"input","type":"audio","params":{"sample_rate":"32000","chunk":"1"}}]}]}`))
		case strings.HasSuffix(r.URL.Path, "/Predict"):
			var req predictRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			// a second of 16 kHz mono as WAV
			if len(req.Inputs) != 1 || len(req.Inputs[0].FileBytes) != 44+16000*2 || string(req.Inputs[0].FileBytes[:4]) != "RIFF" {
				badClip.Store(true)
			}
			clips.Add(1)
			_, _ = w.Write([]byte(`{"inferenceTimeMs":3,"outputs":[{"name":"predictions","classifications":{"items":[
				{"label":"Common Blackbird","classId":7,"score":0.8},{"label":"Dog","classId":9,"score":0.1}]}}]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer fake.Close()

	const mic = "e2e.mic"
	push(t, &pb.Entity{Id: mic, Audio: &pb.AudioComponent{Encoding: &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{Format: pb.SampleFormat_SampleFormatS16}}, SampleRate: 16000, Channels: 1}})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Run(ctx, slog.Default(), "") }()
	waitFor(t, 5*time.Second, func() bool {
		r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: serviceEntity})
		return err == nil && r.GetEntity().GetConfigurable() != nil
	})
	push(t, &pb.Entity{Id: serviceEntity, Config: cfgOf(t, map[string]any{"mode": "server", "url": fake.URL})})
	push(t, &pb.Entity{
		Id:     "e2e.pipeline.audio",
		Device: &pb.DeviceComponent{Parent: proto.String(serviceEntity), Class: proto.String(pipelineClass)},
		Config: cfgOf(t, map[string]any{"model": "birdnet", "microphone": mic, "taxonomy": "bird"}),
	})

	// sound, in 100 ms blocks, until something is heard: the pipeline
	// listens from some point after it started
	id := mic + "~moxgo~common-blackbird"
	at := time.Unix(1700000000, 0)
	phase := 0.0
	var det *pb.Entity
	deadline := time.Now().Add(15 * time.Second)
	for det == nil {
		if time.Now().After(deadline) {
			t.Fatalf("nothing heard (%d clips)", clips.Load())
		}
		if _, err := streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{{
			Id: mic, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(at)},
			AudioFrame: &pb.AudioFrameComponent{Data: pcmBlock(1600, &phase)},
		}}}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(100 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
		if r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: id}); err == nil && r.GetEntity().GetDetection() != nil {
			det = r.GetEntity()
		}
	}
	if badClip.Load() != nil {
		t.Error("a clip was not a second of 16 kHz WAV")
	}
	d := det.GetDetection()
	f := d.GetFrame()
	if det.GetLabel() != "Common Blackbird" || d.GetConfidence() != 0.8 || d.GetDetectorEntityId() != mic {
		t.Fatalf("detection %v", det)
	}
	if f.GetEntityId() != mic || f.GetComponent() != pb.EntityComponent_EntityComponentAudioFrame ||
		f.GetUntil().AsTime().Sub(f.GetFrom().AsTime()) != time.Second {
		t.Errorf("cites %v, want a second of %s's audio", f, mic)
	}
	if det.GetClassification().GetTaxonomy()[0].GetAnimal().GetAir().GetBird() == nil || det.GetTrack().GetTracker() != "e2e.pipeline.audio" {
		t.Errorf("not a bird tracked by the pipeline: %v", det)
	}
	if det.GetLifetime().GetUntil().AsTime().Sub(f.GetUntil().AsTime()) != audioKeep*time.Second {
		t.Errorf("kept until %v, heard until %v", det.GetLifetime().GetUntil().AsTime(), f.GetUntil().AsTime())
	}
	// the 0.1 dog is below the default confidence
	if r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: mic + "~moxgo~dog"}); err == nil && r.GetEntity().GetDetection() != nil {
		t.Errorf("unwanted detection %v", r.GetEntity())
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Common Blackbird": "common-blackbird", "Dog (Domestic type)": "dog-domestic-type", "Gundlach's Hawk": "gundlach-s-hawk"} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// a model's NaN scores are not taken for confidence, and silence is not
// even sent
func TestAudioIgnoresNaNAndSilence(t *testing.T) {
	sent := 0
	be := &fakeClassifier{answer: func() []classification {
		sent++
		return []classification{{Label: "Blue Jay", Score: float32(math.NaN())}, {Label: "Robin", Score: 0.9}}
	}}
	pushed := &recordingWorld{}
	l := &listener{d: &pipeline{backend: be, world: pushed, cfg: config{MinConfidence: 0.4}}, mic: "m", chunk: 1, taxonomy: taxonomyOf(""),
		audio: &pb.AudioComponent{SampleRate: 10, Channels: 1}, published: map[string]bool{}}
	start := time.Unix(100, 0)
	if err := l.analyze(context.Background(), make([]int16, 10), start, start.Add(time.Second)); err != nil || sent != 0 {
		t.Fatalf("silence was sent (%d, %v)", sent, err)
	}
	if err := l.analyze(context.Background(), []int16{0, 1, 0}, start, start.Add(time.Second)); err != nil || sent != 1 {
		t.Fatalf("sound not sent (%d, %v)", sent, err)
	}
	if len(pushed.changes) != 1 || pushed.changes[0].GetLabel() != "Robin" {
		t.Errorf("pushed %v, want only the robin", pushed.changes)
	}
}

type fakeClassifier struct {
	backend
	answer func() []classification
}

func (f *fakeClassifier) classify(context.Context, string, []byte) ([]classification, float64, error) {
	return f.answer(), 1, nil
}

func (f *fakeClassifier) provider(context.Context, string) (string, error) { return "", nil }

type recordingWorld struct {
	pb.WorldServiceClient
	changes []*pb.Entity
}

func (w *recordingWorld) Push(_ context.Context, r *pb.EntityChangeRequest, _ ...grpc.CallOption) (*pb.EntityChangeResponse, error) {
	w.changes = append(w.changes, r.GetChanges()...)
	return &pb.EntityChangeResponse{}, nil
}
