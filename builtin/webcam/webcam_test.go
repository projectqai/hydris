package webcam

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal"
)

// slowCamera is a camera whose close takes a while, as a V4L2 node does
// while the driver stops streaming, and which is busy until it finished.
type slowCamera struct {
	mu      sync.Mutex
	open    bool
	closing chan struct{} // closed when Close is called
	closed  atomic.Bool   // Close finished
}

func (s *slowCamera) platform() hal.Platform {
	return hal.Platform{
		CameraOpen: func(string, hal.CameraOptions) (int64, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.open {
				return 0, errors.New("device or resource busy")
			}
			s.open = true
			s.closing = make(chan struct{})
			s.closed.Store(false)
			return 1, nil
		},
		CameraRead: func(int64) (hal.CameraFrame, error) {
			s.mu.Lock()
			c := s.closing
			s.mu.Unlock()
			<-c
			return hal.CameraFrame{}, errors.New("closed")
		},
		CameraClose: func(int64) error {
			s.mu.Lock()
			close(s.closing)
			s.mu.Unlock()
			time.Sleep(150 * time.Millisecond)
			s.mu.Lock()
			s.open = false
			s.mu.Unlock()
			s.closed.Store(true)
			return nil
		},
	}
}

// capture returns only once its camera is closed: opened again right
// after, it is not busy.
func TestCaptureWaitsForClose(t *testing.T) {
	fake := &slowCamera{}
	saved := hal.P
	hal.P = fake.platform()
	defer func() { hal.P = saved }()

	c := &cam{id: "webcam.test", dev: hal.CameraDevice{ID: "fake"}, logger: slog.Default(), joined: make(chan struct{})}
	cfg := config{Width: 64, Height: 48, MaxFPS: 10}
	for round := range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- c.capture(ctx, cfg) }()
		time.Sleep(50 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("capture did not return")
		}
		if !fake.closed.Load() {
			t.Fatalf("round %d: capture returned before the camera was closed", round)
		}
	}
}
