package hal

// Platform defines the set of hardware access functions provided by each OS.
// Each platform (native, darwin/purego, android/gomobile) fills in this struct.
// Functions left nil are treated as unsupported on that platform.
type Platform struct {
	// Serial discovery. Callback receives JSON-encoded []SerialPort snapshots.
	// Returns a stop function.
	SerialWatch func(cb func(ports []SerialPort)) (stop func())

	// Serial I/O. Handle-based: Open returns a handle, Read/Write/Close use it.
	SerialOpen func(path string, baudRate int) (handle int64, err error)
	// SerialRead returns up to maxLen bytes. Some platforms (Android) may
	// return more than maxLen; the caller (serialHandle) buffers the excess.
	SerialRead  func(handle int64, maxLen int) ([]byte, error)
	SerialWrite func(handle int64, data []byte) (int, error)
	SerialClose func(handle int64) error

	// BLE discovery. Callback receives periodic snapshots of visible devices.
	BLEWatch func(serviceUUIDs []string, cb func(devices []BLEDevice)) (stop func())

	// BLEWatchAdvertisements delivers every received advertisement
	// (not a periodic snapshot) as a single-device update. Optional.
	BLEWatchAdvertisements func(cb func(BLEDevice)) (stop func())

	// BLE connection. Handle-based.
	BLEConnect    func(address string) (handle int64, err error)
	BLEDisconnect func(handle int64) error
	BLERead       func(handle int64, charUUID string) ([]byte, error)
	BLEWrite      func(handle int64, charUUID string, data []byte) error
	// BLEWriteWithResponse is optional; when nil, BLEWrite is used.
	BLEWriteWithResponse func(handle int64, charUUID string, data []byte) error
	BLESubscribe         func(handle int64, charUUID string, cb func(data []byte)) error
	BLEUnsubscribe       func(handle int64, charUUID string) error

	// BLE service discovery (called after Connect, returns discovered services).
	BLEServices func(handle int64) ([]GATTService, error)

	// BLE disconnect notification. Registers a callback that fires when
	// a connected peripheral disconnects unexpectedly (remote-initiated).
	BLEOnDisconnect func(handle int64, cb func())

	// ReadSensors returns a snapshot of all available no-permission sensors.
	ReadSensors func() []SensorReading

	// LocationWatch delivers position fixes of the device until stopped. It
	// may deliver nothing, for instance while the OS denies access.
	// onLost says the OS turned location off; fixes come again once it is on.
	LocationWatch func(accuracy LocationAccuracy, onFix func(Location), onLost func()) (stop func())
	// LocationAuto is the accuracy that suits this platform best.
	LocationAuto LocationAccuracy

	// MDNSAdvertise announces a DNS-SD service instance (e.g. "_hydris._tcp");
	// txt entries are published as key=value TXT records.
	MDNSAdvertise func(instance, service string, port int, txt map[string]string) (stop func(), err error)

	// MDNSBrowse discovers a DNS-SD service type; the callback receives full
	// snapshots of currently visible peers.
	MDNSBrowse func(service string, cb func(peers []MDNSPeer)) (stop func(), err error)

	// Joystick discovery. The callback receives full snapshots when the set of
	// connected devices changes.
	JoystickWatch func(cb func(devices []JoystickDevice)) (stop func())

	// Joystick access. Handle-based. Read returns the latest state without
	// blocking, and an error once the device is gone.
	JoystickOpen  func(id string) (handle int64, err error)
	JoystickRead  func(handle int64) (JoystickState, error)
	JoystickClose func(handle int64) error

	// MulticastLock keeps multicast flowing to this app until release is
	// called, on platforms that otherwise filter it (Android). Optional.
	MulticastLock func() (release func())

	// TAKApp returns the package name of an installed TAK app (ATAK), or ""
	// if there is none.
	TAKApp func() string

	// TAKImport hands a file to the TAK app's importer, as if the user shared
	// it there. It brings that app to the front, so call it only on a user's
	// request, while hydris is visible.
	TAKImport func(filename string, data []byte) error
	// Camera discovery. The callback receives full snapshots when the set of
	// connected cameras changes.
	CameraWatch func(cb func(devices []CameraDevice)) (stop func())

	// Camera access. Handle-based. Read blocks until the next frame, and
	// fails once the camera is gone. Close may be called while a Read is
	// in progress, and makes it return.
	CameraOpen  func(id string, opts CameraOptions) (handle int64, err error)
	CameraRead  func(handle int64) (CameraFrame, error)
	CameraClose func(handle int64) error
	// Camera controls, by camera ID, whether it is open or not: what it
	// offers and their values now, and setting them by Key.
	CameraControls    func(id string) ([]CameraControl, error)
	CameraSetControls func(id string, values map[string]int64) error

	// MainThread takes over the main thread and never returns. Set on platforms
	// where a framework needs it, see RunMain.
	MainThread func()
}

// P is the active platform implementation. Set by platform-specific init().
var P Platform
