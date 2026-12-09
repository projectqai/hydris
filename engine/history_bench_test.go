package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// benchTrack is a radar track of typical size: position, symbol, track,
// detection and classification.
func benchTrack(id string, i int) *pb.Entity {
	now := time.Now()
	return &pb.Entity{
		Id:     id,
		Label:  proto.String("track " + id),
		Geo:    &pb.GeoSpatialComponent{Latitude: 52 + float64(i%1000)*1e-4, Longitude: 13 + float64(i%777)*1e-4, Altitude: proto.Float64(120)},
		Symbol: &pb.SymbolComponent{MilStd2525C: "SHAPMF----*****"},
		Track:  &pb.TrackComponent{Tracker: proto.String("radar.1")},
		Detection: &pb.DetectionComponent{
			DetectorEntityId: proto.String("radar.1"),
		},
		Lifetime: &pb.Lifetime{Fresh: timestamppb.New(now), Until: timestamppb.New(now.Add(30 * time.Second))},
	}
}

func fillWorld(b *testing.B, w *WorldServer, n int) {
	b.Helper()
	for i := 0; i < n; i += 500 {
		var batch []*pb.Entity
		for j := i; j < min(i+500, n); j++ {
			batch = append(batch, benchTrack(fmt.Sprintf("t%d", j), j))
		}
		if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: batch})); err != nil {
			b.Fatal(err)
		}
	}
}

func benchRecorder(b *testing.B, w *WorldServer) func() {
	stop := make(chan struct{})
	w.historyDir = b.TempDir()
	if err := w.startRecorder(history.Options{Dir: w.historyDir, Limit: "10GB"}, stop); err != nil {
		b.Fatal(err)
	}
	r := w.history
	return func() {
		b.ReportMetric(float64(r.Stats().Dropped), "dropped")
		close(stop)
		<-r.Done()
	}
}

// Push of one updated track into a world of 10k entities, recorder off and on.
func BenchmarkPushRecorder(b *testing.B) {
	for _, on := range []bool{false, true} {
		b.Run(fmt.Sprintf("recorder=%v", on), func(b *testing.B) {
			w := NewWorldServer()
			w.nodeID = "bench"
			fillWorld(b, w, 10_000)
			if on {
				defer benchRecorder(b, w)()
				time.Sleep(200 * time.Millisecond) // first keyframe
			}
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				e := benchTrack(fmt.Sprintf("t%d", i%10_000), i)
				if _, err := w.Push(ctx, connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{e}})); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Time the keyframe holds the world lock, by world size.
func BenchmarkKeyframeLockHold(b *testing.B) {
	for _, n := range []int{1_000, 10_000, 50_000} {
		b.Run(fmt.Sprintf("entities=%d", n), func(b *testing.B) {
			w := NewWorldServer()
			w.nodeID = "bench"
			fillWorld(b, w, n)
			var size int
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				w.historySnapshot(func(marshal func(time.Time) ([]byte, error)) {
					d, _ := marshal(time.Now())
					size = len(d)
				})
			}
			b.ReportMetric(float64(size)/1e6, "MB")
		})
	}
}
