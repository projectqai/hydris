// Package hal provides hardware access (BLE, serial, camera) via a
// platform-specific backend. On Linux/Windows the backend is compiled in.
// On macOS it loads a Swift dylib via purego. On Android it uses gomobile.
//
// Address conventions:
//   - BLE addresses are normalized to lowercase at the HAL boundary.
//     The format is platform-dependent: colon-separated MAC on Linux
//     and Android (e.g. "aa:bb:cc:dd:ee:ff"), UUID on macOS.
//   - Platform backends that require a different case (e.g. Android
//     needs uppercase MACs) must convert internally.
package hal

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
)

// RunMain runs fn as the body of the program and exits when it returns. Call it
// from main, so that platforms which need the main thread can have it.
func RunMain(fn func()) {
	if P.MainThread == nil {
		fn()
		return
	}
	go func() {
		fn()
		os.Exit(0)
	}()
	P.MainThread()
}

// ReadSensors returns a snapshot of all available no-permission sensors.
// Returns nil if the platform does not support sensor reading.
func ReadSensors() []SensorReading {
	if P.ReadSensors == nil {
		return nil
	}
	return P.ReadSensors()
}

// LocationSupported reports whether this platform can locate the device.
func LocationSupported() bool {
	return P.LocationWatch != nil
}

// AutoLocationAccuracy returns the accuracy that suits this platform best.
func AutoLocationAccuracy() LocationAccuracy {
	if P.LocationAuto == "" {
		return LocationCoarse
	}
	return P.LocationAuto
}

// WatchLocation delivers position fixes of the device until stopped.
func WatchLocation(accuracy LocationAccuracy, onFix func(Location), onLost func()) (stop func()) {
	if P.LocationWatch == nil {
		return func() {}
	}
	return P.LocationWatch(accuracy, onFix, onLost)
}

// WatchSerial starts serial port discovery. The callback receives full
// snapshots whenever the port list changes. Returns a stop function.
func WatchSerial(cb func(ports []SerialPort)) (stop func()) {
	if P.SerialWatch == nil {
		return func() {}
	}
	return P.SerialWatch(cb)
}

// WatchBLE starts BLE scanning. The callback receives periodic snapshots.
func WatchBLE(serviceUUIDs []string, cb func(devices []BLEDevice)) (stop func()) {
	if P.BLEWatch == nil {
		return func() {}
	}
	return P.BLEWatch(serviceUUIDs, func(devices []BLEDevice) {
		for i := range devices {
			for j := range devices[i].ServiceUUIDs {
				devices[i].ServiceUUIDs[j] = strings.ToLower(devices[i].ServiceUUIDs[j])
			}
			for j := range devices[i].ServiceData {
				devices[i].ServiceData[j].UUID = strings.ToLower(devices[i].ServiceData[j].UUID)
			}
			devices[i].Address = strings.ToLower(devices[i].Address)
		}
		cb(devices)
	})
}

// WatchBLEAdvertisements delivers each received advertisement as it
// arrives, including manufacturer and service data. Returns a stop
// function; it is a no-op where the platform lacks support.
func WatchBLEAdvertisements(cb func(BLEDevice)) (stop func()) {
	if P.BLEWatchAdvertisements == nil {
		return func() {}
	}
	return P.BLEWatchAdvertisements(func(d BLEDevice) {
		// Every watcher gets the same advertisement: each takes its own
		// slices before changing them, and keeps them, as it may read them
		// later on another goroutine.
		d.ServiceUUIDs = slices.Clone(d.ServiceUUIDs)
		for j := range d.ServiceUUIDs {
			d.ServiceUUIDs[j] = strings.ToLower(d.ServiceUUIDs[j])
		}
		d.ServiceData = slices.Clone(d.ServiceData)
		for j := range d.ServiceData {
			d.ServiceData[j].UUID = strings.ToLower(d.ServiceData[j].UUID)
		}
		d.ManufacturerData = slices.Clone(d.ManufacturerData)
		d.Address = strings.ToLower(d.Address)
		cb(d)
	})
}

// AdvertiseMDNS announces a DNS-SD service instance on the local network.
func AdvertiseMDNS(instance, service string, port int, txt map[string]string) (stop func(), err error) {
	if P.MDNSAdvertise == nil {
		return nil, fmt.Errorf("mDNS not supported on this platform")
	}
	return P.MDNSAdvertise(instance, service, port, txt)
}

