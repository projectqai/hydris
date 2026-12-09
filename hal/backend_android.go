//go:build android

package hal

import (
	"encoding/json"
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// On Android, the Platform functions are wired by the android/ package
// which calls SetPlatformFunc for each capability. The android/ package
// defines the gomobile-visible interfaces (PlatformBLE, PlatformSerial).

var (
	androidMu            sync.Mutex
	androidSerialCb      func([]SerialPort)
	androidBLECb         func([]BLEDevice)
	androidAdvCbs        = make(map[int]func(BLEDevice))
	androidAdvNext       int
	androidMDNSCb        func([]MDNSPeer)
	androidLocationCb    func(Location)
	androidLocationLost  func()
	androidNotifyCbs     = make(map[string]func([]byte))
	androidDisconnectCbs = make(map[int64]func())
	// Links that dropped before their disconnect callback was registered:
	// Kotlin may report the drop between connect returning and
	// ConnectBLE registering, and the callback must still run.
	androidDropped = make(map[int64]bool)
)

// androidHandler implements the Handler interface from the android/ package.
// Kotlin calls these methods to push events into Go.
type androidHandler struct{}

func (androidHandler) OnSerialPorts(portsJSON string) {
	var ports []SerialPort
	if err := json.Unmarshal([]byte(portsJSON), &ports); err != nil {
		return
	}
	androidMu.Lock()
	cb := androidSerialCb
	androidMu.Unlock()
	if cb != nil {
		cb(ports)
	}
}

func (androidHandler) OnBLEDevices(devicesJSON string) {
	var devices []BLEDevice
	if err := json.Unmarshal([]byte(devicesJSON), &devices); err != nil {
		return
	}
	androidMu.Lock()
	cb := androidBLECb
	androidMu.Unlock()
	if cb != nil {
		cb(devices)
	}
}

// OnBLEAdvertisement delivers one received advertisement (JSON BLEDevice).
func (androidHandler) OnBLEAdvertisement(deviceJSON string) {
	var d BLEDevice
	if err := json.Unmarshal([]byte(deviceJSON), &d); err != nil {
		return
	}
	androidMu.Lock()
	cbs := make([]func(BLEDevice), 0, len(androidAdvCbs))
	for _, cb := range androidAdvCbs {
		cbs = append(cbs, cb)
	}
	androidMu.Unlock()
	for _, cb := range cbs {
		cb(d)
	}
}

func (androidHandler) OnMDNSPeers(peersJSON string) {
	var peers []MDNSPeer
	if err := json.Unmarshal([]byte(peersJSON), &peers); err != nil {
		return
	}
	androidMu.Lock()
	cb := androidMDNSCb
	androidMu.Unlock()
	if cb != nil {
		cb(peers)
	}
}

func (androidHandler) OnLocation(locationJSON string) {
	var location Location
	if err := json.Unmarshal([]byte(locationJSON), &location); err != nil {
		return
	}
	androidMu.Lock()
	cb := androidLocationCb
	androidMu.Unlock()
	if cb != nil {
		cb(location)
	}
}

func (androidHandler) OnLocationLost() {
	androidMu.Lock()
	cb := androidLocationLost
	androidMu.Unlock()
	if cb != nil {
		cb()
	}
}

func (androidHandler) OnBLENotification(handle int64, charUUID string, data []byte) {
	key := notifyKey(handle, charUUID)
	androidMu.Lock()
	cb := androidNotifyCbs[key]
	androidMu.Unlock()
	if cb != nil {
		// gomobile may reuse the backing byte array
		buf := make([]byte, len(data))
		copy(buf, data)
		cb(buf)
	}
}

func (androidHandler) OnBLEDisconnect(handle int64) {
	androidMu.Lock()
	cb, ok := androidDisconnectCbs[handle]
	delete(androidDisconnectCbs, handle)
	if !ok {
		androidDropped[handle] = true
	}
	androidMu.Unlock()
	if cb != nil {
		cb()
	}
}

func notifyKey(handle int64, charUUID string) string {
	return strconv.FormatInt(handle, 10) + ":" + charUUID
}

// GetHandler returns the Go-side event handler for Kotlin to call.
func GetHandler() androidHandler {
	return androidHandler{}
}

// SetLocation is called by the android/ package to wire device location. Coarse
// is the automatic choice: it needs no GNSS, which costs the most battery.
func SetLocation(start func(accuracy string), stop func()) {
	P.LocationAuto = LocationCoarse
	P.LocationWatch = func(accuracy LocationAccuracy, onFix func(Location), onLost func()) func() {
		androidMu.Lock()
		androidLocationCb = onFix
		androidLocationLost = onLost
		androidMu.Unlock()
		start(string(accuracy))
		return func() {
			stop()
			androidMu.Lock()
			androidLocationCb = nil
			androidLocationLost = nil
			androidMu.Unlock()
		}
	}
}

// SetSerialWatch is called by the android/ package to wire serial discovery.
func SetSerialWatch(start func(), stop func()) {
	P.SerialWatch = func(cb func([]SerialPort)) func() {
		androidMu.Lock()
		androidSerialCb = cb
		androidMu.Unlock()
		start()
		return func() {
			androidMu.Lock()
			androidSerialCb = nil
			androidMu.Unlock()
			stop()
		}
	}
}

// SetBLEWatch is called by the android/ package to wire BLE discovery.
// Snapshot and per-advertisement watchers share one platform scan,
// which runs while at least one of them is active.
func SetBLEWatch(start func(), stop func()) {
	scan := &sharedScan{start: start, stop: stop}
	acquire, release := scan.acquire, scan.release

	P.BLEWatch = func(_ []string, cb func([]BLEDevice)) func() {
		androidMu.Lock()
		androidBLECb = cb
		androidMu.Unlock()
		acquire()
		var once sync.Once
		return func() {
			once.Do(func() {
				androidMu.Lock()
				androidBLECb = nil
				androidMu.Unlock()
				release()
			})
		}
	}
	P.BLEWatchAdvertisements = func(cb func(BLEDevice)) func() {
		androidMu.Lock()
		id := androidAdvNext
		androidAdvNext++
		androidAdvCbs[id] = cb
		androidMu.Unlock()
		acquire()
		var once sync.Once
		return func() {
			once.Do(func() {
				androidMu.Lock()
				delete(androidAdvCbs, id)
				androidMu.Unlock()
				release()
			})
		}
	}
}

// SetBLEOps wires the BLE connection operations.
func SetBLEOps(
	connect func(string) (int64, error),
	disconnect func(int64) error,
	read func(int64, string) ([]byte, error),
	write func(int64, string, []byte) error,
	writeWithResponse func(int64, string, []byte) error,
	subscribe func(int64, string) error,
	unsubscribe func(int64, string) error,
) {
	P.BLEConnect = func(address string) (int64, error) {
		return connect(strings.ToUpper(address))
	}
	P.BLEDisconnect = disconnect
	P.BLERead = read
	P.BLEWrite = write
	P.BLEWriteWithResponse = writeWithResponse
	P.BLESubscribe = func(handle int64, charUUID string, cb func([]byte)) error {
		key := notifyKey(handle, charUUID)
		androidMu.Lock()
		androidNotifyCbs[key] = cb
		androidMu.Unlock()
		return subscribe(handle, charUUID)
	}
	P.BLEUnsubscribe = func(handle int64, charUUID string) error {
		key := notifyKey(handle, charUUID)
		androidMu.Lock()
		delete(androidNotifyCbs, key)
		androidMu.Unlock()
		return unsubscribe(handle, charUUID)
	}
	P.BLEOnDisconnect = func(handle int64, cb func()) {
		androidMu.Lock()
		dropped := androidDropped[handle]
		if dropped {
			delete(androidDropped, handle)
		} else {
			androidDisconnectCbs[handle] = cb
		}
		androidMu.Unlock()
		if dropped {
			cb()
		}
	}
}

// SetMDNS is called by the android/ package to wire mDNS (NsdManager).
func SetMDNS(
	register func(instance, service string, port int, txtJSON string),
	unregister func(),
	startBrowse func(service string),
	stopBrowse func(),
) {
	P.MDNSAdvertise = func(instance, service string, port int, txt map[string]string) (func(), error) {
		txtJSON, err := json.Marshal(txt)
		if err != nil {
			return nil, err
		}
		register(instance, service, port, string(txtJSON))
		return unregister, nil
	}
	P.MDNSBrowse = func(service string, cb func([]MDNSPeer)) (func(), error) {
		androidMu.Lock()
		androidMDNSCb = cb
		androidMu.Unlock()
		startBrowse(service)
		return func() {
			androidMu.Lock()
			androidMDNSCb = nil
			androidMu.Unlock()
			stopBrowse()
		}, nil
	}
}

// SetSensors wires the sensor reading function.
// The provided function returns a JSON-encoded []SensorReading snapshot.
func SetSensors(read func() string) {
	P.ReadSensors = func() []SensorReading {
		data := read()
		if data == "" {
			return nil
		}
		var readings []SensorReading
		if err := json.Unmarshal([]byte(data), &readings); err != nil {
			return nil
		}
		return readings
	}
}

// SetMulticastLock is called by the android/ package to wire Wi-Fi's multicast
// lock. The Kotlin side counts acquisitions.
func SetMulticastLock(acquire, release func()) {
	P.MulticastLock = func() func() {
		acquire()
		var once sync.Once
		return func() { once.Do(release) }
	}
}

// SetTAK is called by the android/ package to wire the TAK app integration.
func SetTAK(app func() string, importFile func(filename string, data []byte) error) {
	P.TAKApp = app
	P.TAKImport = importFile
}

// SetJoystick wires gamepad access. list returns a JSON-encoded []JoystickDevice
// snapshot; read returns a JSON-encoded JoystickState, empty once the device is gone.
func SetJoystick(list func() string, read func(string) string) {
	devices := func() []JoystickDevice {
		var d []JoystickDevice
		if err := json.Unmarshal([]byte(list()), &d); err != nil {
			return nil
		}
		return d
	}
	var mu sync.Mutex
	handles := map[int64]string{}
	var next int64

	P.JoystickWatch = func(cb func([]JoystickDevice)) (stop func()) {
		done := make(chan struct{})
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			var last []JoystickDevice
			first := true
			for {
				d := devices()
				if first || !slices.Equal(d, last) {
					cb(d)
					last, first = d, false
				}
				select {
				case <-done:
					return
				case <-t.C:
				}
			}
		}()
		var once sync.Once
		return func() { once.Do(func() { close(done) }) }
	}
	P.JoystickOpen = func(id string) (int64, error) {
		if !slices.ContainsFunc(devices(), func(d JoystickDevice) bool { return d.ID == id }) {
			return 0, fmt.Errorf("joystick %s is not connected", id)
		}
		mu.Lock()
		defer mu.Unlock()
		next++
		handles[next] = id
		return next, nil
	}
	P.JoystickRead = func(handle int64) (JoystickState, error) {
		mu.Lock()
		id, ok := handles[handle]
		mu.Unlock()
		if !ok {
			return JoystickState{}, fmt.Errorf("joystick not open")
		}
		data := read(id)
		if data == "" {
			return JoystickState{}, fmt.Errorf("joystick gone")
		}
		var st JoystickState
		if err := json.Unmarshal([]byte(data), &st); err != nil {
			return JoystickState{}, err
		}
		return st, nil
	}
	P.JoystickClose = func(handle int64) error {
		mu.Lock()
		delete(handles, handle)
		mu.Unlock()
		return nil
	}
}

