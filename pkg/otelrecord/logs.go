package otelrecord

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

// pendingMax bounds the records kept from before the sink is attached (the
// start of the process, before the recorder is up): the newest are kept.
const pendingMax = 4096

// LogHandler is a slog.Handler that hands every record to an inner handler
// (the terminal) and records it as one OTLP LogsData message. Records
// logged before Attach are kept, so the start of the process is in the
// recording too.
type LogHandler struct {
	inner  slog.Handler
	e      *emitter
	attrs  []*commonpb.KeyValue // from WithAttrs, group prefixes applied
	groups []string
}

type emitter struct {
	mu      sync.Mutex
	sink    Sink
	res     *resourcepb.Resource
	pending []*logspb.LogRecord
	dropped uint64
}

// NewLogHandler wraps inner. The handler is enabled at inner's level.
func NewLogHandler(inner slog.Handler) *LogHandler {
	return &LogHandler{inner: inner, e: &emitter{}}
}

// Attach sends every record from now on, and those kept so far, to sink,
// under res. A second Attach replaces the sink.
func (h *LogHandler) Attach(res *resourcepb.Resource, sink Sink) {
	e := h.e
	e.mu.Lock()
	defer e.mu.Unlock()
	e.res, e.sink = res, sink
	for _, r := range e.pending {
		e.sendLocked(r)
	}
	e.pending = nil
}

// Dropped counts the records lost before Attach, over pendingMax.
func (h *LogHandler) Dropped() uint64 {
	h.e.mu.Lock()
	defer h.e.mu.Unlock()
	return h.e.dropped
}

func (h *LogHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.inner.Enabled(ctx, l) }

func (h *LogHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.inner.Handle(ctx, r)
	h.e.emit(h.record(ctx, r))
	return err
}

func (h *LogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := &LogHandler{inner: h.inner.WithAttrs(attrs), e: h.e, groups: h.groups}
	c.attrs = append(append([]*commonpb.KeyValue{}, h.attrs...), logAttrs(h.groups, attrs)...)
	return c
}

func (h *LogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &LogHandler{inner: h.inner.WithGroup(name), e: h.e, attrs: h.attrs, groups: append(append([]string{}, h.groups...), name)}
}

// record converts one slog record. The severity follows the OpenTelemetry
// log data model: DEBUG 5, INFO 9, WARN 13, ERROR 17, each level in between
// shifted within its range.
func (h *LogHandler) record(ctx context.Context, r slog.Record) *logspb.LogRecord {
	t := unixNano(r.Time)
	if t == 0 {
		t = unixNano(time.Now())
	}
	out := &logspb.LogRecord{
		TimeUnixNano:         t,
		ObservedTimeUnixNano: t,
		SeverityNumber:       severity(r.Level),
		SeverityText:         r.Level.String(),
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: r.Message}},
	}
	out.Attributes = append(out.Attributes, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		out.Attributes = append(out.Attributes, logAttrs(h.groups, []slog.Attr{a})...)
		return true
	})
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		tid, sid := sc.TraceID(), sc.SpanID()
		out.TraceId, out.SpanId = tid[:], sid[:]
		out.Flags = uint32(sc.TraceFlags())
	}
	return out
}

func severity(l slog.Level) logspb.SeverityNumber {
	switch {
	case l < slog.LevelDebug:
		return logspb.SeverityNumber_SEVERITY_NUMBER_TRACE
	case l < slog.LevelInfo:
		return logspb.SeverityNumber(int32(logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG) + int32(l-slog.LevelDebug))
	case l < slog.LevelWarn:
		return logspb.SeverityNumber(int32(logspb.SeverityNumber_SEVERITY_NUMBER_INFO) + int32(l-slog.LevelInfo))
	case l < slog.LevelError:
		return logspb.SeverityNumber(int32(logspb.SeverityNumber_SEVERITY_NUMBER_WARN) + int32(l-slog.LevelWarn))
	case l < slog.LevelError+4:
		return logspb.SeverityNumber(int32(logspb.SeverityNumber_SEVERITY_NUMBER_ERROR) + int32(l-slog.LevelError))
	default:
		return logspb.SeverityNumber_SEVERITY_NUMBER_FATAL
	}
}

// logAttrs flattens attributes, groups included, into dotted keys.
func logAttrs(groups []string, in []slog.Attr) []*commonpb.KeyValue {
	var out []*commonpb.KeyValue
	prefix := ""
	for _, g := range groups {
		prefix += g + "."
	}
	var add func(prefix string, a slog.Attr)
	add = func(prefix string, a slog.Attr) {
		v := a.Value.Resolve()
		if v.Kind() == slog.KindGroup {
			p := prefix
			if a.Key != "" {
				p += a.Key + "."
			}
			for _, g := range v.Group() {
				add(p, g)
			}
			return
		}
		if a.Equal(slog.Attr{}) {
			return
		}
		out = append(out, &commonpb.KeyValue{Key: prefix + a.Key, Value: logValue(v)})
	}
	for _, a := range in {
		add(prefix, a)
	}
	return out
}

func logValue(v slog.Value) *commonpb.AnyValue {
	switch v.Kind() {
	case slog.KindString:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v.String()}}
	case slog.KindInt64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v.Int64()}}
	case slog.KindUint64:
		return anyOf(v.Uint64())
	case slog.KindFloat64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v.Float64()}}
	case slog.KindBool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v.Bool()}}
	case slog.KindDuration:
		return anyOf(v.Duration())
	case slog.KindTime:
		return anyOf(v.Time())
	default:
		return anyOf(v.Any())
	}
}

func (e *emitter) emit(r *logspb.LogRecord) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sink == nil {
		if len(e.pending) >= pendingMax {
			e.pending = e.pending[1:]
			e.dropped++
		}
		e.pending = append(e.pending, r)
		return
	}
	e.sendLocked(r)
}

// sendLocked marshals one record as a LogsData and hands it to the sink.
// Caller holds e.mu, so records leave in order.
func (e *emitter) sendLocked(r *logspb.LogRecord) {
	data, err := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  e.res,
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: ScopeName}, LogRecords: []*logspb.LogRecord{r}}},
	}}})
	if err != nil {
		return
	}
	e.sink(r.TimeUnixNano, data)
}
