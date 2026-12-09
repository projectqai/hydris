package sysmem

import "golang.org/x/sys/unix"

// physical is the device's memory.
func physical() uint64 {
	m, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0
	}
	return m
}
