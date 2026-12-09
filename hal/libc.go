package hal

import (
	"os"
	"strings"
	"sync"
)

// MuslLibc says whether this process runs on musl: Alpine, where a
// dynamically linked hydris starts through gcompat. Libraries built for
// glibc (NVIDIA's driver), and musl ones that use the C library's internals
// (Mesa's drivers), crash it there; backends that load such libraries
// decline on musl.
var MuslLibc = sync.OnceValue(func() bool {
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		return false
	}
	return strings.Contains(string(maps), "ld-musl-") || strings.Contains(string(maps), "libc.musl-")
})
