package webcam

import (
	"testing"

	"github.com/projectqai/hydris/hal"
	"google.golang.org/protobuf/types/known/structpb"
)

var testControls = []hal.CameraControl{
	{Key: "brightness", Name: "Brightness", Type: "int", Min: 0, Max: 255, Step: 1, Default: 128},
	{Key: "auto_exposure", Name: "Auto Exposure", Type: "menu", Min: 0, Max: 3, Default: 3, Menu: map[int64]string{1: "Manual Mode", 3: "Aperture Priority Mode"}},
	{Key: "exposure_time_absolute", Name: "Exposure Time, Absolute", Type: "int", Min: 3, Max: 2047, Step: 1, Default: 250, Inactive: true},
	{Key: "exposure_dynamic_framerate", Name: "Exposure, Dynamic Framerate", Type: "bool", Max: 1},
	{Key: "width", Name: "Width", Type: "int", Max: 10}, // would shadow a setting: not offered
}

func TestControlSchema(t *testing.T) {
	props := configSchema(defaults, testControls).AsMap()["properties"].(map[string]any)
	if _, ok := props["width"].(map[string]any)["ui:group"]; ok {
		t.Fatal("a control replaced the width setting")
	}
	ae := props["auto_exposure"].(map[string]any)
	opts := ae["oneOf"].([]any)
	if len(opts) != 2 || opts[0].(map[string]any)["title"] != "Manual Mode" || opts[1].(map[string]any)["const"] != float64(3) {
		t.Fatalf("auto_exposure options: %v", opts)
	}
	if props["exposure_dynamic_framerate"].(map[string]any)["type"] != "boolean" {
		t.Fatal("a bool control is not a boolean")
	}
	if b := props["brightness"].(map[string]any); b["maximum"] != float64(255) || b["ui:group"] != controlsGroup {
		t.Fatalf("brightness: %v", b)
	}
	if configSchema(defaults, nil).AsMap()["ui:groups"] != nil {
		t.Fatal("a controls group without controls")
	}
}

func TestControlValues(t *testing.T) {
	cfg, _ := structpb.NewStruct(map[string]any{
		"width": 1280, "brightness": 140.4, "exposure_dynamic_framerate": false, "auto_exposure": 1, "unknown": 3,
	})
	got := controlValues(cfg, testControls)
	want := map[string]int64{"brightness": 140, "exposure_dynamic_framerate": 0, "auto_exposure": 1}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
