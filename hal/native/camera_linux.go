//go:build linux && !android && (amd64 || arm64)

package platform

// Cameras through V4L2, from gaal's camera package, which talks to the kernel
// with plain syscalls and needs no cgo. This file adds what hydris needs on
// top: IDs that survive replugging, the USB descriptor, hotplug watching and
// the handle-based HAL calls.

import (
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aep/gaal"
	"github.com/aep/gaal/camera"

	"github.com/projectqai/hydris/hal"
)

const (
	defaultCameraWidth  = 1280
	defaultCameraHeight = 720

	cameraWatchInterval = 2 * time.Second
	// how often the nodes are opened again although none came or went, for
	// a node whose permissions were fixed after it appeared
	cameraRescanInterval = 30 * time.Second

	// a Read waits this long for a frame; Close ends the wait at once
	readTimeout = 5 * time.Second
)

var (
	cameraWatch = v4l2Watch
	cameraOpen  = v4l2Open
	cameraRead  = v4l2Read
	cameraClose = v4l2Close

	cameraControls    = v4l2Controls
	cameraSetControls = v4l2SetControls
)

// cameraLib would decode MJPEG, which is never asked for: JPEG devices are
// opened with KeepJPEG and handed on as JPEG.
var cameraLib = gaal.New(gaal.Options{})

// -- discovery ----------------------------------------------------------------

func v4l2Watch(cb func([]hal.CameraDevice)) (stop func()) {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(cameraWatchInterval)
		defer t.Stop()
		var (
			lastNodes   []string
			lastDevices []hal.CameraDevice
			lastScan    time.Time
			first       = true
		)
		for {
			nodes, _ := filepath.Glob("/dev/video*")
			slices.Sort(nodes)
			if first || !slices.Equal(nodes, lastNodes) || time.Since(lastScan) >= cameraRescanInterval {
				devices := scanCameras()
				lastNodes, lastScan = nodes, time.Now()
				if first || !slices.Equal(devices, lastDevices) {
					cb(devices)
					lastDevices, first = devices, false
				}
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

// scanCameras lists the nodes that capture video in a format we can read. A
// camera usually has more nodes (metadata, a second stream): those that do
// not capture are left out by camera.Devices, and of two that would get the
// same ID the lower-numbered one is kept.
func scanCameras() []hal.CameraDevice {
	found, err := camera.Devices()
	if err != nil {
		return nil
	}
	var devices []hal.CameraDevice
	seen := map[string]bool{}
	for _, cd := range found {
		d := describeNode(cd)
		if seen[d.ID] {
			continue
		}
		seen[d.ID] = true
		devices = append(devices, d)
	}
	return devices
}

func describeNode(cd camera.Device) hal.CameraDevice {
	d := hal.CameraDevice{Name: cd.Name, Path: cd.Path, Facing: "external"}
	node := filepath.Base(cd.Path)
	if n := readSysfs(filepath.Join("/sys/class/video4linux", node, "name")); n != "" {
		d.Name = n
	}
	d.ID = node
	if dev, err := filepath.EvalSymlinks(filepath.Join("/sys/class/video4linux", node, "device")); err == nil {
		d.ID = describeUSB(&d, dev, node)
	}
	return d
}

// describeUSB fills in the USB descriptor of the camera whose interface is at
// sysfs dir iface, and returns its ID: vendor, product and serial number, or
// the port it is plugged into when it has no serial number, and the
// interface, as some cameras (an IR sensor next to the colour one) have two.
// A camera not on USB (a SoC's CSI port) is known by its device in sysfs and
// the node's index on it, which stay the same across boots where videoN may
// not.
func describeUSB(d *hal.CameraDevice, iface, node string) string {
	for dir := iface; dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "idVendor")); err != nil {
			continue
		}
		d.VendorID = readSysfsHex(filepath.Join(dir, "idVendor"))
		d.ProductID = readSysfsHex(filepath.Join(dir, "idProduct"))
		d.SerialNumber = readSysfs(filepath.Join(dir, "serial"))
		d.ManufacturerName = readSysfs(filepath.Join(dir, "manufacturer"))
		d.ProductName = readSysfs(filepath.Join(dir, "product"))
		where := d.SerialNumber
		if where == "" {
			where = filepath.Base(dir) // bus-port, e.g. 3-1.2
		}
		id := fmt.Sprintf("%04x-%04x-%s", d.VendorID, d.ProductID, where)
		if n := readSysfs(filepath.Join(iface, "bInterfaceNumber")); n != "" {
			id += "-" + n
		}
		return id
	}
	id := filepath.Base(iface)
	if n := readSysfs(filepath.Join("/sys/class/video4linux", node, "index")); n != "" {
		id += "-" + n
	}
	return id
}

