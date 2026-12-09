package detector

import (
	"context"
	"time"

	"github.com/projectqai/hydris/pkg/tracing"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// A detector adds its work on a frame to the frame's trace (see
// tracing.Frame), for the frames that are traced: a "detector.frame" span
// from asking for it to the detections pushed, with the grab, detect, track
// and push spans under it. A detect function that passes its context on
// (moxgo's PredictContext does) nests its own spans under detect. Spans
// are only kept when hydris exports or records traces (see pkg/tracing).

// Span attributes.
const (
	attrDetector   = attribute.Key("hydris.detector")
	attrCamera     = attribute.Key("hydris.detector.camera")
	attrEntity     = attribute.Key("hydris.detector.entity")
	attrModels     = attribute.Key("hydris.detector.models")
	attrImageBytes = attribute.Key("hydris.detector.image.bytes")
	attrRaw        = attribute.Key("hydris.detector.frame.raw") // decoded planes, not JPEG
	attrWidth      = attribute.Key("hydris.detector.frame.width")
	attrHeight     = attribute.Key("hydris.detector.frame.height")
	// attrAgeMs is how old the frame is, from its capture, when the span
	// ends: after the grab it is the decode and delivery delay, after the
	// push the latency the detections are published with.
	attrAgeMs      = attribute.Key("hydris.detector.frame.age_ms")
	attrDetections = attribute.Key("hydris.detector.detections")
	attrBoxes      = attribute.Key("hydris.detector.boxes")
)

// frameTrace is the detector's span of one traced frame; its zero value,
// for frames not traced, does nothing.
type frameTrace struct {
	ctx   context.Context
	frame trace.Span
}

// traceFrame starts the detector's span of the frame captured at captured,
// asked for at start, when that frame is traced.
func (c *Config) traceFrame(ctx context.Context, captured, start time.Time) frameTrace {
	if !tracing.Traced(c.Entity, captured) {
		return frameTrace{}
	}
	ctx, span := tracing.FrameSpan(ctx, c.Entity, captured, "detector.frame", trace.WithTimestamp(start), trace.WithAttributes(
		attrDetector.String(c.ID),
		attrCamera.String(c.Camera),
		attrEntity.String(c.Entity),
		attrModels.StringSlice(c.Models),
	))
	return frameTrace{ctx: ctx, frame: span}
}

// stepFrom is step for a step that began at start.
func (t frameTrace) stepFrom(ctx context.Context, name string, start time.Time) (context.Context, trace.Span) {
	if t.frame == nil {
		return ctx, trace.SpanFromContext(context.Background())
	}
	return tracing.Tracer().Start(t.ctx, name, trace.WithTimestamp(start))
}

// step starts a span under the frame, a no-op span when it is not traced.
func (t frameTrace) step(ctx context.Context, name string) (context.Context, trace.Span) {
	if t.frame == nil {
		return ctx, trace.SpanFromContext(context.Background())
	}
	return tracing.Tracer().Start(t.ctx, name)
}

// end ends the frame's trace, failed with err if it is not nil.
func (t frameTrace) end(err error, attrs ...attribute.KeyValue) {
	if t.frame == nil {
		return
	}
	t.frame.SetAttributes(attrs...)
	if err != nil {
		t.frame.RecordError(err)
		t.frame.SetStatus(otelcodes.Error, err.Error())
	}
	t.frame.End()
}

func ageMs(captured time.Time) int64 {
	return max(time.Since(captured), 0).Milliseconds()
}
