package sysmem

import (
	"runtime"
	"testing"
)

func TestTotal(t *testing.T) {
	got := Total()
	switch runtime.GOOS {
	case "linux", "darwin", "windows", "android":
		if got < 64<<20 {
			t.Fatalf("Total %d: want the device's memory", got)
		}
	}
}
