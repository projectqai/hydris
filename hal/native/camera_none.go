//go:build !(linux && !android && (amd64 || arm64))

package platform

import "github.com/projectqai/hydris/hal"

// Cameras are V4L2 through gaal on 64-bit Linux, and have no backend yet
// elsewhere: left nil, they are unsupported.
var (
	cameraWatch func(func([]hal.CameraDevice)) func()
	cameraOpen  func(string, hal.CameraOptions) (int64, error)
	cameraRead  func(int64) (hal.CameraFrame, error)
	cameraClose func(int64) error

	cameraControls    func(string) ([]hal.CameraControl, error)
	cameraSetControls func(string, map[string]int64) error
)