// WatchMDNS starts DNS-SD discovery; the callback receives full peer snapshots.
func WatchMDNS(service string, cb func(peers []MDNSPeer)) (stop func(), err error) {
	if P.MDNSBrowse == nil {
		return nil, fmt.Errorf("mDNS not supported on this platform")
	}
	return P.MDNSBrowse(service, cb)
}

// OpenSerial opens a serial port and returns an io.ReadWriteCloser.
func OpenSerial(path string, baudRate int) (io.ReadWriteCloser, error) {
	if P.SerialOpen == nil {
		return nil, fmt.Errorf("serial not supported on this platform")
	}
	handle, err := P.SerialOpen(path, baudRate)
	if err != nil {
		return nil, err
	}
	return &serialHandle{handle: handle}, nil
}

// ConnectBLE establishes a GATT connection and returns a BLEConnection.
func ConnectBLE(address string) (BLEConnection, error) {
	if P.BLEConnect == nil {
		return nil, fmt.Errorf("BLE not supported on this platform")
	}
	handle, err := P.BLEConnect(address)
	if err != nil {
		return nil, err
	}
	bh := &bleHandle{handle: handle, subs: make(map[string]*bleSub), disconnected: make(chan struct{})}
	if P.BLEOnDisconnect != nil {
		P.BLEOnDisconnect(handle, func() {
			bh.closeDisconnected()
		})
	}
	return bh, nil
}

// WatchJoysticks starts joystick discovery. The callback receives full snapshots
// whenever the set of connected devices changes.
func WatchJoysticks(cb func(devices []JoystickDevice)) (stop func()) {
	if P.JoystickWatch == nil {
		return func() {}
	}
	return P.JoystickWatch(cb)
}

// Joystick is an open joystick.
type Joystick struct{ handle int64 }

// OpenJoystick opens a discovered joystick by its ID.
func OpenJoystick(id string) (*Joystick, error) {
	if P.JoystickOpen == nil {
		return nil, fmt.Errorf("joysticks not supported on this platform")
	}
	handle, err := P.JoystickOpen(id)
	if err != nil {
		return nil, err
	}
	return &Joystick{handle: handle}, nil
}

// Read returns the latest state without blocking, and an error once the device
// is gone.
func (j *Joystick) Read() (JoystickState, error) { return P.JoystickRead(j.handle) }

func (j *Joystick) Close() error { return P.JoystickClose(j.handle) }

// WatchCameras starts camera discovery. The callback receives full snapshots
// whenever the set of connected cameras changes.
func WatchCameras(cb func(devices []CameraDevice)) (stop func()) {
	if P.CameraWatch == nil {
		return func() {}
	}
	return P.CameraWatch(cb)
}

// CamerasSupported says whether this platform can capture from cameras.
func CamerasSupported() bool { return P.CameraOpen != nil }

// Camera is an open camera.
type Camera struct{ handle int64 }

// OpenCamera opens a discovered camera by its ID.
func OpenCamera(id string, opts CameraOptions) (*Camera, error) {
	if P.CameraOpen == nil {
		return nil, fmt.Errorf("cameras not supported on this platform")
	}
	handle, err := P.CameraOpen(id, opts)
	if err != nil {
		return nil, err
	}
	return &Camera{handle: handle}, nil
}

// Read blocks until the next frame. Frames that arrived while the caller was
// busy are dropped: Read returns the newest.
func (c *Camera) Read() (CameraFrame, error) { return P.CameraRead(c.handle) }

func (c *Camera) Close() error { return P.CameraClose(c.handle) }

// CameraControls lists the controls a camera offers, with their values now.
// None on a platform without them.
func CameraControls(id string) ([]CameraControl, error) {
	if P.CameraControls == nil {
		return nil, nil
	}
	return P.CameraControls(id)
}

// SetCameraControls sets controls of a camera by Key. It sets every one it
// can and fails with the ones it could not.
func SetCameraControls(id string, values map[string]int64) error {
	if len(values) == 0 {
		return nil
	}
	if P.CameraSetControls == nil {
		return fmt.Errorf("camera controls not supported on this platform")
	}
	return P.CameraSetControls(id, values)
}

// serialHandle wraps a platform serial handle as io.ReadWriteCloser.
// SerialRead returns chunks; we buffer them for Go's io.Reader interface.
type serialHandle struct {
	handle  int64
	pending []byte
}

