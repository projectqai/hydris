//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/projectqai/hydris/hal"
)

// V4L2 controls (VIDIOC_QUERYCTRL, VIDIOC_QUERYMENU, VIDIOC_G_CTRL,
// VIDIOC_S_CTRL), on a node opened for them alone: a camera's controls can
// be read and set while another descriptor streams from it.

const (
	vidiocQueryCtrl = 0xc0445624 // _IOWR('V', 36, struct v4l2_queryctrl), 68 bytes
	vidiocQueryMenu = 0xc02c5625 // _IOWR('V', 37, struct v4l2_querymenu), 44 bytes, packed
	vidiocGCtrl     = 0xc008561b // _IOWR('V', 27, struct v4l2_control)
	vidiocSCtrl     = 0xc008561c // _IOWR('V', 28, struct v4l2_control)

	ctrlFlagNextCtrl = 0x80000000

	ctrlFlagDisabled  = 0x0001
	ctrlFlagReadOnly  = 0x0004
	ctrlFlagInactive  = 0x0010
	ctrlFlagWriteOnly = 0x0040

	ctrlTypeInteger = 1
	ctrlTypeBoolean = 2
	ctrlTypeMenu    = 3
)

// v4l2QueryCtrl is struct v4l2_queryctrl.
type v4l2QueryCtrl struct {
	ID       uint32
	Type     uint32
	Name     [32]byte
	Min      int32
	Max      int32
	Step     int32
	Default  int32
	Flags    uint32
	Reserved [2]uint32
}

// v4l2QueryMenu is struct v4l2_querymenu (packed: 44 bytes).
type v4l2QueryMenu struct {
	ID       uint32
	Index    uint32
	Name     [32]byte
	Reserved uint32
}

type v4l2Control struct {
	ID    uint32
	Value int32
}

func ctrlIoctl(fd int, req uintptr, arg unsafe.Pointer) error {
	for {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg))
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return e
		}
		return nil
	}
}

// openControls opens the node of a connected camera for its controls.
func openControls(id string) (int, error) {
	for _, d := range scanCameras() {
		if d.ID == id {
			return syscall.Open(d.Path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
		}
	}
	return -1, fmt.Errorf("camera %s is not connected", id)
}

// queriedControl is a control as the driver describes it, with its id.
type queriedControl struct {
	id    uint32
	flags uint32
	hal.CameraControl
}

// queryControls lists the settable controls of the node, in the driver's
// order (by id: an automatic mode comes before the value it governs).
func queryControls(fd int) ([]queriedControl, error) {
	var out []queriedControl
	q := v4l2QueryCtrl{ID: ctrlFlagNextCtrl}
	for {
		if err := ctrlIoctl(fd, vidiocQueryCtrl, unsafe.Pointer(&q)); err != nil {
			if errors.Is(err, syscall.EINVAL) {
				return out, nil // no more
			}
			return out, err
		}
		id := q.ID
		q.ID = id | ctrlFlagNextCtrl
		if q.Flags&(ctrlFlagDisabled|ctrlFlagReadOnly|ctrlFlagWriteOnly) != 0 {
			continue
		}
		c := queriedControl{id: id, flags: q.Flags, CameraControl: hal.CameraControl{
			Name:     cstr(q.Name[:]),
			Min:      int64(q.Min),
			Max:      int64(q.Max),
			Step:     int64(q.Step),
			Default:  int64(q.Default),
			Inactive: q.Flags&ctrlFlagInactive != 0,
		}}
		switch q.Type {
		case ctrlTypeInteger:
			c.Type = "int"
		case ctrlTypeBoolean:
			c.Type = "bool"
		case ctrlTypeMenu:
			c.Type = "menu"
			c.Menu = map[int64]string{}
			for i := q.Min; i <= q.Max; i++ {
				m := v4l2QueryMenu{ID: id, Index: uint32(i)} //nolint:gosec // a menu index, from Min to Max
				if ctrlIoctl(fd, vidiocQueryMenu, unsafe.Pointer(&m)) == nil {
					c.Menu[int64(i)] = cstr(m.Name[:])
				}
			}
			if len(c.Menu) == 0 {
				continue
			}
		default:
			continue // buttons, strings, 64-bit and compound controls: not offered
		}
		c.Key = controlKey(c.Name)
		if c.Key == "" {
			continue
		}
		v := v4l2Control{ID: id}
		if err := ctrlIoctl(fd, vidiocGCtrl, unsafe.Pointer(&v)); err == nil {
			c.Value = int64(v.Value)
		} else {
			c.Value = c.Default
		}
		out = append(out, c)
	}
}

func v4l2Controls(id string) ([]hal.CameraControl, error) {
	fd, err := openControls(id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = syscall.Close(fd) }()
	qs, err := queryControls(fd)
	out := make([]hal.CameraControl, len(qs))
	for i, q := range qs {
		out[i] = q.CameraControl
	}
	return out, err
}

// v4l2SetControls sets controls in the driver's order, so an automatic mode
// is switched off before the value it governed is set; one refused (busy,
// or inactive until another is set) is tried again once the others are.
func v4l2SetControls(id string, values map[string]int64) error {
	fd, err := openControls(id)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(fd) }()
	qs, err := queryControls(fd)
	if err != nil {
		return err
	}
	byKey := map[string]queriedControl{}
	for _, q := range qs {
		byKey[q.Key] = q
	}
	var errs []error
	var todo []queriedControl
	for k := range values {
		q, ok := byKey[k]
		if !ok {
			errs = append(errs, fmt.Errorf("%s: no such control", k))
			continue
		}
		todo = append(todo, q)
	}
	slices.SortFunc(todo, func(a, b queriedControl) int { return int(a.id) - int(b.id) })
	set := func(q queriedControl) error {
		v := values[q.Key]
		if v < q.Min || v > q.Max {
			return fmt.Errorf("%s: %d is outside %d..%d", q.Key, v, q.Min, q.Max)
		}
		c := v4l2Control{ID: q.id, Value: int32(v)} //nolint:gosec // checked against the control's range
		if err := ctrlIoctl(fd, vidiocSCtrl, unsafe.Pointer(&c)); err != nil {
			return fmt.Errorf("%s: %w", q.Key, err)
		}
		return nil
	}
	var retry []queriedControl
	for _, q := range todo {
		if set(q) != nil {
			retry = append(retry, q)
		}
	}
	for _, q := range retry {
		if err := set(q); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func cstr(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// controlKey is a control's name as v4l2-ctl writes it: lower case, every
// run of other characters one "_", none at the ends.
func controlKey(name string) string {
	var b strings.Builder
	under := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if under && b.Len() > 0 {
				b.WriteByte('_')
			}
			under = false
			b.WriteRune(r)
			continue
		}
		under = true
	}
	return b.String()
}
