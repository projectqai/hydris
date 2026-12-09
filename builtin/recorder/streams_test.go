package recorder

import (
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// Only this node's entities are read: reading remote ones would keep their
// federation links pulling all the time.
func TestIsLocal(t *testing.T) {
	on := func(node string) *pb.Entity {
		return &pb.Entity{Id: "cam", Controller: &pb.Controller{Node: proto.String(node)}}
	}
	for _, c := range []struct {
		e     *pb.Entity
		local string
		want  bool
	}{
		{on("a"), "a", true},
		{on("b"), "a", false},
		{&pb.Entity{Id: "cam"}, "a", true}, // not stamped: written here
		{on("b"), "", true},                // no node id: all of them
	} {
		if got := isLocal(c.e, c.local); got != c.want {
			t.Errorf("isLocal(node %q, local %q) = %v", c.e.GetController().GetNode(), c.local, got)
		}
	}
}
