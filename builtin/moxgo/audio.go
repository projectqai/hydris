package moxgo

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The pipeline of a model that hears (an audio input, such as birdnet):
// it listens to a microphone, an entity with a AudioComponent of 16-bit
// PCM, by reading its audio_frame samples (which is what makes the
// microphone open), and runs the model on each stretch of sound as long as
// the model hears at once (its chunk), one after the other.
//
// What the model hears is a detection entity per label,
// <microphone>~moxgo~<label>: the same entity while the label is heard
// again, which lasts audioKeep chunks after the last time. It cites the
// stretch of the audio it was heard in (DetectionComponent.frame with
// from and until), with the model's score as confidence. It is classified
// as the pipeline's taxonomy setting says (taxonomyOf), and with tracking on
// one classified is a track, as objects followed on a camera.

const (
	// how many audio frames the engine queues for the pipeline while
	// the model runs: a minute of 100 ms blocks
	audioQueue = 600
	// a gap in the sound longer than this starts the stretch anew
	audioMaxGap = 250 * time.Millisecond
	// how many chunks a label stays after it was last heard
	audioKeep = 2
	// the chunk of an audio model that does not say
	defaultChunk = 3.0
)

// claimMicrophone finds the microphone to listen to and claims it.
func (d *pipeline) claimMicrophone(ctx context.Context) (*pb.Entity, error) {
	if d.cfg.Microphone != "" {
		resp, err := d.world.GetEntity(ctx, &pb.GetEntityRequest{Id: d.cfg.Microphone})
		if err != nil {
			return nil, fmt.Errorf("microphone %q: %w", d.cfg.Microphone, err)
		}
		if err := pcmS16(resp.GetEntity().GetAudio()); err != nil {
			return nil, fmt.Errorf("microphone %q: %w", d.cfg.Microphone, err)
		}
		if err := d.claims.claim(d.cfg.Microphone, d.id); err != nil {
			return nil, err
		}
		return resp.GetEntity(), nil
	}
	mics, err := d.world.ListEntities(ctx, &pb.ListEntitiesRequest{Filter: &pb.EntityFilter{
		Component: []uint32{uint32(pb.EntityComponent_EntityComponentAudio)},
	}})
	if err != nil {
		return nil, fmt.Errorf("list microphones: %w", err)
	}
	reserved := map[string]bool{}
	svc := serviceEntity
	siblings, err := d.world.ListEntities(ctx, &pb.ListEntitiesRequest{Filter: &pb.EntityFilter{
		Device: &pb.DeviceFilter{Parent: &svc},
	}})
	if err != nil {
		return nil, fmt.Errorf("list pipelines: %w", err)
	}
	for _, s := range siblings.GetEntities() {
		if s.GetId() == d.id {
			continue
		}
		if c := strings.TrimSpace(s.GetConfig().GetValue().GetFields()["microphone"].GetStringValue()); c != "" {
			reserved[c] = true
		}
	}
	mic, err := d.claims.pick(d.id, mics.GetEntities(), reserved, func(e *pb.Entity) bool {
		return pcmS16(e.GetAudio()) == nil
	})
	if err != nil {
		return nil, fmt.Errorf("no microphone without a moxgo pipeline (of %d with audio)", len(mics.GetEntities()))
	}
	return mic, nil
}

// pcmS16 says why audio is not one the pipeline can hear.
func pcmS16(w *pb.AudioComponent) error {
	if w == nil {
		return errors.New("has no audio")
	}
	if p := w.GetPcm(); p.GetFormat() != pb.SampleFormat_SampleFormatS16 || (p.ValidBits != nil && p.GetValidBits() != 16) {
		return fmt.Errorf("audio is %v, not 16-bit interleaved PCM", w.GetEncoding())
	}
	if w.GetSampleRate() == 0 || w.GetChannels() == 0 {
		return errors.New("audio has no sample rate or channels")
	}
	return nil
}

