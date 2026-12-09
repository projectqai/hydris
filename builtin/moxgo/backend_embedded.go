// The embedded backend loads the ONNX Runtime shared library into hydris.
// Every hydris build is dynamically linked (gaal loads codecs the same
// way), so it is always there.

package moxgo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	goimage "github.com/aep/moxgo/pkg/image"
	"github.com/aep/moxgo/pkg/local"
	"github.com/aep/moxgo/pkg/onnx"
	gomaxv1 "github.com/aep/moxgo/pkg/proto/gomax/v1"
	"github.com/aep/moxgo/pkg/registry"
	"github.com/aep/moxgo/pkg/server"
	pb "github.com/projectqai/proto/go"
)

// embeddedAvailable: this build can run moxgo inside hydris.
const embeddedAvailable = true

func newEmbedded(c embeddedConfig) (backend, error) {
	return &embeddedBackend{embeddedConfig: c}, nil
}

// embeddedBackend runs moxgo inside hydris. The ONNX runtime is loaded on
// first use, so that a node without one is only bothered when a pipeline
// actually runs.
type embeddedBackend struct {
	embeddedConfig

	// mu guards loading and closing; inference holds it for reading so that
	// close waits for calls in flight.
	mu     sync.RWMutex
	srv    *server.Server
	rt     *onnx.Runtime
	closed bool
	// artifact models loaded, by model name: the sha256 they were loaded at
	loaded map[string]string
	// owned are the per-owner copies of models (see model), and runs
	// numbers them
	owned map[string]bool
	runs  int
}

func (b *embeddedBackend) load() (*server.Server, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, errors.New("moxgo stopped")
	}
	if b.srv != nil {
		return b.srv, nil
	}
	opts := local.Options{LibPath: b.libPath, Warnings: logWriter{b.logger}}
	if b.libPath == "" {
		if dir := bundleDir(); dir != "" {
			b.logger.Info("moxgo runtime rules", "bundle", dir, "facts", fmt.Sprint(registry.DetectFacts()))
			opts.Runtime = &local.RuntimeOptions{
				Bundled:  registry.Layout{Root: dir, Flat: true},
				Progress: downloadLog(b.logger),
			}
		}
	}
	srv, rt, err := local.New(opts)
	if err != nil && opts.Runtime != nil {
		// nothing usable bundled here: the system's ONNX Runtime, if any
		b.logger.Info("no bundled ONNX Runtime, trying the system's", "dir", opts.Runtime.Bundled.Root, "error", err)
		opts.Runtime = nil
		srv, rt, err = local.New(opts)
	}
	if err != nil {
		return nil, fmt.Errorf("embedded moxgo: %w (install ONNX Runtime, set its library path on moxgo.service, or use mode server)", err)
	}
	b.srv, b.rt = srv, rt
	b.logger.Info("embedded moxgo loaded", "onnxruntime", rt.VersionString())
	return srv, nil
}

func (b *embeddedBackend) model(ctx context.Context, ref, owner string) (string, error) {
	srv, err := b.load()
	if err != nil {
		return "", err
	}
	base, err := b.baseModel(ctx, srv, ref)
	if err != nil {
		return "", err
	}
	return b.own(srv, base, owner)
}

// own registers a copy of model base for owner, so that owner's inference
// runs on a session of its own: moxgo keeps one instance (one ONNX Runtime
// session) per model name, and the CUDA provider faults when two pipelines
// run one session at once. The copy is named for this call, not only for
// owner: a restarted pipeline's new run can start before its old one has
// stopped, and stopping an instance under inference in flight is not safe.
// sam3 stays shared: it serializes its runs, and a copy takes GBs of VRAM.
func (b *embeddedBackend) own(srv *server.Server, base, owner string) (string, error) {
	if owner == "" {
		return base, nil
	}
	name := server.ModelName(base)
	var cfg *server.ModelConfig
	for _, m := range srv.Models() {
		if m.Name == name {
			cfg = m
		}
	}
	if cfg == nil {
		return "", fmt.Errorf("moxgo: no model %q", base)
	}
	if cfg.Pipeline != "" {
		return base, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return "", errors.New("moxgo stopped")
	}
	b.runs++
	c := *cfg
	c.Name = fmt.Sprintf("%s@%s#%d", name, owner, b.runs)
	c.Inputs = make(map[string]*server.InputConfig, len(cfg.Inputs))
	for k, v := range cfg.Inputs {
		in := *v
		c.Inputs[k] = &in
	}
	c.Outputs = make(map[string]*server.OutputConfig, len(cfg.Outputs))
	for k, v := range cfg.Outputs {
		out := *v
		c.Outputs[k] = &out
	}
	c.InputList, c.OutputList = nil, nil
	if err := srv.AddModel(&c); err != nil {
		return "", fmt.Errorf("model %q for %s: %w", base, owner, err)
	}
	if b.owned == nil {
		b.owned = map[string]bool{}
	}
	b.owned[c.Name] = true
	return c.Name, nil
}

func (b *embeddedBackend) release(model string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.owned[model] {
		return
	}
	delete(b.owned, model)
	if b.srv != nil {
		_ = b.srv.Manager().Rm(model) // not running if it never ran
	}
}

