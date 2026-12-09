package reolink

import (
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/projectqai/proto/go"
)

type serviceConfig struct {
	Discover bool
}

func serviceSchema() *structpb.Struct {
	s, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"discover": map[string]any{
				"type":        "boolean",
				"title":       "Discover Cameras",
				"description": "Check devices found on the network (ONVIF, netscan) for the Reolink API and offer them as cameras to configure. No credentials are sent.",
				"default":     true,
				"ui:order":    0,
			},
		},
	})
	return s
}

func parseServiceConfig(entity *pb.Entity) serviceConfig {
	cfg := serviceConfig{Discover: true}
	if v, ok := entity.GetConfig().GetValue().GetFields()["discover"]; ok {
		cfg.Discover = v.GetBoolValue()
	}
	return cfg
}

// Main stream modes: what Hydris makes the camera's main stream encode.
const (
	mainStreamCamera     = "camera"     // leave the camera's own setting alone
	mainStreamCompatible = "compatible" // highest resolution offered as H264
	mainStreamMax        = "max"        // highest resolution, in any codec
)

type cameraConfig struct {
	Username   string
	Password   string
	MainStream string
	FOV        float64
	RangeMin   float64
	RangeMax   float64
	Heading    float64
	// LatencyMs: how much later than it captured a frame the camera stamps
	// it, taken off its video's frame times (MediaStream.latency_ms)
	LatencyMs int32
}

// cameraSchema is the camera's settings.
func cameraSchema() *structpb.Struct {
	s, _ := structpb.NewStruct(map[string]any{
		"type":       "object",
		"properties": cameraProperties(),
	})
	return s
}

func cameraProperties() map[string]any {
	return map[string]any{
		"username": map[string]any{
			"type":           "string",
			"title":          "Username",
			"description":    "Camera login username",
			"default":        "admin",
			"ui:placeholder": "admin",
			"ui:order":       0,
		},
		"password": map[string]any{
			"type":        "string",
			"title":       "Password",
			"description": "Camera login password",
			"ui:widget":   "password",
			"ui:order":    1,
		},
		"main_stream": map[string]any{
			"type":        "string",
			"title":       "Main Stream",
			"description": "What the camera's main stream encodes. Hydris plays H264 only; at its highest resolution a camera may only offer H265.",
			"default":     mainStreamCamera,
			"oneOf": []any{
				map[string]any{"const": mainStreamCamera, "title": "Keep the camera's setting"},
				map[string]any{"const": mainStreamCompatible, "title": "Playable: highest H264 resolution"},
				map[string]any{"const": mainStreamMax, "title": "Highest resolution (may be H265, not playable)"},
			},
			"ui:order": 2,
		},
		"fov": map[string]any{
			"type":        "number",
			"title":       "Field of View",
			"description": "Horizontal field of view in degrees",
			"minimum":     0,
			"maximum":     360,
			"ui:order":    3,
		},
		"range_min": map[string]any{
			"type":        "number",
			"title":       "Range Min",
			"description": "Blind zone distance in meters",
			"minimum":     0,
			"ui:order":    4,
		},
		"range_max": map[string]any{
			"type":        "number",
			"title":       "Range Max",
			"description": "Maximum range in meters",
			"minimum":     0,
			"ui:order":    5,
		},
		"latency_ms": map[string]any{
			"type":        "integer",
			"title":       "Latency (ms)",
			"description": "How much later than it captured them this camera stamps its frames; taken off every frame's time. Calibrate it by replaying a quick movement seen by this and another camera, as happened, until both show it at once. May be negative",
			"default":     0,
			"minimum":     -2000,
			"maximum":     2000,
			"ui:order":    8,
		},
		"heading": map[string]any{
			"type":        "number",
			"title":       "Heading",
			"description": "Camera heading in degrees from north (0-360)",
			"default":     0,
			"minimum":     0,
			"maximum":     360,
			"ui:order":    6,
		},
	}
}

func parseCameraConfig(entity *pb.Entity) cameraConfig {
	cfg := cameraConfig{Username: "admin", MainStream: mainStreamCamera}
	if entity.Config == nil || entity.Config.Value == nil || entity.Config.Value.Fields == nil {
		return cfg
	}
	f := entity.Config.Value.Fields
	if v, ok := f["username"]; ok && v.GetStringValue() != "" {
		cfg.Username = v.GetStringValue()
	}
	if v, ok := f["password"]; ok && v.GetStringValue() != "" {
		cfg.Password = v.GetStringValue()
	}
	if v, ok := f["main_stream"]; ok && v.GetStringValue() != "" {
		cfg.MainStream = v.GetStringValue()
	}
	if v, ok := f["fov"]; ok && v.GetNumberValue() > 0 {
		cfg.FOV = v.GetNumberValue()
	}
	if v, ok := f["range_min"]; ok {
		cfg.RangeMin = v.GetNumberValue()
	}
	if v, ok := f["range_max"]; ok {
		cfg.RangeMax = v.GetNumberValue()
	}
	if v, ok := f["heading"]; ok {
		cfg.Heading = v.GetNumberValue()
	}
	if v, ok := f["latency_ms"]; ok {
		cfg.LatencyMs = int32(max(-2000, min(2000, v.GetNumberValue())))
	}
	return cfg
}