// SetSerialOps wires the serial I/O operations.
func SetSerialOps(
	open func(string, int) (int64, error),
	read func(int64, int) ([]byte, error),
	write func(int64, []byte) (int, error),
	close func(int64) error,
) {
	P.SerialOpen = open
	P.SerialRead = read
	P.SerialWrite = write
	P.SerialClose = close
}

// Cameras: Kotlin lists the devices (JSON snapshots, polled
// like joysticks), opens one by ID, which is when Android asks the user for
// the permission, and pushes what it captures through the handler
// (OnCameraFrame) until it is closed.

// devicePollInterval is how often the list of cameras is looked at again; built-in ones do not change, plugged ones do.
const devicePollInterval = 3 * time.Second

// androidCapture is an open camera: what it pushed, waiting
// to be read.
type androidCapture[T any] struct {
	values chan T
	done   chan struct{}
	once   sync.Once
	errMu  sync.Mutex
	err    error
}

func newCapture[T any](buffer int) *androidCapture[T] {
	return &androidCapture[T]{values: make(chan T, buffer), done: make(chan struct{})}
}

// put queues v, dropping the oldest value waiting when the buffer is full:
// a reader that falls behind gets the newest.
func (c *androidCapture[T]) put(v T) {
	for {
		select {
		case <-c.done:
			return
		case c.values <- v:
			return
		default:
		}
		select {
		case <-c.values:
		default:
		}
	}
}

