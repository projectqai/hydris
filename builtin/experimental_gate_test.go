package builtin

import (
	"context"
	"log/slog"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/structpb"
)

// TestWhileExperimental: the builtin waits for the mode, runs while it is on and is
// cancelled when it goes off.
func TestWhileExperimental(t *testing.T) {
	modes := make(chan bool)
	watch := func(ctx context.Context, out chan<- bool) error {
		for {
			select {
			case v := <-modes:
				out <- v
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}

	started := make(chan struct{}, 4)
	stopped := make(chan struct{}, 4)
	run := whileExperimental(watch, func(ctx context.Context, _ *slog.Logger, _ string) error {
		started <- struct{}{}
		<-ctx.Done()
		stopped <- struct{}{}
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.Default(), "") }()

	modes <- false
	select {
	case <-started:
		t.Fatal("ran while the mode is off")
	case <-time.After(50 * time.Millisecond):
	}

	modes <- true
	wait(t, started, "start after the mode went on")
	modes <- true
	select {
	case <-started:
		t.Fatal("restarted on a repeated on")
	case <-time.After(50 * time.Millisecond):
	}
	modes <- false
	wait(t, stopped, "stop after the mode went off")
	modes <- true
	wait(t, started, "start again")

	cancel()
	wait(t, stopped, "stop on cancel")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("did not return after cancel")
	}
}

// TestExperimentalEnabled: only config enabled: true turns the mode on.
func TestExperimentalEnabled(t *testing.T) {
	cfg := func(v map[string]any) *pb.Entity {
		s, _ := structpb.NewStruct(v)
		return &pb.Entity{Id: ExperimentalEntity, Config: &pb.ConfigurationComponent{Value: s}}
	}
	for name, c := range map[string]struct {
		e  *pb.Entity
		on bool
	}{
		"no entity":      {nil, false},
		"no config":      {&pb.Entity{Id: ExperimentalEntity}, false},
		"enabled false":  {cfg(map[string]any{"enabled": false}), false},
		"enabled string": {cfg(map[string]any{"enabled": "true"}), false},
		"enabled true":   {cfg(map[string]any{"enabled": true}), true},
	} {
		if got := experimentalEnabled(c.e); got != c.on {
			t.Errorf("%s: got %v, want %v", name, got, c.on)
		}
	}
}

func wait(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting to " + what)
	}
}
