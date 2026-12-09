package tracing

import (
	"os"
	"strconv"
	"strings"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/time/rate"
)

// DefaultRecordRate is how many traces a second, at most, the recorder
// keeps while nothing exports and it does not ask for every span:
// enough to see where time goes (a detector's frames, a slow push),
// too few to cost anything. HYDRIS_TRACE_RECORD_RATE overrides it; 0
// keeps none.
const DefaultRecordRate = 1.0

// routineRoots are RPCs that, arriving without a trace to continue, would
// only add noise to a collector: watch streams, polling reads, time sync, and
// pushes themselves (the changes a push carries are traces of their own, and
// link back to the RPC when it is traced by its caller). Their root spans are
// dropped unless HYDRIS_TRACE_ROUTINE=1.
var routineRoots = map[string]bool{
	"world.WorldService/ListEntities":  true,
	"world.WorldService/GetEntity":     true,
	"world.WorldService/WatchEntities": true,
	"world.WorldService/GetLocalNode":  true,
	"world.WorldService/GetSelf":       true,
	"world.WorldService/TimeSync":      true,
	"world.WorldService/Push":          true,
}

// housekeepingKinds are change kinds that, coming from a builtin, are its own
// service-entity upkeep (registration, capabilities, state) rather than data.
// From a client the same kinds are configuration changes and kept.
var housekeepingKinds = map[string]bool{"device": true, "configurable": true, "config": true}

// rootSampler decides for spans that start a trace on this node, and for
// spans continuing a derived trace (remote parent), which is the same
// decision made by whoever computed the ids first. It drops routine reads,
// telemetry-only changes and builtin housekeeping, then defers to the
// configured base sampler (OTEL_TRACES_SAMPLER_ARG as a ratio, default always
// on). The ratio is a function of the trace id alone, so every system
// deriving the same trace id keeps or drops the same traces. Children with a
// local parent follow it (ParentBased).
//
// With nothing exporting, the provider is there for the recorder alone:
// what the rules keep is further limited to a few traces a second for the
// whole node (DefaultRecordRate), the first to come in each slot, so a
// recording always holds some without filling up with them. These are
// this node's own pick: a trace another node keeps may be dropped here.
// RecordAll keeps everything, routine roots and housekeeping included,
// whatever the base sampler or the limit says.
type rootSampler struct {
	base      sdktrace.Sampler
	routine   bool
	exporting bool
	// limit caps the traces kept while not exporting; nil keeps none
	limit *rate.Limiter
}

func newSampler(exporting bool) sdktrace.Sampler {
	base := sdktrace.AlwaysSample()
	if arg := os.Getenv("OTEL_TRACES_SAMPLER_ARG"); arg != "" {
		if ratio, err := strconv.ParseFloat(arg, 64); err == nil {
			base = sdktrace.TraceIDRatioBased(ratio)
		}
	}
	routine := strings.EqualFold(os.Getenv("HYDRIS_TRACE_ROUTINE"), "1") || strings.EqualFold(os.Getenv("HYDRIS_TRACE_ROUTINE"), "true")
	root := rootSampler{base: base, routine: routine, exporting: exporting}
	if !exporting {
		r := DefaultRecordRate
		if v, err := strconv.ParseFloat(os.Getenv("HYDRIS_TRACE_RECORD_RATE"), 64); err == nil && v >= 0 {
			r = v
		}
		if r > 0 {
			root.limit = rate.NewLimiter(rate.Limit(r), 1)
		}
	}
	return sdktrace.ParentBased(root, sdktrace.WithRemoteParentSampled(root))
}

func (s rootSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if recordAll.Load() {
		return sdktrace.SamplingResult{Decision: sdktrace.RecordAndSample, Tracestate: trace.SpanContextFromContext(p.ParentContext).TraceState()}
	}
	if !s.exporting && s.limit == nil {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	if !s.routine {
		if routineRoots[p.Name] {
			return sdktrace.SamplingResult{Decision: sdktrace.Drop}
		}
		var kind, builtin string
		for _, a := range p.Attributes {
			switch a.Key {
			case AttrChangeKind:
				kind = a.Value.AsString()
			case AttrBuiltin:
				builtin = a.Value.AsString()
			}
		}
		if kind == "metric" || (builtin != "" && housekeepingKinds[kind]) {
			return sdktrace.SamplingResult{Decision: sdktrace.Drop}
		}
	}
	res := s.base.ShouldSample(p)
	if !s.exporting && res.Decision == sdktrace.RecordAndSample && !s.limit.Allow() {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	return res
}

func (s rootSampler) Description() string { return "hydris(" + s.base.Description() + ")" }
