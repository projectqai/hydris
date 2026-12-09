// Package sysmem tells how much memory this process may use.
package sysmem

import (
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// Total is the memory this process may use, in bytes: the device's, or
// less when a container (cgroup) or GOMEMLIMIT bounds it; 0 when unknown.
func Total() uint64 {
	t := physical()
	for _, l := range []uint64{cgroupLimit(), goLimit()} {
		if l > 0 && (t == 0 || l < t) {
			t = l
		}
	}
	return t
}

// goLimit is the Go runtime's soft memory limit, 0 when none is set.
func goLimit() uint64 {
	l := debug.SetMemoryLimit(-1)
	if l <= 0 || l == math.MaxInt64 {
		return 0
	}
	return uint64(l)
}

// cgroupLimit is the memory limit of this process's cgroup (v2, then v1),
// 0 when none.
func cgroupLimit() uint64 {
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		// "max", or v1's "unlimited" (a page short of MaxInt64)
		if err != nil || v >= math.MaxInt64/2 {
			return 0
		}
		return v
	}
	return 0
}
