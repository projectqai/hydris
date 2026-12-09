package engine

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin/recorder"
	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

func metricsByID(ms []*pb.Metric) map[uint32]*pb.Metric {
	out := map[uint32]*pb.Metric{}
	for _, m := range ms {
		out[m.GetId()] = m
	}
	return out
}

func TestRecorderMetrics(t *testing.T) {
	now := time.Unix(1000, 0)
	at := func(d time.Duration) uint64 { return uint64(now.Add(d).UnixNano()) }
	st := history.Stats{Bytes: 50, Budget: 100, Segments: 3, Min: at(-100 * time.Second), Max: at(-10 * time.Second)}
	m := metricsByID(recorderMetrics(st, now))
	if len(m) != 9 {
		t.Fatalf("want 9 metrics, got %d", len(m))
	}
	if b := m[recorderMetricBytes]; b.GetUint64() != 50 || b.GetUnit() != pb.MetricUnit_MetricUnitByte || b.GetAlerting() != pb.AlertLevel_AlertLevelNone {
		t.Errorf("bytes: %v", b)
	}
	if u := m[recorderMetricUsed]; u.GetDouble() != 50 || u.GetUnit() != pb.MetricUnit_MetricUnitPercent {
		t.Errorf("used: %v", u)
	}
	if s := m[recorderMetricSegments]; s.GetUint64() != 3 || s.GetUnit() != pb.MetricUnit_MetricUnitCount {
		t.Errorf("segments: %v", s)
	}
	if s := m[recorderMetricSpan]; s.GetDouble() != 90 || s.GetUnit() != pb.MetricUnit_MetricUnitSecond {
		t.Errorf("span: %v", s)
	}
	if a := m[recorderMetricOldestAge]; a.GetDouble() != 100 {
		t.Errorf("oldest age: %v", a)
	}
	if m[recorderMetricPaused].GetUint64() != 0 {
		t.Error("paused")
	}

	// near full warns
	m = metricsByID(recorderMetrics(history.Stats{Bytes: 90, Budget: 100, Paused: true}, now))
	if m[recorderMetricUsed].GetAlerting() != pb.AlertLevel_AlertLevelWarning || m[recorderMetricBytes].GetAlerting() != pb.AlertLevel_AlertLevelWarning {
		t.Errorf("90%%: want warning, got %v", m[recorderMetricUsed].GetAlerting())
	}
	if m[recorderMetricPaused].GetUint64() != 1 || len(m) != 6 {
		t.Errorf("paused / no span: %v", m)
	}
	// no room: alarm
	m = metricsByID(recorderMetrics(history.Stats{Bytes: 5}, now))
	if m[recorderMetricUsed].GetAlerting() != pb.AlertLevel_AlertLevelAlarm || m[recorderMetricBudget].GetAlerting() != pb.AlertLevel_AlertLevelAlarm {
		t.Error("zero budget: want alarm")
	}
	if storageAlert(100, 100) != pb.AlertLevel_AlertLevelAlarm || storageAlert(89, 100) != pb.AlertLevel_AlertLevelNone {
		t.Error("storageAlert")
	}
}

// The engine publishes the recorder's state on recorder.service once the
// entity exists, again when it changed (not sooner than recorderMetricsMin),
// and not when nothing changed.
func TestRecorderMetricsPublished(t *testing.T) {
	w := recordingWorld(t, "n")
	p := &recorderMetricsPublisher{s: w}
	now := time.Now()
	if p.step(now) {
		t.Fatal("published without recorder.service")
	}
	pushTo(t, w, &pb.Entity{Id: recorder.ServiceEntity, Label: proto.String("recorder")})
	if !p.step(now) {
		t.Fatal("not published")
	}
	got, err := w.GetEntity(context.Background(), connect.NewRequest(&pb.GetEntityRequest{Id: recorder.ServiceEntity}))
	if err != nil {
		t.Fatal(err)
	}
	m := metricsByID(got.Msg.Entity.GetMetric().GetMetrics())
	if m[recorderMetricBudget].GetUint64() == 0 || m[recorderMetricPaused].GetUint64() != 0 {
		t.Fatalf("metrics: %v", m)
	}
	if got.Msg.Entity.GetLabel() != "recorder" {
		t.Error("the entity's other components are kept")
	}

	w.history.SetPaused(true)
	if p.step(now.Add(time.Second)) {
		t.Fatal("published sooner than recorderMetricsMin")
	}
	if !p.step(now.Add(recorderMetricsMin)) {
		t.Fatal("a change is not published")
	}
	got, _ = w.GetEntity(context.Background(), connect.NewRequest(&pb.GetEntityRequest{Id: recorder.ServiceEntity}))
	if metricsByID(got.Msg.Entity.GetMetric().GetMetrics())[recorderMetricPaused].GetUint64() != 1 {
		t.Fatal("paused not published")
	}
	if p.step(now.Add(2 * recorderMetricsMin)) {
		t.Fatal("published without a change")
	}
	if !p.step(now.Add(recorderMetricsMin + recorderMetricsMax)) {
		t.Fatal("not published after recorderMetricsMax")
	}
}
