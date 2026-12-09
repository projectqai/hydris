package platform

// Runs against the host adapter: HW_BLE=1 go test ./hal/native/ -run HW

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal"
)

func discovering(t *testing.T) bool {
	out, err := exec.Command("bluetoothctl", "show").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(out), "Discovering: yes")
}

func TestHWQuickStopLeavesNoScan(t *testing.T) {
	if os.Getenv("HW_BLE") == "" {
		t.Skip("needs HW_BLE=1 and a BlueZ adapter")
	}
	for i := 0; i < 5; i++ {
		stop, err := scanner.subscribe(func(hal.BLEDevice) {})
		if err != nil {
			t.Fatal(err)
		}
		stop() // before Scan got going
		time.Sleep(4 * time.Second)
		if discovering(t) {
			t.Fatalf("round %d: discovery still on after the last watcher stopped", i)
		}
	}
}
