//go:build android

package hal

import (
	"testing"
	"time"
)

func setTestBLEOps(t *testing.T, connect func(string) (int64, error)) {
	t.Helper()
	saved := P
	t.Cleanup(func() { P = saved })
	SetBLEOps(connect,
		func(int64) error { return nil },
		func(int64, string) ([]byte, error) { return nil, nil },
		func(int64, string, []byte) error { return nil },
		func(int64, string, []byte) error { return nil },
		func(int64, string) error { return nil },
		func(int64, string) error { return nil },
	)
}

// A link can drop between Kotlin's connect returning and ConnectBLE
// registering its disconnect callback. The connection must still end, or
// its readers block forever.
func TestBLEDropBeforeCallbackRegistered(t *testing.T) {
	const handle = 9001
	setTestBLEOps(t, func(string) (int64, error) {
		androidHandler{}.OnBLEDisconnect(handle) // the drop, before connect returns
		return handle, nil
	})
	conn, err := ConnectBLE("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-conn.Disconnected():
	case <-time.After(time.Second):
		t.Fatal("connection that dropped while connecting never reported it")
	}
}

func TestBLEDisconnectAfterRegistered(t *testing.T) {
	const handle = 9002
	setTestBLEOps(t, func(string) (int64, error) { return handle, nil })
	conn, err := ConnectBLE("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-conn.Disconnected():
		t.Fatal("disconnected before the drop")
	default:
	}
	androidHandler{}.OnBLEDisconnect(handle)
	select {
	case <-conn.Disconnected():
	case <-time.After(time.Second):
		t.Fatal("drop not reported")
	}
	androidMu.Lock()
	defer androidMu.Unlock()
	if androidDropped[handle] || androidDisconnectCbs[handle] != nil {
		t.Fatal("state left behind for a handled drop")
	}
}

// Handles past the BMP surrogates used to collapse onto one key.
func TestNotifyKeyDistinct(t *testing.T) {
	seen := map[string]int64{}
	for _, h := range []int64{1, 55296, 55297, 57343, 0x110000, 0x110001} {
		k := notifyKey(h, "2a19")
		if prev, ok := seen[k]; ok {
			t.Fatalf("handles %d and %d share key %q", prev, h, k)
		}
		seen[k] = h
	}
}