func readSysfs(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readSysfsHex(path string) uint32 {
	v, _ := strconv.ParseUint(readSysfs(path), 16, 32)
	return uint32(v)
}

// -- capture ------------------------------------------------------------------

type v4l2Camera struct {
	cam  camera.Camera
	capt camera.Capturer
}

var (
	camMu      sync.Mutex
	camHandles = map[int64]*v4l2Camera{}
	camNext    int64
)

func v4l2Open(id string, opts hal.CameraOptions) (int64, error) {
	var path string
	for _, d := range scanCameras() {
		if d.ID == id {
			path = d.Path
			break
		}
	}
	if path == "" {
		return 0, fmt.Errorf("camera %s is not connected", id)
	}
	if opts.Width <= 0 || opts.Height <= 0 {
		opts.Width, opts.Height = defaultCameraWidth, defaultCameraHeight
	}
	cfg := camera.Config{
		Device:   path,
		Width:    opts.Width,
		Height:   opts.Height,
		Library:  cameraLib,
		KeepJPEG: true,
	}
	if opts.FPS > 0 {
		// V4L2 takes a frame interval; gaal asks for 1/FPS. Rounding up
		// keeps the camera at least as fast as asked, the consumer drops
		// the extra frames.
		cfg.FPS = int(math.Ceil(opts.FPS))
	}
	cam, err := camera.Open(cfg)
	if err != nil {
		return 0, err
	}
	capt, ok := cam.(camera.Capturer)
	if !ok {
		_ = cam.Close()
		return 0, fmt.Errorf("camera: %s does not report capture times", path)
	}
	camMu.Lock()
	camNext++
	h := camNext
	camHandles[h] = &v4l2Camera{cam: cam, capt: capt}
	camMu.Unlock()
	return h, nil
}

func v4l2Read(handle int64) (hal.CameraFrame, error) {
	camMu.Lock()
	c := camHandles[handle]
	camMu.Unlock()
	if c == nil {
		return hal.CameraFrame{}, errors.New("camera not open")
	}
	cp, err := c.capt.Capture(readTimeout)
	if err != nil {
		return hal.CameraFrame{}, err
	}
	out := hal.CameraFrame{Width: cp.Width, Height: cp.Height, Captured: cp.Captured}
	if cp.JPEG != nil {
		// valid only until the next capture: the HAL frame owns its bytes
		out.JPEG = slices.Clone(cp.JPEG)
		return out, nil
	}
	img, err := frameImage(cp.Frame)
	cp.Frame.Release()
	if err != nil {
		return hal.CameraFrame{}, err
	}
	out.Image = img
	return out, nil
}

func v4l2Close(handle int64) error {
	camMu.Lock()
	c := camHandles[handle]
	delete(camHandles, handle)
	camMu.Unlock()
	if c == nil {
		return nil
	}
	return c.cam.Close()
}

// frameImage copies a gaal frame (I420 or NV12) into a 4:2:0 image. The
// samples are not converted between ranges.
func frameImage(f *gaal.VideoFrame) (*image.YCbCr, error) {
	w, h := f.Width, f.Height
	cw, ch := (w+1)/2, (h+1)/2
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	if len(f.Y) < f.YStride*(h-1)+w {
		return nil, fmt.Errorf("camera: short frame (%dx%d)", w, h)
	}
	for row := range h {
		copy(img.Y[row*img.YStride:row*img.YStride+w], f.Y[row*f.YStride:])
	}
	switch f.Format {
	case gaal.I420:
		need := f.UVStride*(ch-1) + cw
		if len(f.U) < need || len(f.V) < need {
			return nil, fmt.Errorf("camera: short frame (%dx%d)", w, h)
		}
		for row := range ch {
			copy(img.Cb[row*img.CStride:row*img.CStride+cw], f.U[row*f.UVStride:])
			copy(img.Cr[row*img.CStride:row*img.CStride+cw], f.V[row*f.UVStride:])
		}
	case gaal.NV12:
		if len(f.U) < f.UVStride*(ch-1)+cw*2 {
			return nil, fmt.Errorf("camera: short frame (%dx%d)", w, h)
		}
		for row := range ch {
			src := f.U[row*f.UVStride:]
			cb := img.Cb[row*img.CStride:]
			cr := img.Cr[row*img.CStride:]
			for x := range cw {
				cb[x], cr[x] = src[2*x], src[2*x+1]
			}
		}
	default:
		return nil, fmt.Errorf("camera: unexpected frame format %v", f.Format)
	}
	return img, nil
}
