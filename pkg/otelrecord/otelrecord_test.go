package otelrecord

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

type recorded struct {
	mu   sync.Mutex
	logT []uint64
	data [][]byte
}

func (r *recorded) sink(logT uint64, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logT = append(r.logT, logT)
	r.data = append(r.data, data)
}

func (r *recorded) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.data)
}

// nth is the nth message and the log time it was stamped with.
func (r *recorded) nth(i int) ([]byte, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.data[i], r.logT[i]
}

func (r *recorded) logs(t *testing.T) []*logspb.LogRecord {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*logspb.LogRecord
	for _, d := range r.data {
		var ld logspb.LogsData
		if err := proto.Unmarshal(d, &ld); err != nil {
			t.Fatal(err)
		}
		for _, rl := range ld.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				out = append(out, sl.LogRecords...)
			}
		}
	}
	return out
}

// Records logged before the sink is attached are kept and sent first, in
// order; every record is one LogsData under the resource, with slog's
// level, message, attributes and groups mapped to the OTLP data model.
func TestLogHandler(t *testing.T) {
	h := NewLogHandler(slog.NewTextHandler(discard{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	log := slog.New(h)
	log.Info("starting", "version", "v1", "n", 3)
	log.Debug("fine")
	log.With("module", "hal").WithGroup("dev").Warn("odd", "port", "/dev/ttyUSB0", "err", errors.New("boom"))

	rec := &recorded{}
	h.Attach(Resource("hydris", "v1", "node-1"), rec.sink)
	log.Error("later", slog.Group("g", "a", 1), "d", 1500*time.Millisecond)

	recs := rec.logs(t)
	if len(recs) != 4 {
		t.Fatalf("%d records", len(recs))
	}
	if recs[0].Body.GetStringValue() != "starting" || recs[0].SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_INFO || recs[0].SeverityText != "INFO" {
		t.Fatalf("first: %v", recs[0])
	}
	if got := recs[0].Attributes; len(got) != 2 || got[0].Key != "version" || got[0].Value.GetStringValue() != "v1" || got[1].Value.GetIntValue() != 3 {
		t.Fatalf("attributes: %v", got)
	}
	if recs[1].SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG {
		t.Fatalf("debug: %v", recs[1].SeverityNumber)
	}
	w := recs[2]
	if w.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_WARN || len(w.Attributes) != 3 ||
		w.Attributes[0].Key != "module" || w.Attributes[1].Key != "dev.port" || w.Attributes[2].Key != "dev.err" || w.Attributes[2].Value.GetStringValue() != "boom" {
		t.Fatalf("with/group: %v", w.Attributes)
	}
	e := recs[3]
	if e.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_ERROR || e.Attributes[0].Key != "g.a" || e.Attributes[1].Value.GetStringValue() != "1.5s" {
		t.Fatalf("error: %v", e.Attributes)
	}
	// stamped with the record's time
	if _, logT := rec.nth(3); logT != e.TimeUnixNano || e.TimeUnixNano == 0 {
		t.Fatalf("log time %d vs %d", logT, e.TimeUnixNano)
	}
	first, _ := rec.nth(0)
	var ld logspb.LogsData
	_ = proto.Unmarshal(first, &ld)
	if ld.ResourceLogs[0].Resource.Attributes[0].Value.GetStringValue() != "hydris" || ld.ResourceLogs[0].ScopeLogs[0].Scope.Name != ScopeName {
		t.Fatalf("resource/scope: %v", ld.ResourceLogs[0])
	}
}

// A record logged within a span carries the trace and span id.
func TestLogHandlerTraceContext(t *testing.T) {
	h := NewLogHandler(slog.NewTextHandler(discard{}, nil))
	rec := &recorded{}
	h.Attach(nil, rec.sink)
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1, 2, 3}, SpanID: trace.SpanID{4, 5}, TraceFlags: trace.FlagsSampled,
	})
	slog.New(h).InfoContext(trace.ContextWithSpanContext(context.Background(), sc), "in span")
	r := rec.logs(t)[0]
	if r.TraceId[0] != 1 || r.SpanId[0] != 4 || r.Flags != 1 {
		t.Fatalf("trace context: %x %x %d", r.TraceId, r.SpanId, r.Flags)
	}
}