// A platform read may return no bytes when it times out, so that a close can end it; Read waits on.
func (s *serialHandle) Read(buf []byte) (int, error) {
	for len(s.pending) == 0 {
		data, err := P.SerialRead(s.handle, len(buf))
		if err != nil {
			return 0, err
		}
		s.pending = data
	}
	n := copy(buf, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *serialHandle) Write(data []byte) (int, error) { return P.SerialWrite(s.handle, data) }
func (s *serialHandle) Close() error                   { return P.SerialClose(s.handle) }

// bleHandle wraps a platform BLE handle as BLEConnection.
type bleHandle struct {
	handle       int64
	mu           sync.Mutex
	subs         map[string]*bleSub
	disconnected chan struct{}
	disconnOnce  sync.Once
}

// bleSub is a notification subscription. The channel is closed exactly
// once, under mu, so a late platform callback never sends on it.
type bleSub struct {
	mu     sync.Mutex
	ch     chan []byte
	closed bool
}

func (s *bleSub) send(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- data:
	default:
	}
}

func (s *bleSub) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

func (b *bleHandle) ReadCharacteristic(uuid string) ([]byte, error) {
	return P.BLERead(b.handle, uuid)
}

func (b *bleHandle) WriteCharacteristic(uuid string, data []byte) error {
	return P.BLEWrite(b.handle, uuid, data)
}

func (b *bleHandle) WriteCharacteristicWithResponse(uuid string, data []byte) error {
	if P.BLEWriteWithResponse == nil {
		return P.BLEWrite(b.handle, uuid, data)
	}
	return P.BLEWriteWithResponse(b.handle, uuid, data)
}

func (b *bleHandle) Subscribe(uuid string) (<-chan []byte, error) {
	sub := &bleSub{ch: make(chan []byte, 64)}
	err := P.BLESubscribe(b.handle, uuid, sub.send)
	if err != nil {
		sub.close()
		return nil, err
	}
	b.mu.Lock()
	b.subs[uuid] = sub
	b.mu.Unlock()
	return sub.ch, nil
}

func (b *bleHandle) Unsubscribe(uuid string) error {
	b.mu.Lock()
	sub := b.subs[uuid]
	delete(b.subs, uuid)
	b.mu.Unlock()
	err := P.BLEUnsubscribe(b.handle, uuid)
	if sub != nil {
		sub.close()
	}
	return err
}

func (b *bleHandle) Disconnected() <-chan struct{} {
	return b.disconnected
}

// closeDisconnected marks the connection gone and ends all
// notification streams so readers do not block forever.
func (b *bleHandle) closeDisconnected() {
	b.disconnOnce.Do(func() { close(b.disconnected) })
	b.mu.Lock()
	subs := b.subs
	b.subs = make(map[string]*bleSub)
	b.mu.Unlock()
	for _, sub := range subs {
		sub.close()
	}
}

func (b *bleHandle) Close() error {
	b.mu.Lock()
	uuids := make([]string, 0, len(b.subs))
	for uuid := range b.subs {
		uuids = append(uuids, uuid)
	}
	b.mu.Unlock()
	for _, uuid := range uuids {
		_ = b.Unsubscribe(uuid)
	}
	b.closeDisconnected()
	return P.BLEDisconnect(b.handle)
}

// StreamAdapter flattens a BLEConnection into an io.ReadWriteCloser
// using fixed characteristic UUIDs for read (subscribe) and write.
type StreamAdapter struct {
	conn      BLEConnection
	writeUUID string
	notifyCh  <-chan []byte
	pending   []byte
	closed    chan struct{}
	once      sync.Once
}

// NewStreamAdapter subscribes to readUUID for incoming data and writes to writeUUID.
func NewStreamAdapter(conn BLEConnection, writeUUID, readUUID string) (*StreamAdapter, error) {
	ch, err := conn.Subscribe(readUUID)
	if err != nil {
		return nil, err
	}
	return &StreamAdapter{
		conn:      conn,
		writeUUID: writeUUID,
		notifyCh:  ch,
		closed:    make(chan struct{}),
	}, nil
}

func (s *StreamAdapter) Read(p []byte) (int, error) {
	if len(s.pending) > 0 {
		n := copy(p, s.pending)
		s.pending = s.pending[n:]
		return n, nil
	}
	select {
	case data, ok := <-s.notifyCh:
		if !ok {
			return 0, io.EOF
		}
		n := copy(p, data)
		if n < len(data) {
			s.pending = data[n:]
		}
		return n, nil
	case <-s.closed:
		return 0, io.EOF
	}
}

func (s *StreamAdapter) Write(p []byte) (int, error) {
	if err := s.conn.WriteCharacteristic(s.writeUUID, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *StreamAdapter) Close() error {
	s.once.Do(func() { close(s.closed) })
	return s.conn.Close()
}
