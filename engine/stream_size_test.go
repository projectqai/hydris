package engine

import (
	"testing"

	"connectrpc.com/connect"
	pb "github.com/projectqai/proto/go"
)

// A value up to sbMaxValueBytes is written; a larger one rejects its
// request (stream.proto).
func TestWrittenKeysValueSize(t *testing.T) {
	frame := func(n int) *pb.Entity {
		return &pb.Entity{Id: "mic.array", AudioFrame: &pb.AudioFrameComponent{Data: make([]byte, n)}}
	}
	// a second of a microphone array: 16 channels of 48000 int32 samples
	if _, err := writtenKeys(frame(16 * 48000 * 4)); err != nil {
		t.Fatalf("a 3 MB frame: %v", err)
	}
	if _, err := writtenKeys(frame(sbMaxValueBytes)); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("a frame over %d bytes marshalled: got %v, want invalid argument", sbMaxValueBytes, err)
	}
}
