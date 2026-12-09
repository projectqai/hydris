package rt

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal"
)

func TestResourcesReleaseClosesOnce(t *testing.T) {
	r := newResources()
	var closes atomic.Int32
	release := r.add(func() { closes.Add(1) })
	release()
	release()
	r.closeAll()
	if n := closes.Load(); n != 1 {
		t.Fatalf("closed %d times, want 1", n)
	}
	if n := r.count(); n != 0 {
		t.Fatalf("%d still tracked after release", n)
	}
}

func TestResourcesCloseAllRacesRelease(t *testing.T) {
	for range 200 {
		r := newResources()
		var closes atomic.Int32
		release := r.add(func() { closes.Add(1) })
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); release() }()
		go func() { defer wg.Done(); r.closeAll() }()
		wg.Wait()
		if n := closes.Load(); n != 1 {
			t.Fatalf("closed %d times, want 1", n)
		}
	}
}

func TestResourcesAddAfterCloseAllClosesAtOnce(t *testing.T) {
	r := newResources()
	r.closeAll()
	var closed atomic.Bool
	r.add(func() { closed.Store(true) })
	if !closed.Load() {
		t.Fatal("a resource added after the runtime ended stayed open")
	}
}

// countingConn counts Close calls on a mock connection.
type countingConn struct {
	*mockBLEConn
	closes atomic.Int32
}

func (c *countingConn) Close() error {
	c.closes.Add(1)
	return c.mockBLEConn.Close()
}

// logWaiter reports when the script logged a line containing want.
type logWaiter struct {
	mu   sync.Mutex
	buf  strings.Builder
	want string
	seen chan struct{}
	once sync.Once
}

func (w *logWaiter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if strings.Contains(w.buf.String(), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

// TestRuntimeEndClosesDevices runs a script that opens BLE connections,
// advertisement watches and a serial port and closes only one of them
// itself. When the runtime ends, everything else must be closed, and
// what the script closed must not be closed again.
func TestRuntimeEndClosesDevices(t *testing.T) {
	var conns []*countingConn
	var connsMu sync.Mutex
	savedConnect := ConnectBLEFunc
	ConnectBLEFunc = func(string) (hal.BLEConnection, error) {
		c := &countingConn{mockBLEConn: newMockBLEConn()}
		connsMu.Lock()
		conns = append(conns, c)
		connsMu.Unlock()
		return c, nil
	}
	var watches, unwatches atomic.Int32
	savedWatch := WatchBLEAdvertisementsFunc
	WatchBLEAdvertisementsFunc = func(func(hal.BLEDevice)) func() {
		watches.Add(1)
		return func() { unwatches.Add(1) }
	}
	port, goWriter, _ := newMockSerialPort()
	defer func() { _ = goWriter.Close() }()
	savedSerial := OpenSerialFunc
	OpenSerialFunc = func(string, int) (io.ReadWriteCloser, error) { return port, nil }
	t.Cleanup(func() {
		ConnectBLEFunc = savedConnect
		WatchBLEAdvertisementsFunc = savedWatch
		OpenSerialFunc = savedSerial
	})

	logs := &logWaiter{want: "ready", seen: make(chan struct{})}
	r := New("", WithLogWriter(logs))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- r.RunScript(ctx, "devices.js", `
			const kept = Hydris.bluetooth.requestDevice("AA:AA:AA:AA:AA:AA");
			const server = await kept.gatt.connect();
			const svc = await server.getPrimaryService("180f");
			const ch = await svc.getCharacteristic("2a19");
			await ch.startNotifications();
			await kept.watchAdvertisements();
			Hydris.bluetooth.watchAdvertisements(() => {});
			await Hydris.serial.open("/dev/ttyFAKE");

			const dropped = Hydris.bluetooth.requestDevice("BB:BB:BB:BB:BB:BB");
			await dropped.gatt.connect();
			const gone = new Promise((resolve) => dropped.addEventListener("gattserverdisconnected", resolve));
			dropped.gatt.disconnect();
			await gone;
			console.log("ready");
			setInterval(() => {}, 1000);
		`)
	}()

	select {
	case <-logs.seen:
	case err := <-done:
		t.Fatalf("script ended early: %v\n%s", err, logs.buf.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("script never got ready:\n%s", logs.buf.String())
	}
	connsMu.Lock()
	if len(conns) != 2 || conns[0].closes.Load() != 0 || conns[1].closes.Load() != 1 {
		t.Fatalf("before the end: %d conns, want the first open and the second closed once", len(conns))
	}
	connsMu.Unlock()

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("RunScript: %v", err)
	}

	if n := conns[0].closes.Load(); n != 1 {
		t.Errorf("connection the script kept open: closed %d times, want 1", n)
	}
	if n := conns[1].closes.Load(); n != 1 {
		t.Errorf("connection the script closed itself: closed %d times, want 1", n)
	}
	if w, u := watches.Load(), unwatches.Load(); w != 2 || u != 2 {
		t.Errorf("advertisement watches: %d started, %d stopped, want 2 and 2", w, u)
	}
	port.mu.Lock()
	closed := port.closed
	port.mu.Unlock()
	if !closed {
		t.Error("serial port left open")
	}
}
