//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"testing"
	"unsafe"
)

func TestControlStructSizes(t *testing.T) {
	if s := unsafe.Sizeof(v4l2QueryCtrl{}); s != 68 {
		t.Fatalf("v4l2_queryctrl is %d bytes, want 68", s)
	}
	if s := unsafe.Sizeof(v4l2QueryMenu{}); s != 44 {
		t.Fatalf("v4l2_querymenu is %d bytes, want 44", s)
	}
	if s := unsafe.Sizeof(v4l2Control{}); s != 8 {
		t.Fatalf("v4l2_control is %d bytes, want 8", s)
	}
}

func TestControlKey(t *testing.T) {
	for name, want := range map[string]string{
		"Exposure Time, Absolute":     "exposure_time_absolute",
		"Auto Exposure":               "auto_exposure",
		"White Balance, Automatic":    "white_balance_automatic",
		"Power Line Frequency":        "power_line_frequency",
		"  LED1 Mode ":                "led1_mode",
		"Exposure, Dynamic Framerate": "exposure_dynamic_framerate",
	} {
		if got := controlKey(name); got != want {
			t.Errorf("controlKey(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestLiveControls lists the controls of the cameras connected here.
func TestLiveControls(t *testing.T) {
	cams := scanCameras()
	if len(cams) == 0 {
		t.Skip("no camera connected")
	}
	for _, d := range cams {
		cs, err := v4l2Controls(d.ID)
		if err != nil {
			t.Fatalf("%s: %v", d.Path, err)
		}
		for _, c := range cs {
			t.Logf("%s %-28s %-4s %d..%d step %d default %d value %d inactive %v %v", d.Path, c.Key, c.Type, c.Min, c.Max, c.Step, c.Default, c.Value, c.Inactive, c.Menu)
		}
	}
}