// Ended spans are dropped until a sink is attached, then batched into one
// TracesData per flush with every field of the span carried over.
func TestSpanProcessor(t *testing.T) {
	p := NewSpanProcessor()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	tr := tp.Tracer("test")
	_, early := tr.Start(context.Background(), "early")
	early.End()

	rec := &recorded{}
	p.Attach(rec.sink)
	ctx, parent := tr.Start(context.Background(), "parent", trace.WithSpanKind(trace.SpanKindServer))
	_, child := tr.Start(ctx, "child", trace.WithAttributes(attribute.String("k", "v"), attribute.Int("n", 2), attribute.StringSlice("s", []string{"a", "b"})))
	child.AddEvent("hello", trace.WithAttributes(attribute.Bool("b", true)))
	child.SetStatus(codes.Error, "failed")
	child.End()
	parent.End()
	if err := p.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rec.count() != 1 {
		t.Fatalf("%d messages (the early span must be dropped, the two batched)", rec.count())
	}
	data, stamped := rec.nth(0)
	var td tracepb.TracesData
	if err := proto.Unmarshal(data, &td); err != nil {
		t.Fatal(err)
	}
	spans := td.ResourceSpans[0].ScopeSpans[0].Spans
	if len(spans) != 2 || td.ResourceSpans[0].ScopeSpans[0].Scope.Name != "test" {
		t.Fatalf("spans: %v", td.ResourceSpans)
	}
	c, pa := spans[0], spans[1]
	if c.Name != "child" || pa.Name != "parent" || pa.Kind != tracepb.Span_SPAN_KIND_SERVER || c.Kind != tracepb.Span_SPAN_KIND_INTERNAL {
		t.Fatalf("names/kinds: %s %v, %s %v", c.Name, c.Kind, pa.Name, pa.Kind)
	}
	if string(c.ParentSpanId) != string(pa.SpanId) || string(c.TraceId) != string(pa.TraceId) || len(pa.ParentSpanId) != 0 {
		t.Fatal("parenting lost")
	}
	if len(c.Attributes) != 3 || c.Attributes[0].Value.GetStringValue() != "v" || c.Attributes[1].Value.GetIntValue() != 2 || len(c.Attributes[2].Value.GetArrayValue().Values) != 2 {
		t.Fatalf("attributes: %v", c.Attributes)
	}
	if len(c.Events) != 1 || c.Events[0].Name != "hello" || !c.Events[0].Attributes[0].Value.GetBoolValue() {
		t.Fatalf("events: %v", c.Events)
	}
	if c.Status.Code != tracepb.Status_STATUS_CODE_ERROR || c.Status.Message != "failed" || pa.Status.Code != tracepb.Status_STATUS_CODE_UNSET {
		t.Fatalf("status: %v %v", c.Status, pa.Status)
	}
	if c.StartTimeUnixNano == 0 || c.EndTimeUnixNano < c.StartTimeUnixNano || stamped != pa.EndTimeUnixNano {
		t.Fatalf("times: %d %d, stamped %d", c.StartTimeUnixNano, c.EndTimeUnixNano, stamped)
	}
	if c.Flags&uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_HAS_IS_REMOTE_MASK) == 0 || c.Flags&1 == 0 {
		t.Fatalf("flags %x", c.Flags)
	}

	// a lone span leaves on the timer
	_, lone := tr.Start(context.Background(), "lone")
	lone.End()
	deadline := time.Now().Add(3 * spanDelay)
	for rec.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rec.count() != 2 {
		t.Fatal("the lone span was not flushed by the timer")
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