func (c *androidCapture[T]) fail(err error) {
	c.errMu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.errMu.Unlock()
	c.once.Do(func() { close(c.done) })
}

func (c *androidCapture[T]) read() (T, error) {
	select {
	case v := <-c.values:
		return v, nil
	case <-c.done:
		var zero T
		c.errMu.Lock()
		defer c.errMu.Unlock()
		return zero, c.err
	}
}

var (
	androidCameras = map[int64]*androidCapture[CameraFrame]{}
	// the handles of cameras, given by Go so that one is
	// registered before Kotlin can push to it, and no lock is held while
	// Android asks the user
	androidCaptureHandle int64
)

func nextCaptureHandle() int64 {
	androidMu.Lock()
	defer androidMu.Unlock()
	androidCaptureHandle++
	return androidCaptureHandle
}

// OnCameraFrame takes a frame of an open camera: I420, its planes tightly
// packed, captured at capturedNanos (Unix).
func (androidHandler) OnCameraFrame(handle int64, width, height int, capturedNanos int64, i420 []byte) {
	androidMu.Lock()
	c := androidCameras[handle]
	androidMu.Unlock()
	if c == nil || width <= 0 || height <= 0 {
		return
	}
	cw, ch := (width+1)/2, (height+1)/2
	if len(i420) < width*height+2*cw*ch {
		return
	}
	// gomobile's byte slice is only valid during the call
	buf := make([]byte, width*height+2*cw*ch)
	copy(buf, i420)
	img := &image.YCbCr{
		Y:              buf[:width*height],
		Cb:             buf[width*height : width*height+cw*ch],
		Cr:             buf[width*height+cw*ch:],
		YStride:        width,
		CStride:        cw,
		SubsampleRatio: image.YCbCrSubsampleRatio420,
		Rect:           image.Rect(0, 0, width, height),
	}
	c.put(CameraFrame{Image: img, Width: width, Height: height, Captured: time.Unix(0, capturedNanos)})
}