// baseModel makes ref ready and returns its moxgo name.
func (b *embeddedBackend) baseModel(ctx context.Context, srv *server.Server, ref string) (string, error) {
	if id, ok := strings.CutPrefix(ref, ArtifactScheme); ok {
		return b.artifactModel(ctx, srv, id)
	}
	for _, m := range srv.Models() {
		if m.Name == server.ModelName(ref) {
			return ref, nil
		}
	}
	// not here yet: pull it from moxgo's registry, as `moxgo pull` would
	b.logger.Info("pulling moxgo model", "model", ref)
	cfg, err := local.Pull(ref, nil)
	if err != nil {
		return "", fmt.Errorf("pull model %q: %w", ref, err)
	}
	if err := srv.AddModel(cfg); err != nil {
		return "", err
	}
	return ref, nil
}

func (b *embeddedBackend) artifactModel(ctx context.Context, srv *server.Server, id string) (string, error) {
	dir, sha, err := fetchArtifactModel(ctx, b.world, b.openBlob, b.cacheDir, id)
	if err != nil {
		return "", err
	}
	name := "artifact:" + id
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.loaded == nil {
		b.loaded = map[string]string{}
	}
	if have, ok := b.loaded[name]; ok && have == sha && sha != "" {
		return name, nil
	}
	cfg, err := registry.LoadDir(name, dir)
	if err != nil {
		return "", fmt.Errorf("artifact %s: %w", id, err)
	}
	if err := srv.AddModel(cfg); err != nil {
		return "", fmt.Errorf("artifact %s: %w", id, err)
	}
	b.loaded[name] = sha
	b.logger.Info("loaded model from artifact", "artifact", id, "sha256", sha)
	return name, nil
}

func (b *embeddedBackend) rawFrames() bool { return true }

// warm opens model's ONNX Runtime session, which moxgo runs once on zeros
// as it opens (its warmup), so that the first detection only infers.
func (b *embeddedBackend) warm(_ context.Context, model string) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed || b.srv == nil {
		return errors.New("moxgo stopped")
	}
	_, err := b.srv.Manager().GetOrRun(model)
	return err
}

func (b *embeddedBackend) detect(ctx context.Context, model string, prompts []string, frame *pb.GrabFrameResponse) ([]detection, float64, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed || b.srv == nil {
		return nil, 0, errors.New("moxgo stopped")
	}
	inst, err := b.srv.Manager().GetOrRun(model)
	if err != nil {
		return nil, 0, err
	}
	// a decoded frame for a detector: read in place, no protobuf round
	// trip (Instance.Detect); a model Detect does not run takes the way
	// below
	if planes, ok := framePlanes(frame); ok && len(prompts) == 0 {
		start := time.Now()
		dets, err := inst.Detect(ctx, &planes, nil)
		if err == nil {
			out := make([]detection, len(dets))
			for i, d := range dets {
				out[i] = detection{Label: d.Label, ClassID: d.ClassID, Confidence: d.Confidence, X1: d.X1, Y1: d.Y1, X2: d.X2, Y2: d.Y2}
			}
			return out, float64(time.Since(start).Microseconds()) / 1000, nil
		}
		if !errors.Is(err, server.ErrNotDetector) {
			return nil, 0, err
		}
	}
	image := &gomaxv1.Input{Name: "image", Data: &gomaxv1.Input_FileBytes{FileBytes: frame.GetJpeg()}}
	if yc := frame.GetYcbcr420(); yc != nil {
		image.Data = &gomaxv1.Input_Ycbcr{Ycbcr: &gomaxv1.YCbCrImage{
			Width: frame.GetWidth(), Height: frame.GetHeight(), Y: yc.GetY(), Cb: yc.GetCb(), Cr: yc.GetCr(),
		}}
	}
	inputs := []*gomaxv1.Input{image}
	if len(prompts) > 0 {
		inputs = append(inputs, &gomaxv1.Input{Name: "prompt", Data: &gomaxv1.Input_FileBytes{FileBytes: []byte(strings.Join(prompts, ","))}})
	}
	resp, err := inst.PredictContext(ctx, inputs)
	if err != nil {
		return nil, 0, err
	}
	return fromOutputs(model, resp.GetOutputs(), resp.GetInferenceTimeMs())
}

// framePlanes views a grabbed frame's 4:2:0 planes, packed without row
// padding (as GrabFrame sends them), as moxgo reads a picture; false for a
// JPEG frame or planes too short for its size.
func framePlanes(frame *pb.GrabFrameResponse) (goimage.Planes, bool) {
	yc := frame.GetYcbcr420()
	w, h := int(frame.GetWidth()), int(frame.GetHeight())
	cw, ch := (w+1)/2, (h+1)/2
	if yc == nil || w <= 0 || h <= 0 || len(yc.GetY()) < w*h || len(yc.GetCb()) < cw*ch || len(yc.GetCr()) < cw*ch {
		return goimage.Planes{}, false
	}
	return goimage.Planes{Width: w, Height: h, Y: yc.GetY(), YStride: w, U: yc.GetCb(), V: yc.GetCr(), UVStride: cw}, true
}

