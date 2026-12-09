package simcam

import (
	"runtime"

	"github.com/projectqai/hydris/pkg/sysmem"
)

// renderCores is how many cores a frame is rendered on: all of them, but one
// on a very low end Android device, where rendering on several starves the
// rest of the node (and the device's own UI) of CPU.
var renderCores = func() int {
	if lowEndAndroid(runtime.GOOS, runtime.NumCPU(), sysmem.Total()) {
		return 1
	}
	return runtime.GOMAXPROCS(0)
}()

// lowEndAndroid reports whether a device is a very low end Android one: at
// most four cores, or less than 3 GB of memory.
func lowEndAndroid(goos string, cpus int, mem uint64) bool {
	if goos != "android" {
		return false
	}
	return cpus <= 4 || (mem > 0 && mem < 3<<30)
}
