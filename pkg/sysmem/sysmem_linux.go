package sysmem

import "golang.org/x/sys/unix"

// physical is the device's memory (Linux and Android).
func physical() uint64 {
	var si unix.Sysinfo_t
	if unix.Sysinfo(&si) != nil {
		return 0
	}
	return uint64(si.Totalram) * uint64(si.Unit) //nolint:unconvert,gosec // field widths differ by arch
}
