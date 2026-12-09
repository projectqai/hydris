package mediaserver

import (
	"net"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/projectqai/hydris/hal"
)

// NewLoopbackWebRTCAPI is NewWebRTCAPI with ICE on IPv4 loopback only:
// tests then pair one candidate with one, not every interface of the node
// with every other.
func NewLoopbackWebRTCAPI() (*webrtc.API, error) {
	se := webrtc.SettingEngine{}
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	return newWebRTCAPI(nil, nil, se)
}

// SetSyncStale sets syncStale for the rest of the test.
func SetSyncStale(t testing.TB, d time.Duration) {
	old := syncStale.Swap(int64(d))
	t.Cleanup(func() { syncStale.Store(old) })
}

// WithoutH264Encoder makes the server act, for the rest of the test, as
// on a node that cannot encode H264.
func WithoutH264Encoder(t testing.TB) {
	old := canEncodeH264
	canEncodeH264 = func() bool { return false }
	t.Cleanup(func() { canEncodeH264 = old })
}

// WithSoftwareEncoders makes the server encode, for the rest of the test,
// with software backends only, and skips t on a node without one: for
// tests that read pictures back by their brightness, which a hardware
// encoder may shift by more than they can tell apart.
func WithSoftwareEncoders(t testing.TB) {
	if len(hal.SoftwareVideoEncoderNames("h264")) == 0 {
		t.Skip("no software H264 encoder on this node")
	}
	old := encoderNames
	encoderNames = hal.SoftwareVideoEncoderNames
	t.Cleanup(func() { encoderNames = old })
}
