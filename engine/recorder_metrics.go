package engine

import (
	"time"

	"github.com/projectqai/hydris/builtin/recorder"
	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// metric ids on recorder.service; stable, metrics merge by id
const (
	recorderMetricBytes     = 1
	recorderMetricBudget    = 2
	recorderMetricUsed      = 3
	recorderMetricDropped   = 4
	recorderMetricPaused    = 5
	recorderMetricSegments  = 6
	recorderMetricSpan      = 7 // newest - oldest recorded instant
	recorderMetricOldestAge = 8 // now - oldest recorded instant
	recorderMetricNewestAge = 9 // now - newest recorded instant

	// the recorder's state is looked at this often, and published when it
	// changed, at most every recorderMetricsMin, else every recorderMetricsMax
	recorderMetricsTick = time.Second
	recorderMetricsMin  = 2 * time.Second
	recorderMetricsMax  = 30 * time.Second
	// share of the budget from which the storage metrics warn
	storageWarnShare = 90.0
)

// storageAlert is the alert level of the storage use: alarm when there is no
// room (no budget, or the budget is used up), a warning from storageWarnShare on.
func storageAlert(bytes, budget uint64) pb.AlertLevel {
	switch {
	case budget == 0 || bytes >= budget:
		return pb.AlertLevel_AlertLevelAlarm
	case float64(bytes)*100/float64(budget) >= storageWarnShare:
		return pb.AlertLevel_AlertLevelWarning
	}
	return pb.AlertLevel_AlertLevelNone
}

// recorderMetrics turns the recorder's state into the metrics of
// recorder.service.
func recorderMetrics(st history.Stats, now time.Time) []*pb.Metric {
	at := timestamppb.New(now)
	alert := storageAlert(st.Bytes, st.Budget)
	m := func(id uint32, label string, kind pb.MetricKind, unit pb.MetricUnit) *pb.Metric {
		return &pb.Metric{Id: proto.Uint32(id), Label: proto.String(label), Kind: kind.Enum(), Unit: unit, MeasuredAt: at}
	}
	u64 := func(x *pb.Metric, v uint64) *pb.Metric { x.Val = &pb.Metric_Uint64{Uint64: v}; return x }
	f64 := func(x *pb.Metric, v float64) *pb.Metric { x.Val = &pb.Metric_Double{Double: v}; return x }

	bytes := u64(m(recorderMetricBytes, "storage used", pb.MetricKind_MetricKindDataSize, pb.MetricUnit_MetricUnitByte), st.Bytes)
	bytes.Alerting = alert.Enum()
	budget := u64(m(recorderMetricBudget, "storage budget", pb.MetricKind_MetricKindDataSize, pb.MetricUnit_MetricUnitByte), st.Budget)
	if st.Budget == 0 {
		budget.Alerting = pb.AlertLevel_AlertLevelAlarm.Enum()
	}
	share := 100.0
	if st.Budget > 0 {
		share = float64(st.Bytes) * 100 / float64(st.Budget)
	}
	used := f64(m(recorderMetricUsed, "storage budget used", pb.MetricKind_MetricKindPercentage, pb.MetricUnit_MetricUnitPercent), share)
	used.Alerting = alert.Enum()
	used.Range = &pb.MetricRange{Min: &pb.MetricRange_MinDouble{MinDouble: 0}, Max: &pb.MetricRange_MaxDouble{MaxDouble: 100}}

	dropped := u64(m(recorderMetricDropped, "dropped records", pb.MetricKind_MetricKindCount, pb.MetricUnit_MetricUnitCount), st.Dropped)
	if st.Dropped > 0 {
		dropped.Alerting = pb.AlertLevel_AlertLevelWarning.Enum()
	}
	var p uint64
	if st.Paused {
		p = 1
	}
	paused := u64(m(recorderMetricPaused, "recording paused", pb.MetricKind_MetricKindUnspecified, pb.MetricUnit_MetricUnitUnspecified), p)
	if st.Paused {
		paused.Alerting = pb.AlertLevel_AlertLevelWarning.Enum()
	}
	out := []*pb.Metric{bytes, budget, used, dropped, paused,
		u64(m(recorderMetricSegments, "recordings", pb.MetricKind_MetricKindCount, pb.MetricUnit_MetricUnitCount), uint64(st.Segments)), //nolint:gosec // a count
	}
	if st.Min > 0 && st.Max > 0 {
		lo, hi := time.Unix(0, int64(st.Min)), time.Unix(0, int64(st.Max)) //nolint:gosec // ns since 1970
		sec := func(d time.Duration) float64 { return max(d, 0).Seconds() }
		dur := func(id uint32, label string, d time.Duration) *pb.Metric {
			return f64(m(id, label, pb.MetricKind_MetricKindDuration, pb.MetricUnit_MetricUnitSecond), sec(d))
		}
		out = append(out,
			dur(recorderMetricSpan, "recorded span", hi.Sub(lo)),
			dur(recorderMetricOldestAge, "oldest record age", now.Sub(lo)),
			dur(recorderMetricNewestAge, "newest record age", now.Sub(hi)),
		)
	}
	return out
}

// recorderMetricsPublisher publishes the recorder's state on
// recorder.service when it changed, at most every recorderMetricsMin (and
// every recorderMetricsMax regardless, for the ages).
type recorderMetricsPublisher struct {
	s      *WorldServer
	last   history.Stats
	lastAt time.Time
	sent   bool
}

// statsChanged tells whether the recorder's state changed enough to
// publish: storage by a thousandth of the budget, the rest at all. The
// recorded span moves with every change recorded, the metrics' own
// included, so it (like the ages) waits for recorderMetricsMax.
func statsChanged(a, b history.Stats) bool {
	step := max(a.Budget/1000, 1)
	if max(a.Bytes, b.Bytes)-min(a.Bytes, b.Bytes) >= step {
		return true
	}
	a.Bytes, a.Min, a.Max = b.Bytes, b.Min, b.Max
	return a != b
}

// step publishes if due at now; it reports whether it did.
func (p *recorderMetricsPublisher) step(now time.Time) bool {
	r := p.s.history
	if r == nil {
		return false
	}
	st := r.Stats()
	since := now.Sub(p.lastAt)
	if p.sent && (since < recorderMetricsMin || (!statsChanged(p.last, st) && since < recorderMetricsMax)) {
		return false
	}
	p.s.l.RLock()
	_, ok := p.s.head[recorder.ServiceEntity]
	p.s.l.RUnlock()
	if !ok { // not yet published by its builtin: try again next tick
		return false
	}
	p.s.setEntityMetrics(recorder.ServiceEntity, recorderMetrics(st, now))
	p.last, p.lastAt, p.sent = st, now, true
	return true
}

// runRecorderMetrics publishes the recorder's metrics until stop.
func (s *WorldServer) runRecorderMetrics(stop <-chan struct{}) {
	p := &recorderMetricsPublisher{s: s}
	t := time.NewTicker(recorderMetricsTick)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			p.step(now)
		}
	}
}
