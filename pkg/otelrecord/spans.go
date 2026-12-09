package otelrecord

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

const (
	// spanBatch is how many ended spans make one TracesData message.
	spanBatch = 256
	// spanDelay is how long a span waits for others to share a message.
	spanDelay = time.Second
)

// SpanProcessor records every ended span, in batches, as one OTLP
// TracesData message each. Before Attach it drops them: the tracer is up
// before the recorder is. Which spans end here at all is the sampler's
// decision (see pkg/tracing).
type SpanProcessor struct {
	mu    sync.Mutex
	sink  Sink
	buf   []sdktrace.ReadOnlySpan
	timer *time.Timer
}

var _ sdktrace.SpanProcessor = (*SpanProcessor)(nil)

// NewSpanProcessor makes a processor with no sink.
func NewSpanProcessor() *SpanProcessor { return &SpanProcessor{} }

// Attach sends the spans from now on to sink.
func (p *SpanProcessor) Attach(sink Sink) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sink = sink
}

func (p *SpanProcessor) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (p *SpanProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sink == nil {
		return
	}
	p.buf = append(p.buf, s)
	if len(p.buf) >= spanBatch {
		p.flushLocked()
		return
	}
	if p.timer == nil {
		p.timer = time.AfterFunc(spanDelay, func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.timer = nil
			p.flushLocked()
		})
	}
}

func (p *SpanProcessor) Shutdown(ctx context.Context) error { return p.ForceFlush(ctx) }

func (p *SpanProcessor) ForceFlush(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.flushLocked()
	return nil
}

// flushLocked writes the buffered spans as one TracesData, grouped by
// resource and scope, stamped with the latest end time among them.
func (p *SpanProcessor) flushLocked() {
	if len(p.buf) == 0 || p.sink == nil {
		return
	}
	data, logT := TracesData(p.buf)
	p.buf = p.buf[:0]
	if data != nil {
		p.sink(logT, data)
	}
}

// TracesData marshals spans as one OTLP TracesData and returns the latest
// end time among them.
func TracesData(spans []sdktrace.ReadOnlySpan) ([]byte, uint64) {
	type scopeKey struct {
		res   *resource.Resource
		scope instrumentation.Scope
	}
	byKey := map[scopeKey]*tracepb.ScopeSpans{}
	byRes := map[*resource.Resource]*tracepb.ResourceSpans{}
	var resOrder []*resource.Resource
	var latest uint64
	for _, s := range spans {
		k := scopeKey{s.Resource(), s.InstrumentationScope()}
		ss, ok := byKey[k]
		if !ok {
			ss = &tracepb.ScopeSpans{Scope: &commonpb.InstrumentationScope{
				Name: k.scope.Name, Version: k.scope.Version, Attributes: attrs(k.scope.Attributes.ToSlice()),
			}}
			byKey[k] = ss
			rs, ok := byRes[k.res]
			if !ok {
				rs = &tracepb.ResourceSpans{Resource: resourceOf(k.res)}
				byRes[k.res] = rs
				resOrder = append(resOrder, k.res)
			}
			rs.ScopeSpans = append(rs.ScopeSpans, ss)
		}
		sp := Span(s)
		latest = max(latest, sp.EndTimeUnixNano)
		ss.Spans = append(ss.Spans, sp)
	}
	td := &tracepb.TracesData{}
	for _, r := range resOrder {
		td.ResourceSpans = append(td.ResourceSpans, byRes[r])
	}
	data, err := proto.Marshal(td)
	if err != nil {
		return nil, 0
	}
	return data, latest
}

func resourceOf(r *resource.Resource) *resourcepb.Resource {
	if r == nil {
		return nil
	}
	return &resourcepb.Resource{Attributes: attrs(r.Attributes())}
}

// Span converts one ended span to its OTLP form.
func Span(s sdktrace.ReadOnlySpan) *tracepb.Span {
	sc := s.SpanContext()
	tid, sid := sc.TraceID(), sc.SpanID()
	out := &tracepb.Span{
		TraceId:                tid[:],
		SpanId:                 sid[:],
		TraceState:             sc.TraceState().String(),
		Name:                   s.Name(),
		Kind:                   spanKind(s.SpanKind()),
		StartTimeUnixNano:      unixNano(s.StartTime()),
		EndTimeUnixNano:        unixNano(s.EndTime()),
		Attributes:             attrs(s.Attributes()),
		DroppedAttributesCount: uint32(s.DroppedAttributes()), //nolint:gosec // a count
		DroppedEventsCount:     uint32(s.DroppedEvents()),     //nolint:gosec // a count
		DroppedLinksCount:      uint32(s.DroppedLinks()),      //nolint:gosec // a count
		Flags:                  uint32(sc.TraceFlags()) | uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_HAS_IS_REMOTE_MASK),
	}
	if sc.IsRemote() {
		out.Flags |= uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_IS_REMOTE_MASK)
	}
	if ps := s.Parent(); ps.HasSpanID() {
		psid := ps.SpanID()
		out.ParentSpanId = psid[:]
	}
	for _, ev := range s.Events() {
		out.Events = append(out.Events, &tracepb.Span_Event{
			TimeUnixNano:           unixNano(ev.Time),
			Name:                   ev.Name,
			Attributes:             attrs(ev.Attributes),
			DroppedAttributesCount: uint32(ev.DroppedAttributeCount), //nolint:gosec // a count
		})
	}
	for _, l := range s.Links() {
		ltid, lsid := l.SpanContext.TraceID(), l.SpanContext.SpanID()
		flags := uint32(l.SpanContext.TraceFlags()) | uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_HAS_IS_REMOTE_MASK)
		if l.SpanContext.IsRemote() {
			flags |= uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_IS_REMOTE_MASK)
		}
		out.Links = append(out.Links, &tracepb.Span_Link{
			TraceId:                ltid[:],
			SpanId:                 lsid[:],
			TraceState:             l.SpanContext.TraceState().String(),
			Attributes:             attrs(l.Attributes),
			DroppedAttributesCount: uint32(l.DroppedAttributeCount), //nolint:gosec // a count
			Flags:                  flags,
		})
	}
	st := s.Status()
	out.Status = &tracepb.Status{Message: st.Description}
	switch st.Code {
	case codes.Ok:
		out.Status.Code = tracepb.Status_STATUS_CODE_OK
	case codes.Error:
		out.Status.Code = tracepb.Status_STATUS_CODE_ERROR
	default:
		out.Status.Code = tracepb.Status_STATUS_CODE_UNSET
	}
	return out
}

func spanKind(k trace.SpanKind) tracepb.Span_SpanKind {
	switch k {
	case trace.SpanKindInternal:
		return tracepb.Span_SPAN_KIND_INTERNAL
	case trace.SpanKindServer:
		return tracepb.Span_SPAN_KIND_SERVER
	case trace.SpanKindClient:
		return tracepb.Span_SPAN_KIND_CLIENT
	case trace.SpanKindProducer:
		return tracepb.Span_SPAN_KIND_PRODUCER
	case trace.SpanKindConsumer:
		return tracepb.Span_SPAN_KIND_CONSUMER
	default:
		return tracepb.Span_SPAN_KIND_UNSPECIFIED
	}
}
