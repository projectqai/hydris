package engine

import (
	"context"
	"crypto/tls"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestNodeStaysAnAssetAcrossRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "world.yaml")
	w := testWorld(map[string]*pb.Entity{})
	w.worldFile = file
	w.InitNodeIdentity()
	id := w.nodeEntity.Id

	now := time.Now()
	for _, e := range []*pb.Entity{
		{Id: id, Configurable: &pb.ConfigurableComponent{}},
		{Id: id, Geo: &pb.GeoSpatialComponent{Latitude: 1}, Lifetime: &pb.Lifetime{
			Fresh: timestamppb.New(now), Until: timestamppb.New(now.Add(time.Minute)),
		}},
	} {
		if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{e}})); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.FlushToFile(); err != nil {
		t.Fatal(err)
	}

	reloaded := testWorld(map[string]*pb.Entity{})
	reloaded.worldFile = file
	if err := reloaded.LoadFromFile(file); err != nil {
		t.Fatal(err)
	}
	e := reloaded.GetHead(id)
	if e == nil {
		t.Fatal("the node must be persisted")
	}
	if e.Symbol == nil || e.Device == nil {
		t.Errorf("the node must keep its symbol and device: %v", e)
	}
}

// Pushes replace the node in head with a merged copy, so later changes to the
// node must land on that copy, not on the entity created at startup.
func TestNodeChangeAfterPushKeepsBoth(t *testing.T) {
	w := testWorld(map[string]*pb.Entity{})
	w.InitNodeIdentity()
	id := w.nodeEntity.Id

	now := time.Now()
	geo := &pb.Entity{Id: id, Geo: &pb.GeoSpatialComponent{Latitude: 49.1}, Lifetime: &pb.Lifetime{
		Fresh: timestamppb.New(now), Until: timestamppb.New(now.Add(time.Minute)),
	}}
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: []*pb.Entity{geo}})); err != nil {
		t.Fatal(err)
	}

	saved := NodeTLSCert
	t.Cleanup(func() { NodeTLSCert = saved })
	NodeTLSCert = &tls.Certificate{Certificate: [][]byte{{1, 2, 3}}}
	w.StampNodeTLSFingerprint()

	res, err := w.GetLocalNode(context.Background(), connect.NewRequest(&pb.GetLocalNodeRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	node := res.Msg.GetEntity()
	if node.GetGeo().GetLatitude() != 49.1 {
		t.Errorf("the pushed position must stay: %v", node.GetGeo())
	}
	if node.GetDevice().GetNode().GetMtlsIdentity() != nodeTLSFingerprint() {
		t.Errorf("the fingerprint must reach the node in head, got %q", node.GetDevice().GetNode().GetMtlsIdentity())
	}
}

func TestNodeSymbolRestored(t *testing.T) {
	w := testWorld(map[string]*pb.Entity{"node.a": {
		Id:     "node.a",
		Device: &pb.DeviceComponent{Node: &pb.NodeDevice{}},
	}})
	w.InitNodeIdentity()
	es := w.head["node.a"]
	if es.entity.Symbol.GetMilStd2525C() != nodeSymbol {
		t.Fatalf("symbol not restored: %v", es.entity.Symbol)
	}
	if !es.isDurable(int32(pb.EntityComponent_EntityComponentSymbol)) {
		t.Error("the restored symbol must be persisted")
	}
}
