package goclient

import (
	"testing"

	pb "github.com/projectqai/proto/go"
)

func TestStreamReaders(t *testing.T) {
	sc := &pb.StreamComponent{Streams: []*pb.StreamComponent_Stream{
		{Component: pb.EntityComponent_EntityComponentVideo},
		{Component: pb.EntityComponent_EntityComponentVideoFrame, Readers: []string{"a", "b"}},
	}}
	if got := StreamReaders(sc, pb.EntityComponent_EntityComponentVideoFrame); len(got) != 2 {
		t.Errorf("readers %v", got)
	}
	if got := StreamReaders(nil, pb.EntityComponent_EntityComponentImage); got != nil {
		t.Errorf("none: %v", got)
	}
}
