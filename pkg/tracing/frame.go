package tracing

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A frame of a stream (a video frame, an image, an audio chunk) is a sample:
// its version is its entity id and its fresh, the time it was captured, so
// it has a trace like any version (Derive). Every stage a frame goes
// through adds its spans to that trace: the camera that captured it, the
// engine that took it in, the decoder, a detector, the media server that
// drew on it and sent it on. Nobody passes trace context along with the
// frame; each derives it.
//
// Most frames are not traced: a stream runs at tens of frames a second. One
// in FrameSampleEvery is, picked by its trace id, so every stage picks the
// same frames without asking the others. HYDRIS_TRACE_FRAMES overrides the
// ratio: a fraction (0.25), or 0 for none.

// FrameSampleEvery is how many frames there are, on average, to each one
// traced: about one a second of a 60 fps camera.
const FrameSampleEvery = 64

var frameThreshold = sync.OnceValue(func() uint64 {
	ratio := 1.0 / FrameSampleEvery
	if v, err := strconv.ParseFloat(os.Getenv("HYDRIS_TRACE_FRAMES"), 64); err == nil && v >= 0 {
		ratio = min(v, 1)
	}
	if ratio >= 1 {
		return math.MaxUint64
	}
	return uint64(ratio * math.MaxUint64)
})

// Frame is the trace of a frame of a stream of entityID captured at fresh
// (Derive), marked sampled only for the frames that are traced. Spans
// started under one not sampled cost next to nothing and are not recorded.
func Frame(entityID string, fresh time.Time) trace.SpanContext {
	if fresh.IsZero() {
		return trace.SpanContext{}
	}
	sc := Derive(entityID, timestamppb.New(fresh))
	tid := sc.TraceID()
	flags := trace.TraceFlags(0)
	if binary.BigEndian.Uint64(tid[8:]) <= frameThreshold() {
		flags = trace.FlagsSampled
	}
	return sc.WithTraceFlags(flags)
}

// StartFrame starts the root span of a frame's trace: by whoever captured
// it and set its fresh, which owns the trace (see Derive). The span starts
// at the capture, unless opts say otherwise.
func StartFrame(ctx context.Context, entityID string, fresh time.Time, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	sc := Frame(entityID, fresh)
	if !sc.IsSampled() {
		return ctx, trace.SpanFromContext(context.Background())
	}
	opts = append([]trace.SpanStartOption{trace.WithTimestamp(fresh)}, opts...)
	return StartChange(ctx, sc, false, name, opts...)
}

// FrameSpan starts a span of a stage a frame goes through, in the frame's
// trace; a span that records nothing for a frame not traced.
func FrameSpan(ctx context.Context, entityID string, fresh time.Time, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	sc := Frame(entityID, fresh)
	if !sc.IsSampled() {
		return ctx, trace.SpanFromContext(context.Background())
	}
	return StartSpan(ctx, sc, name, opts...)
}

// Traced says whether a frame's trace is recorded, for a stage that would
// do work only to describe it.
func Traced(entityID string, fresh time.Time) bool {
	return Frame(entityID, fresh).IsSampled()
}
