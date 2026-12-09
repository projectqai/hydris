// Package otelrecord turns the node's logs and spans into OTLP messages
// (opentelemetry.proto.logs.v1.LogsData and
// opentelemetry.proto.trace.v1.TracesData), marshalled, for the history
// recorder to keep on its otel/logs and otel/traces channels next to the
// entity changes. Nothing here is sent anywhere: the messages are the OTLP
// wire format, so any OTLP tool reads them back, and a collector can be
// fed from a recording.
package otelrecord

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

// Sink takes one marshalled OTLP message, stamped with the log time it is
// recorded at (nanoseconds since the epoch). It must not block.
type Sink func(logT uint64, data []byte)

// ScopeName is the instrumentation scope the node's logs are recorded under.
const ScopeName = "github.com/projectqai/hydris"

// Resource describes the process the way the tracer's resource does
// (service.name, service.version, service.instance.id), so logs and spans
// of one node are told apart from a peer's the same way.
func Resource(service, version, instance string) *resourcepb.Resource {
	res := &resourcepb.Resource{}
	if service != "" {
		res.Attributes = append(res.Attributes, kvString("service.name", service))
	}
	if version != "" {
		res.Attributes = append(res.Attributes, kvString("service.version", version))
	}
	if instance != "" {
		res.Attributes = append(res.Attributes, kvString("service.instance.id", instance))
	}
	return res
}

func kvString(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func unixNano(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	n := t.UnixNano()
	if n < 0 {
		return 0
	}
	return uint64(n)
}

// attrs converts OpenTelemetry attributes to their OTLP form.
func attrs(in []attribute.KeyValue) []*commonpb.KeyValue {
	if len(in) == 0 {
		return nil
	}
	out := make([]*commonpb.KeyValue, 0, len(in))
	for _, a := range in {
		out = append(out, &commonpb.KeyValue{Key: string(a.Key), Value: anyValue(a.Value)})
	}
	return out
}

func anyValue(v attribute.Value) *commonpb.AnyValue {
	switch v.Type() {
	case attribute.BOOL:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v.AsBool()}}
	case attribute.INT64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v.AsInt64()}}
	case attribute.FLOAT64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v.AsFloat64()}}
	case attribute.STRING:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v.AsString()}}
	case attribute.BOOLSLICE:
		vs := v.AsBoolSlice()
		arr := make([]*commonpb.AnyValue, len(vs))
		for i, b := range vs {
			arr[i] = &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: b}}
		}
		return array(arr)
	case attribute.INT64SLICE:
		vs := v.AsInt64Slice()
		arr := make([]*commonpb.AnyValue, len(vs))
		for i, n := range vs {
			arr[i] = &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: n}}
		}
		return array(arr)
	case attribute.FLOAT64SLICE:
		vs := v.AsFloat64Slice()
		arr := make([]*commonpb.AnyValue, len(vs))
		for i, f := range vs {
			arr[i] = &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: f}}
		}
		return array(arr)
	case attribute.STRINGSLICE:
		vs := v.AsStringSlice()
		arr := make([]*commonpb.AnyValue, len(vs))
		for i, s := range vs {
			arr[i] = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
		}
		return array(arr)
	default:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v.String()}}
	}
}

func array(vs []*commonpb.AnyValue) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: vs}}}
}

// anyOf converts a Go value a log attribute may carry.
func anyOf(v any) *commonpb.AnyValue {
	switch x := v.(type) {
	case nil:
		return &commonpb.AnyValue{}
	case string:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
	case bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
	case int:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case int64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: x}}
	case uint64:
		if x > math.MaxInt64 {
			return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strconv.FormatUint(x, 10)}}
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}} //nolint:gosec // checked
	case float64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
	case time.Duration:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x.String()}}
	case time.Time:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x.Format(time.RFC3339Nano)}}
	case []byte:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: x}}
	case error:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x.Error()}}
	case fmt.Stringer:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x.String()}}
	default:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprint(x)}}
	}
}