// OnCameraError ends an open camera: it failed, or was taken away.
func (androidHandler) OnCameraError(handle int64, message string) {
	androidMu.Lock()
	c := androidCameras[handle]
	androidMu.Unlock()
	if c != nil {
		c.fail(fmt.Errorf("camera: %s", message))
	}
}

// pollDevices calls cb with list's devices at first and whenever they change.
func pollDevices[T any](list func() []T, equal func(a, b []T) bool, cb func([]T)) (stop func()) {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(devicePollInterval)
		defer t.Stop()
		var last []T
		first := true
		for {
			d := list()
			if first || !equal(d, last) {
				cb(d)
				last, first = d, false
			}
			select {
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

// SetCamera wires camera access. list returns a JSON-encoded []CameraDevice
// snapshot; open asks for the permission when needed and starts pushing
// frames of about width×height through the handler, under the handle given.
func SetCamera(list func() string, open func(handle int64, id string, width, height int) error, closeFn func(handle int64) error) {
	devices := func() []CameraDevice {
		var d []CameraDevice
		if err := json.Unmarshal([]byte(list()), &d); err != nil {
			return nil
		}
		return d
	}
	P.CameraWatch = func(cb func([]CameraDevice)) func() {
		return pollDevices(devices, slices.Equal[[]CameraDevice], cb)
	}
	P.CameraOpen = func(id string, opts CameraOptions) (int64, error) {
		handle := nextCaptureHandle()
		androidMu.Lock()
		androidCameras[handle] = newCapture[CameraFrame](1)
		androidMu.Unlock()
		if err := open(handle, id, opts.Width, opts.Height); err != nil {
			androidMu.Lock()
			delete(androidCameras, handle)
			androidMu.Unlock()
			return 0, err
		}
		return handle, nil
	}
	P.CameraRead = func(handle int64) (CameraFrame, error) {
		androidMu.Lock()
		c := androidCameras[handle]
		androidMu.Unlock()
		if c == nil {
			return CameraFrame{}, fmt.Errorf("camera not open")
		}
		return c.read()
	}
	P.CameraClose = func(handle int64) error {
		androidMu.Lock()
		c := androidCameras[handle]
		delete(androidCameras, handle)
		androidMu.Unlock()
		if c != nil {
			c.fail(fmt.Errorf("camera closed"))
		}
		return closeFn(handle)
	}
}
