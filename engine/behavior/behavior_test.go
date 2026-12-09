package behavior

import (
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

func u32(v uint32) *uint32 { return &v }

func TestTable(t *testing.T) {
	lease := int32(pb.EntityComponent_EntityComponentLease)
	if !IsLocal(lease) || !IsVolatile(lease) || IsSampled(lease) {
		t.Errorf("lease: %+v", Of(lease))
	}
	cfg := (&pb.Entity{}).ProtoReflect().Descriptor().Fields().ByName("config").Number()
	if c := Of(int32(cfg)); !c.Local || c.Volatile {
		t.Errorf("config: %+v", c)
	}
	tmc := (&pb.Entity{}).ProtoReflect().Descriptor().Fields().ByName("target_manual_control").Number()
	if !IsSampled(int32(tmc)) || IsLocal(int32(tmc)) {
		t.Errorf("target_manual_control: %+v", Of(int32(tmc)))
	}
	if k := Of(36).MergeKeys; len(k) != 1 || k[1].Name() != "id" {
		t.Errorf("metric merge keys: %v", k)
	}
	if c := Of(int32(pb.EntityComponent_EntityComponentGeo)); c.Local || c.Volatile || c.Sampled || c.Managed || c.MergeKeys != nil {
		t.Errorf("geo: %+v", c)
	}
}

func TestClearLocal(t *testing.T) {
	e := &pb.Entity{Id: "x", Lease: &pb.Lease{}, Config: &pb.ConfigurationComponent{}, Geo: &pb.GeoSpatialComponent{}}
	ClearLocal(e)
	if e.Lease != nil || e.Config != nil || e.Geo == nil {
		t.Errorf("got %v", e)
	}
}

func TestMergeMetrics(t *testing.T) {
	in := &pb.MetricComponent{Metrics: []*pb.Metric{{Id: u32(3), Label: proto.String("new3")}, {Id: u32(1)}, {Label: proto.String("nokey")}}}
	merged := &pb.Entity{Metric: in}
	existing := &pb.Entity{Metric: &pb.MetricComponent{Metrics: []*pb.Metric{{Id: u32(3), Label: proto.String("old3")}, {Id: u32(2)}, {Label: proto.String("oldnokey")}}}}
	Merge(36, merged, existing)

	var got []string
	for _, m := range merged.Metric.Metrics {
		got = append(got, m.GetLabel()+"@"+string(rune('0'+m.GetId())))
	}
	want := []string{"nokey@0", "@1", "@2", "new3@3"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if len(in.Metrics) != 3 || in.Metrics[0].GetId() != 3 {
		t.Errorf("incoming component modified: %v", in)
	}
}

func TestMergeNoExisting(t *testing.T) {
	in := &pb.MetricComponent{Metrics: []*pb.Metric{{Id: u32(1)}}}
	merged := &pb.Entity{Metric: in}
	Merge(36, merged, &pb.Entity{})
	if merged.Metric != in {
		t.Error("component replaced without anything to merge")
	}
}
