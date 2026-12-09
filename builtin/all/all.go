// Package all imports all builtin controllers so that a single
//
//	_ "github.com/projectqai/hydris/builtin/all"
//
// is enough to register every built-in. Keep this list in sync
// when adding or removing builtins. moxgo.go imports moxgo, which
// 32-bit ARM builds leave out.
package all

import (
	_ "github.com/projectqai/hydris/builtin/adsblol"
	_ "github.com/projectqai/hydris/builtin/artifacts"
	_ "github.com/projectqai/hydris/builtin/asterix"
	_ "github.com/projectqai/hydris/builtin/authn"
	_ "github.com/projectqai/hydris/builtin/axis"
	_ "github.com/projectqai/hydris/builtin/camera"
	_ "github.com/projectqai/hydris/builtin/edgetx"
	_ "github.com/projectqai/hydris/builtin/federation"
	_ "github.com/projectqai/hydris/builtin/hal"
	_ "github.com/projectqai/hydris/builtin/joystick"
	_ "github.com/projectqai/hydris/builtin/lora"
	_ "github.com/projectqai/hydris/builtin/mavlink"
	_ "github.com/projectqai/hydris/builtin/mdns"
	_ "github.com/projectqai/hydris/builtin/meshtastic"
	_ "github.com/projectqai/hydris/builtin/netscan"
	_ "github.com/projectqai/hydris/builtin/nmea"
	_ "github.com/projectqai/hydris/builtin/observe"
	_ "github.com/projectqai/hydris/builtin/onvif"
	_ "github.com/projectqai/hydris/builtin/playground"
	_ "github.com/projectqai/hydris/builtin/plugins"
	_ "github.com/projectqai/hydris/builtin/recorder"
	_ "github.com/projectqai/hydris/builtin/reolink"
	_ "github.com/projectqai/hydris/builtin/simcam"
	_ "github.com/projectqai/hydris/builtin/spacetrack"
	_ "github.com/projectqai/hydris/builtin/tailscale"
	_ "github.com/projectqai/hydris/builtin/tak"
	_ "github.com/projectqai/hydris/builtin/webcam"
)
