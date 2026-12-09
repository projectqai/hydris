package engine

import (
	"testing"
	"time"
)

func TestWorldFlushInterval(t *testing.T) {
	for _, tc := range []struct {
		set, want time.Duration
		err       bool
	}{
		{0, defaultWorldFlushInterval, false},
		{time.Minute, time.Minute, false},
		{-time.Second, 0, true},
	} {
		got, err := EngineConfig{WorldFlushInterval: tc.set}.worldFlushInterval()
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("WorldFlushInterval %s: %s, %v; want %s, error %t", tc.set, got, err, tc.want, tc.err)
		}
	}
}

func TestStartEngineRefusesANegativeWorldFlushInterval(t *testing.T) {
	if _, _, err := StartEngineServer(t.Context(), EngineConfig{WorldFlushInterval: -time.Second}); err == nil {
		t.Fatal("started with a flush interval of -1s, want an error")
	}
}
