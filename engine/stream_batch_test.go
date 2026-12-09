package engine

import (
	"testing"

	pb "github.com/projectqai/proto/go"
)

// A reader that fell behind gets what it missed in several responses, each
// within sbMaxBatchBytes, never one too large for a client to take (a gRPC
// client refuses more than 4 MB by default). A single value larger than the
// cap goes alone.
func TestReaderBatchesByBytes(t *testing.T) {
	r := &sbReader{}
	frame := func(at int64, size int) *sbValue {
		return &sbValue{e: &pb.Entity{Id: "cam"}, at: at, size: size}
	}
	// a backlog of 100 frames of 100 kB: 10 MB, once 4 MB ended the read
	for i := range 100 {
		r.queue = append(r.queue, frame(int64(i+1), 100<<10))
	}
	total := 0
	for len(r.queue) > 0 {
		values, _ := r.pop(sbMaxBatch)
		if len(values) == 0 {
			t.Fatal("no progress")
		}
		if bytes := len(values) * 100 << 10; bytes > sbMaxBatchBytes {
			t.Fatalf("a response of %d bytes, over %d", bytes, sbMaxBatchBytes)
		}
		total += len(values)
	}
	if total != 100 {
		t.Fatalf("%d values handed out, want 100", total)
	}

	// one value over the cap is handed out alone, not held back for good
	r.queue = []*sbValue{frame(200, 3*sbMaxBatchBytes), frame(201, 10)}
	if values, _ := r.pop(sbMaxBatch); len(values) != 1 {
		t.Fatalf("%d values with a large first one, want it alone", len(values))
	}
	if values, _ := r.pop(sbMaxBatch); len(values) != 1 {
		t.Fatalf("%d values after it, want 1", len(values))
	}
}
