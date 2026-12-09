package hal

import (
	"image"
	"io"
	"time"
)

// BLEConnection exposes GATT semantics for BLE devices.
type BLEConnection interface {
	// WriteCharacteristic writes without response (ATT write command).
	WriteCharacteristic(uuid string, data []byte) error
	// WriteCharacteristicWithResponse writes with response (ATT write
	// request) and returns once the peripheral has acknowledged it.
	WriteCharacteristicWithResponse(uuid string, data []byte) error
	ReadCharacteristic(uuid string) ([]byte, error)
	Subscribe(uuid string) (<-chan []byte, error)
	Unsubscribe(uuid string) error
	Disconnected() <-chan struct{}
	io.Closer
}

// SerialPort describes a discovered serial port.
type SerialPort struct {
	// Key is the platform-provided stable identifier for this device.
	// When set, it is used as the entity key instead of deriving one
	// from VendorID/SerialNumber/Name. The platform should set this
	// to whatever identifier remains constant across permission
	// changes and USB re-enumeration.
	Key              string
	Path             string
	StablePath       string
	Name             string
	VendorID         uint32
	ProductID        uint32
	SerialNumber     string
	ManufacturerName string
	ProductName      string
}

// BLEDevice describes a discovered BLE peripheral.
type BLEDevice struct {
	Address      string
	Name         string
	ServiceUUIDs []string
	RSSI         int

	// ManufacturerData and ServiceData carry the raw advertisement
	// payload. Platforms that cannot surface them leave them empty.
	ManufacturerData []BLEManufacturerData `json:",omitempty"`
	ServiceData      []BLEServiceData      `json:",omitempty"`

	// LastSeen is when the most recent advertisement arrived. Zero when
	// the platform does not report it.
	LastSeen time.Time `json:",omitzero"`
}

// BLEManufacturerData is one manufacturer-specific advertisement element.
type BLEManufacturerData struct {
	CompanyID uint16
	Data      []byte
}

// BLEServiceData is one service-data advertisement element.
type BLEServiceData struct {
	UUID string
	Data []byte
}

// GATTService describes a discovered GATT service.
type GATTService struct {
	UUID                string
	CharacteristicUUIDs []string
}

// MDNSPeer describes a DNS-SD service instance discovered via mDNS.
type MDNSPeer struct {
	Instance string            // service instance name (unique per node)
	Hostname string            // advertised host name
	Addrs    []string          // IP addresses, most recently announced first
	Port     int               // service port from the SRV record
	Txt      map[string]string // TXT record key/value pairs
}

// CameraDevice describes a discovered camera.
type CameraDevice struct {
	// ID stays the same when the camera is unplugged and plugged back in,
	// as far as the platform can tell cameras apart.
	ID     string
	Name   string
	Facing string // "front", "back", "external", or "" when unknown
	// Path is the platform's handle for the device, e.g. /dev/video0.
	Path string
	// USB descriptor, when the camera is on USB; zero otherwise.
	VendorID         uint32
	ProductID        uint32
	SerialNumber     string
	ManufacturerName string
	ProductName      string
}

// CameraOptions says how to open a camera. Zero values mean the backend's
// defaults.
type CameraOptions struct {
	// Width and Height are the requested capture size. The camera may pick
	// the closest size it supports.
	Width, Height int
	// FPS is the requested frame rate. The camera may pick the closest rate
	// it supports at that size, or keep its own.
	FPS float64
}

// CameraControl is a setting of a camera: exposure, gain, focus, white
// balance and the like, as the camera itself offers them.
type CameraControl struct {
	// Key names it, stable across cameras that have it: the camera's name
	// for it in lower case, words joined by "_" (exposure_time_absolute),
	// as v4l2-ctl names controls.
	Key string
	// Name is the camera's own name for it (Exposure Time, Absolute).
	Name string
	// Type is "int", "bool" or "menu".
	Type           string
	Min, Max, Step int64
	Default, Value int64
	// Menu names the values of a menu control; values not in it are not
	// offered by the camera.
	Menu map[int64]string
	// Inactive: the camera ignores it as other controls are set now (an
	// exposure time while exposure is automatic).
	Inactive bool
}

// CameraFrame is one captured picture: JPEG when the camera delivers JPEG,
// so it need not be decoded and encoded again, Image otherwise.
type CameraFrame struct {
	JPEG     []byte
	Image    image.Image
	Width    int
	Height   int
	Captured time.Time
}

// SensorReading is a single sensor measurement from the local hardware.
// Kind and Unit values correspond to the MetricKind / MetricUnit proto enums.
type SensorReading struct {
	ID    uint32
	Label string
	Kind  int32
	Unit  int32
	Value float64
}

// LocationAccuracy says how much a platform should spend on locating the device.
type LocationAccuracy string

const (
	// LocationCoarse uses the platform's low-power sources, without GNSS.
	LocationCoarse LocationAccuracy = "coarse"
	// LocationFine uses the most accurate sources the platform has.
	LocationFine LocationAccuracy = "fine"
)

// Location is a position fix of the device. Altitude is above the WGS84
// ellipsoid. Accuracies are 1-sigma, in meters; 0 means unknown.
type Location struct {
	Latitude          float64
	Longitude         float64
	Altitude          *float64
	AccuracyM         float64
	VerticalAccuracyM float64
}

// JoystickDevice describes a connected joystick or gamepad.
type JoystickDevice struct {
	// ID stays the same when the device is unplugged and plugged back in,
	// as far as the platform can tell devices apart.
	ID        string
	Name      string
	VendorID  uint32
	ProductID uint32
	Axes      int
	Buttons   int
}

// JoystickState is what a joystick reports right now. Axes run from -1 to 1,
// with up and left negative. Backends report common gamepads in the same layout:
// axes 0/1 left stick, 2 left trigger, 3/4 right stick, 5 right trigger, 6/7 dpad;
// buttons 0-3 A B X Y, 4/5 shoulders, 6 back, 7 start.
type JoystickState struct {
	Axes    []float32
	Buttons []bool
}
