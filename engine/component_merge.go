package engine

import (
	"github.com/projectqai/hydris/engine/behavior"
	pb "github.com/projectqai/proto/go"
)

// applyComponentMergers merges the lists of a component that carry a
// merge_key by that key instead of replacing them. Called after mf.Set(sf) so
// that merged already holds the incoming value; existing is the pre-merge
// entity.
func applyComponentMergers(protoNum int32, merged, existing *pb.Entity) {
	behavior.Merge(protoNum, merged, existing)
}