func (b *embeddedBackend) input(_ context.Context, model string) (modelInput, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed || b.srv == nil {
		return modelInput{}, errors.New("moxgo stopped")
	}
	name := server.ModelName(model)
	for _, m := range b.srv.Models() {
		if m.Name != name || len(m.InputList) == 0 {
			continue
		}
		in := m.InputList[0]
		return modelInput{Type: in.Type, SampleRate: in.SampleRate, Chunk: in.Chunk, Width: in.Width}, nil
	}
	return modelInput{}, fmt.Errorf("moxgo: no model %q", model)
}

func (b *embeddedBackend) classify(ctx context.Context, model string, clip []byte) ([]classification, float64, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed || b.srv == nil {
		return nil, 0, errors.New("moxgo stopped")
	}
	inst, err := b.srv.Manager().GetOrRun(model)
	if err != nil {
		return nil, 0, err
	}
	resp, err := inst.PredictContext(ctx, []*gomaxv1.Input{{Name: "audio", Data: &gomaxv1.Input_FileBytes{FileBytes: clip}}})
	if err != nil {
		return nil, 0, err
	}
	var out []classification
	has := false
	for _, o := range resp.GetOutputs() {
		cs := o.GetClassifications()
		if cs == nil {
			continue
		}
		has = true
		for _, c := range cs.GetItems() {
			out = append(out, classification{Label: c.GetLabel(), ClassID: c.GetClassId(), Score: c.GetScore()})
		}
	}
	if !has {
		return nil, 0, fmt.Errorf("moxgo: model %q has no classification output", model)
	}
	return out, resp.GetInferenceTimeMs(), nil
}

func (b *embeddedBackend) provider(_ context.Context, model string) (string, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed || b.srv == nil {
		return "", errors.New("moxgo stopped")
	}
	name := server.ModelName(model)
	for _, inst := range b.srv.Manager().List() {
		if inst.Name == name {
			return inst.ActiveEP, nil
		}
	}
	return "", nil
}

func fromOutputs(model string, outputs []*gomaxv1.OutputResult, ms float64) ([]detection, float64, error) {
	var out []detection
	has := false
	for _, o := range outputs {
		dets := o.GetDetections()
		if dets == nil {
			continue
		}
		has = true
		for _, d := range dets.GetItems() {
			det := detection{
				Label: d.GetLabel(), ClassID: d.GetClassId(), Confidence: d.GetConfidence(),
				X1: d.GetX1(), Y1: d.GetY1(), X2: d.GetX2(), Y2: d.GetY2(),
			}
			if m := d.GetMask(); m != nil {
				det.Mask = &mask{X: m.GetX(), Y: m.GetY(), Width: m.GetWidth(), Height: m.GetHeight(), Bits: m.GetBits()}
			}
			out = append(out, det)
		}
	}
	if !has {
		return nil, 0, fmt.Errorf("moxgo: model %q has no detection output", model)
	}
	return out, ms, nil
}

func (b *embeddedBackend) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.srv != nil {
		b.srv.Shutdown()
		b.rt.Close()
		b.srv, b.rt = nil, nil
	}
}

// logWriter turns moxgo's warning lines into log records.
type logWriter struct{ l *slog.Logger }

func (w logWriter) Write(p []byte) (int, error) {
	if s := strings.TrimSpace(string(p)); s != "" {
		w.l.Warn("moxgo: " + s)
	}
	return len(p), nil
}

// bundleDir is where the build put the runtime packages moxgo's rules pick
// from (see the Makefile's moxgo runtime bundle), "" if it cannot tell:
// on Android the app's native library directory, which holds the
// extracted libraries of the APK, found as the one hydris itself was
// loaded from; on macOS the app bundle's Frameworks; elsewhere the
// executable's directory.
func bundleDir() string {
	if runtime.GOOS == "android" {
		return loadedFrom("libgojni.so")
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	dir := filepath.Dir(exe)
	if runtime.GOOS == "darwin" {
		if fw := filepath.Join(dir, "..", "Frameworks"); isDir(fw) {
			return filepath.Clean(fw)
		}
	}
	return dir
}

// loadedFrom is the directory the loaded shared library name was mapped
// from, per /proc/self/maps.
func loadedFrom(name string) string {
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(maps), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		if path := fields[len(fields)-1]; filepath.Base(path) == name && !strings.Contains(path, "!/") {
			return filepath.Dir(path)
		}
	}
	return ""
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// downloadLog logs the start and end of each runtime package download
// (Qualcomm's QNN runtime, on Snapdragon phones' first model run).
func downloadLog(l *slog.Logger) func(file string, total, downloaded int64) {
	var mu sync.Mutex
	started, done := map[string]bool{}, map[string]bool{}
	return func(file string, total, downloaded int64) {
		mu.Lock()
		defer mu.Unlock()
		if !started[file] {
			started[file] = true
			l.Info("downloading moxgo runtime", "file", file, "bytes", total)
		}
		if total > 0 && downloaded >= total && !done[file] {
			done[file] = true
			l.Info("downloaded moxgo runtime", "file", file)
		}
	}
}
