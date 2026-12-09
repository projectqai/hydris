package moxgo

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"

	pb "github.com/projectqai/proto/go"
)

// ArtifactScheme prefixes a model that is the blob of a hydris artifact
// entity: artifact://<entity id>.
const ArtifactScheme = "artifact://"

// backend runs detection models: moxgo in this process, or a moxgo server.
type backend interface {
	// model makes a model ready for owner, the pipeline run that will use
	// it, and returns the name to detect with. ref is a moxgo model name or
	// artifact://<entity id>. Each owner gets a session of its own: ONNX
	// Runtime's CUDA provider faults (CUDA error 700, which wrecks the
	// process's CUDA context) when two runs share a session. release frees
	// it once owner no longer runs inference.
	model(ctx context.Context, ref, owner string) (string, error)
	// release stops what model made ready for its owner.
	release(model string)
	// warm starts model running now, rather than at its first detect: a
	// backend that opens a model's session on first use opens it here,
	// warmed up. That takes a second or so, and a detection cites the
	// frame it was run on: the first one would come that late after its
	// frame, which the engine counts as the camera's latency, and synced
	// views would play that far behind until it ages out.
	warm(ctx context.Context, model string) error
	// detect runs a model on one encoded image (JPEG, PNG, ...) and returns
	// its detections in pixels of that image, and the inference time.
	// prompts are what an open-vocabulary model (sam3) looks for; other
	// models ignore them.
	detect(ctx context.Context, model string, prompts []string, frame *pb.GrabFrameResponse) ([]detection, float64, error)
	// input is what the model takes: an image, or sound of a rate and
	// length.
	input(ctx context.Context, model string) (modelInput, error)
	// classify runs an audio model on one clip, an encoded file (WAV, ...),
	// and returns its classifications, and the inference time.
	classify(ctx context.Context, model string, clip []byte) ([]classification, float64, error)
	// rawFrames: detect takes frames as decoded (GrabFrameRequest.raw),
	// which a model in this process need not decode again.
	rawFrames() bool
	// provider is the execution provider model runs on ("CPU", "QNN",
	// "CUDA", ...), "" while it is not running.
	provider(ctx context.Context, model string) (string, error)
	close()
}

// modelInput is a model's (first) input.
type modelInput struct {
	// Type is "image", "audio", ...
	Type string
	// SampleRate and Chunk (seconds) of an audio input: the rate the model
	// hears at, and how much it hears at once.
	SampleRate int
	Chunk      float64
	// Width of the pictures an image model takes; 0: not known
	Width int
}

// classification is a class a model found in its input, with its score.
type classification struct {
	Label   string  `json:"label"`
	ClassID int32   `json:"classId"`
	Score   float32 `json:"score"`
}

// serverBackend is a moxgo server (moxgo serve) reached over the network.
type serverBackend struct{ c *client }

func (b *serverBackend) model(_ context.Context, ref, _ string) (string, error) {
	if strings.HasPrefix(ref, ArtifactScheme) {
		return "", errors.New("models from artifacts need moxgo to run embedded (moxgo.service mode), a moxgo server cannot fetch them")
	}
	return ref, nil
}

func (b *serverBackend) detect(ctx context.Context, model string, prompts []string, frame *pb.GrabFrameResponse) ([]detection, float64, error) {
	if len(frame.GetJpeg()) == 0 {
		return nil, 0, errors.New("moxgo server: the frame has no encoded image")
	}
	return b.c.detect(ctx, model, prompts, frame.GetJpeg())
}

func (b *serverBackend) input(ctx context.Context, model string) (modelInput, error) {
	return b.c.input(ctx, model)
}

func (b *serverBackend) classify(ctx context.Context, model string, clip []byte) ([]classification, float64, error) {
	return b.c.classify(ctx, model, clip)
}

// rawFrames: a remote server gets JPEG, a fraction of the size.
func (b *serverBackend) rawFrames() bool { return false }

func (b *serverBackend) provider(ctx context.Context, model string) (string, error) {
	return b.c.provider(ctx, model)
}

func (b *serverBackend) release(string) {}

// warm: a moxgo server starts its models itself; its first detection's
// delay is the server's.
func (b *serverBackend) warm(context.Context, string) error { return nil }

func (b *serverBackend) close() {}

// embeddedConfig is what an embedded moxgo needs from hydris.
type embeddedConfig struct {
	logger   *slog.Logger
	libPath  string
	world    pb.WorldServiceClient
	openBlob func(ctx context.Context, id string) (io.ReadCloser, error)
	cacheDir string
}