func (d *pipeline) runAudio(ctx context.Context, ready func(), model string, in modelInput) error {
	mic, err := d.claimMicrophone(ctx)
	if err != nil {
		return err
	}
	defer d.claims.release(mic.GetId(), d.id)
	chunk := in.Chunk
	if chunk <= 0 {
		chunk = defaultChunk
	}
	logger := d.logger.With("microphone", mic.GetId())
	logger.Info("moxgo audio pipeline running", "model", d.cfg.Model, "chunk", chunk)

	rd, err := d.streams.OpenRead(ctx, &pb.OpenStream{
		Read:         []*pb.StreamScope{{EntityId: mic.GetId(), Component: pb.EntityComponent_EntityComponentAudioFrame}},
		SkipRetained: proto.Bool(true),
		Buffer:       proto.Uint32(audioQueue),
	})
	if err != nil {
		return fmt.Errorf("listen to %q: %w", mic.GetId(), err)
	}
	ready()

	l := &listener{
		d: d, model: model, mic: mic.GetId(), chunk: chunk,
		audio: mic.GetAudio(), published: map[string]bool{},
		taxonomy: taxonomyOf(d.cfg.Taxonomy),
	}
	defer l.expireAll()
	for {
		resp, err := rd.Recv()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("listen to %q: %w", mic.GetId(), err)
		}
		v := resp.GetValues()
		if v.GetMissed() > 0 {
			// fell behind: what is left does not join what was heard
			logger.Warn("moxgo audio pipeline fell behind", "missed", v.GetMissed())
			l.reset()
		}
		for _, e := range v.GetValues() {
			if f := e.GetAudioFrame(); f != nil && e.GetLifetime().GetFresh().IsValid() {
				pcm := f.GetData()
				// the rest of a short frame is padding
				if f.Samples != nil {
					pcm = pcm[:min(len(pcm), int(f.GetSamples())*2*int(l.audio.GetChannels()))]
				}
				if err := l.hear(ctx, pcm, e.GetLifetime().GetFresh().AsTime()); err != nil {
					return err
				}
			}
		}
	}
}

// listener gathers the sound of a microphone into chunks for the model.
type listener struct {
	d        *pipeline
	model    string
	mic      string
	chunk    float64 // seconds
	audio    *pb.AudioComponent
	taxonomy func(label string) *pb.ClassificationTaxonomy

	samples []int16   // mono, at the audio's rate
	start   time.Time // of samples[0]
	next    time.Time // of the sample after the last

	published map[string]bool
	reported  bool // the device state, once the model has run
	checked   time.Time
}

func (l *listener) reset() { l.samples = l.samples[:0] }

func (l *listener) rate() int { return int(l.audio.GetSampleRate()) }

// refresh reads the audio again, now and then: its rate and channels
// may change, and the frames say nothing of them.
func (l *listener) refresh(ctx context.Context) {
	if time.Since(l.checked) < 5*time.Second {
		return
	}
	l.checked = time.Now()
	resp, err := l.d.world.GetEntity(ctx, &pb.GetEntityRequest{Id: l.mic})
	if err != nil || pcmS16(resp.GetEntity().GetAudio()) != nil {
		return
	}
	w := resp.GetEntity().GetAudio()
	if w.GetSampleRate() != l.audio.GetSampleRate() || w.GetChannels() != l.audio.GetChannels() {
		l.reset()
	}
	l.audio = w
}

// hear takes a frame of PCM whose first sample is at at, and runs the model
// on each chunk it completes.
func (l *listener) hear(ctx context.Context, pcm []byte, at time.Time) error {
	if len(l.samples) == 0 {
		l.refresh(ctx)
	}
	ch := int(l.audio.GetChannels())
	n := len(pcm) / (2 * ch)
	if n == 0 {
		return nil
	}
	if len(l.samples) > 0 {
		if gap := at.Sub(l.next); gap > audioMaxGap || gap < -audioMaxGap {
			l.reset()
		}
	}
	if len(l.samples) == 0 {
		l.start = at
	}
	// the channels mixed down to one
	for i := range n {
		sum := 0
		for c := range ch {
			sum += int(int16(binary.LittleEndian.Uint16(pcm[2*(i*ch+c):]))) //nolint:gosec // two bytes
		}
		l.samples = append(l.samples, int16(sum/ch)) //nolint:gosec // a mean of int16
	}
	l.next = at.Add(time.Duration(float64(n) / float64(l.rate()) * float64(time.Second)))

	need := int(l.chunk * float64(l.rate()))
	for len(l.samples) >= need {
		start := l.start
		end := start.Add(time.Duration(l.chunk * float64(time.Second)))
		if err := l.analyze(ctx, l.samples[:need], start, end); err != nil {
			return err
		}
		l.samples = append(l.samples[:0], l.samples[need:]...)
		l.start = end
	}
	return nil
}

