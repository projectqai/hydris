package mediaserver

import (
	"context"
	"time"

	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// The media server adds its stages to the trace of each traced frame (see
// tracing.Frame): decoding it, handing it to GrabFrame, holding it until
// its detections are in, drawing them, encoding it and sending it.

// frameSpan starts a span of a stage of the frame ref names; a span that
// records nothing for a frame not traced.
func frameSpan(ref *pb.Reference, name string, opts ...trace.SpanStartOption) trace.Span {
	if !ref.GetFrom().IsValid() {
		return trace.SpanFromContext(context.Background())
	}
	_, span := tracing.FrameSpan(context.Background(), ref.GetEntityId(), ref.GetFrom().AsTime(), name, opts...)
	return span
}

// stageSpan records a stage of a frame that is over: from start to now.
func stageSpan(ref *pb.Reference, name string, start time.Time, attrs ...attribute.KeyValue) {
	frameSpan(ref, name, trace.WithTimestamp(start), trace.WithAttributes(attrs...)).End()
}
