package behavior

import (
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

func TestWithoutVolatile(t *testing.T) {
	plain := &pb.Entity{Id: "a", Label: proto.String("a")}
	if WithoutVolatile(plain) != plain {
		t.Error("an entity without volatile components is not copied")
	}
	e := &pb.Entity{Id: "cam", Label: proto.String("cam"), Lease: &pb.Lease{}, Stream: &pb.StreamComponent{}, Video: &pb.VideoComponent{Codec: "avc1"}}
	got := WithoutVolatile(e)
	if got.Lease != nil || got.Stream != nil {
		t.Errorf("volatile components kept: %v", got)
	}
	if got.Video == nil || got.GetLabel() != "cam" {
		t.Errorf("other components lost: %v", got)
	}
	if e.Lease == nil || e.Stream == nil {
		t.Error("the entity given was changed")
	}
}