func (l *listener) analyze(ctx context.Context, samples []int16, start, end time.Time) error {
	// digital silence (a muted input, or one Android keeps from the app)
	// has nothing to hear, and can make a model score NaN
	if !slices.ContainsFunc(samples, func(s int16) bool { return s != 0 }) {
		return nil
	}
	got, _, err := l.d.backend.classify(ctx, l.model, wav(samples, l.rate()))
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("moxgo %s: %w", l.d.cfg.Model, err)
	}
	if !l.reported {
		l.reported = l.d.reportProvider(ctx, l.model)
	}
	until := end.Add(time.Duration(audioKeep * l.chunk * float64(time.Second)))
	var changes []*pb.Entity
	for _, c := range got {
		// written so that a NaN score is not kept either
		if !(c.Score >= l.d.cfg.MinConfidence) || math.IsInf(float64(c.Score), 0) || c.Label == "" {
			continue
		}
		if l.d.cfg.Labels != nil && !l.d.cfg.Labels[strings.ToLower(c.Label)] {
			continue
		}
		id := l.mic + "~moxgo~" + slug(c.Label)
		e := &pb.Entity{
			Id:         id,
			Label:      proto.String(c.Label),
			Controller: &pb.Controller{Id: proto.String(controllerName)},
			Lifetime:   &pb.Lifetime{Fresh: timestamppb.New(start), Until: timestamppb.New(until)},
			Detection: &pb.DetectionComponent{
				DetectorEntityId: proto.String(l.mic),
				Confidence:       proto.Float32(c.Score),
				Frame: &pb.Reference{
					EntityId:  l.mic,
					Component: pb.EntityComponent_EntityComponentAudioFrame.Enum(),
					From:      timestamppb.New(start),
					Until:     timestamppb.New(end),
				},
			},
		}
		if tax := l.taxonomy(c.Label); tax != nil {
			e.Classification = &pb.ClassificationComponent{Taxonomy: []*pb.ClassificationTaxonomy{tax}}
			if l.d.cfg.Tracking {
				e.Track = &pb.TrackComponent{Tracker: proto.String(l.d.id), Confidence: proto.Float32(c.Score)}
			}
		}
		changes = append(changes, e)
		l.published[id] = true
	}
	if len(changes) == 0 {
		return nil
	}
	if _, err := l.d.world.Push(ctx, &pb.EntityChangeRequest{Changes: changes}); err != nil && ctx.Err() == nil {
		l.d.logger.Warn("moxgo audio pipeline: push detections", "error", err)
	}
	return nil
}

// expireAll removes what the pipeline heard, when it stops.
func (l *listener) expireAll() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for id := range l.published {
		_, _ = l.d.world.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: id})
	}
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// slug is a label as part of an entity id: "Common Blackbird" is
// common-blackbird.
func slug(label string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(label), "-"), "-")
}

// wav is mono 16-bit PCM samples at rate as a WAV file, which moxgo
// decodes and resamples to the model's rate.
func wav(samples []int16, rate int) []byte {
	data := len(samples) * 2
	b := make([]byte, 44+data)
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+data)) //nolint:gosec // a chunk of seconds
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)              // PCM
	binary.LittleEndian.PutUint16(b[22:], 1)              // mono
	binary.LittleEndian.PutUint32(b[24:], uint32(rate))   //nolint:gosec // a sample rate
	binary.LittleEndian.PutUint32(b[28:], uint32(rate*2)) //nolint:gosec // a byte rate
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(data)) //nolint:gosec // a chunk of seconds
	for i, s := range samples {
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(s)) //nolint:gosec // two's complement
	}
	return b
}
