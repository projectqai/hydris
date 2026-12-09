package moxgo

import (
	"context"
	"encoding/binary"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aep/moxgo/pkg/audio"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TestBirdNETEndToEnd listens with the real birdnet model, embedded, to a
// recording written to a microphone entity as a microphone writes it: 48 kHz
// mono in 100 ms blocks. Needs ONNX Runtime, the birdnet model (pulled when
// missing, half a gigabyte) and a recording of a bird:
//
//	MOXGO_TEST_BIRD=path/to/blackbird.mp3 MOXGO_TEST_BIRD_LABEL="Common Blackbird"
func TestBirdNETEndToEnd(t *testing.T) {
	path, want := os.Getenv("MOXGO_TEST_BIRD"), os.Getenv("MOXGO_TEST_BIRD_LABEL")
	if path == "" {
		t.Skip("set MOXGO_TEST_BIRD (and MOXGO_TEST_BIRD_LABEL)")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	sound, err := audio.Decode(f, audio.Options{SampleRate: 48000})
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	startEngine(t)

	const mic = "e2e.birdmic"
	push(t, &pb.Entity{Id: mic, Audio: &pb.AudioComponent{Encoding: &pb.AudioComponent_Pcm{Pcm: &pb.AudioPcm{Format: pb.SampleFormat_SampleFormatS16}}, SampleRate: 48000, Channels: 1}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	go func() { _ = Run(ctx, slog.Default(), "") }()
	waitFor(t, 5*time.Second, func() bool {
		r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: serviceEntity})
		return err == nil && r.GetEntity().GetConfigurable() != nil
	})
	push(t, &pb.Entity{Id: serviceEntity, Config: cfgOf(t, map[string]any{"mode": "embedded"})})
	const pipe = "e2e.pipeline.birdnet"
	push(t, &pb.Entity{
		Id:     pipe,
		Device: &pb.DeviceComponent{Parent: proto.String(serviceEntity), Class: proto.String(pipelineClass)},
		Config: cfgOf(t, map[string]any{"model": "birdnet", "microphone": mic, "min_confidence": 0.3, "taxonomy": "bird"}),
	})
	// the pipeline listens once the model is ready
	waitFor(t, 8*time.Minute, func() bool {
		r, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: mic})
		for _, s := range r.GetEntity().GetStream().GetStreams() {
			if s.GetComponent() == pb.EntityComponent_EntityComponentAudioFrame && len(s.GetReaders()) > 0 {
				return true
			}
		}
		return err != nil && false
	})

	// the recording, then a second of silence to finish the last chunk
	samples := sound.Data
	samples = append(samples, make([]float32, 48000*5)...)
	at := time.Now().Add(-time.Duration(len(samples)/48) * time.Millisecond)
	start := time.Now()
	for i := 0; i+4800 <= len(samples); i += 4800 {
		b := make([]byte, 2*4800)
		for j, s := range samples[i : i+4800] {
			binary.LittleEndian.PutUint16(b[2*j:], uint16(int16(max(-1, min(1, s))*32767))) //nolint:gosec // in range
		}
		if _, err := streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{{
			Id: mic, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(at)},
			AudioFrame: &pb.AudioFrameComponent{Data: b},
		}}}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(100 * time.Millisecond)
	}

	var heard []*pb.Entity
	waitFor(t, 2*time.Minute, func() bool {
		r, err := world.ListEntities(ctx, &pb.ListEntitiesRequest{})
		if err != nil {
			return false
		}
		heard = heard[:0]
		for _, e := range r.GetEntities() {
			if strings.HasPrefix(e.GetId(), mic+"~moxgo~") && e.GetDetection() != nil {
				heard = append(heard, e)
			}
		}
		return len(heard) > 0 && (want == "" || hasLabel(heard, want))
	})
	for _, e := range heard {
		t.Logf("heard %s (%.2f) in %v", e.GetLabel(), e.GetDetection().GetConfidence(), e.GetDetection().GetFrame().GetFrom().AsTime().Sub(at))
	}
	t.Logf("%.1f s of sound heard in %v", float64(len(samples))/48000, time.Since(start).Round(time.Millisecond))
	r, _ := world.GetEntity(ctx, &pb.GetEntityRequest{Id: pipe})
	t.Logf("pipeline: %s %s", r.GetEntity().GetDevice().GetState(), r.GetEntity().GetDevice().GetError())
}

func hasLabel(es []*pb.Entity, label string) bool {
	for _, e := range es {
		if e.GetLabel() == label {
			return true
		}
	}
	return false
}
