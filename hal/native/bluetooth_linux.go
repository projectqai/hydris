//go:build linux

package platform

import (
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"

	dbus "github.com/godbus/dbus/v5"
	"tinygo.org/x/bluetooth"
)

// bleProbeServices is a no-op on Linux. BlueZ aggregates service UUIDs
// from advertisements, scan responses, and its device cache, so the
// scan callback already receives the full set without a probe connect.
func bleProbeServices(_ bluetooth.Address) []string {
	return nil
}

// bleAdapterPath returns the D-Bus object path of the first BlueZ adapter.
func bleAdapterPath() (dbus.ObjectPath, error) {
	conn, err := dbus.SystemBus()
	if err != nil {
		return "", fmt.Errorf("connect to system bus: %w", err)
	}

	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := conn.Object("org.bluez", "/").
		Call("org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).
		Store(&objects); err != nil {
		return "", fmt.Errorf("enumerate BlueZ objects: %w", err)
	}

	for p := range objects {
		if _, ok := objects[p]["org.bluez.Adapter1"]; ok {
			return p, nil
		}
	}
	return "", fmt.Errorf("no BlueZ adapter found")
}

// bleWatchDisconnect calls onDrop once when BlueZ reports the device's
// Connected property going false (remote drop, supervision timeout,
// out of range). The tinygo Device does not expose this, so we watch
// the Device1 PropertiesChanged signal ourselves. The returned stop
// function must be called when the connection is closed locally.
func bleWatchDisconnect(addr bluetooth.Address, onDrop func()) (stop func()) {
	adapterPath, err := bleAdapterPath()
	if err != nil {
		slog.Warn("BLE disconnect events unavailable", "error", err)
		return func() {}
	}
	conn, err := dbus.SystemBus()
	if err != nil {
		slog.Warn("BLE disconnect events unavailable", "error", err)
		return func() {}
	}

	devPath := dbus.ObjectPath(string(adapterPath) + "/dev_" +
		strings.ReplaceAll(strings.ToUpper(addr.String()), ":", "_"))
	match := []dbus.MatchOption{
		dbus.WithMatchSender("org.bluez"),
		dbus.WithMatchObjectPath(devPath),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchMember("PropertiesChanged"),
	}

	sigCh := make(chan *dbus.Signal, 16)
	conn.Signal(sigCh)
	if err := conn.AddMatchSignal(match...); err != nil {
		conn.RemoveSignal(sigCh)
		slog.Warn("BLE disconnect events unavailable", "error", err)
		return func() {}
	}

	quit := make(chan struct{})
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			close(quit)
			_ = conn.RemoveMatchSignal(match...)
			conn.RemoveSignal(sigCh)
		})
	}
	go func() {
		for {
			select {
			case <-quit:
				return
			case sig, ok := <-sigCh:
				if !ok {
					return
				}
				if sig.Path != devPath || len(sig.Body) < 2 {
					continue
				}
				if iface, _ := sig.Body[0].(string); iface != "org.bluez.Device1" {
					continue
				}
				changes, _ := sig.Body[1].(map[string]dbus.Variant)
				if v, ok := changes["Connected"]; ok {
					if connected, _ := v.Value().(bool); !connected {
						// Unregister before calling out: an unread,
						// full channel would stall godbus dispatch.
						cleanup()
						onDrop()
						return
					}
				}
			}
		}
	}()

	return cleanup
}

// bleAdapter returns the first available BlueZ adapter. BlueZ may
// assign any hciN index depending on hardware order, so we query
// the ObjectManager instead of assuming hci0.
func bleAdapter() (*bluetooth.Adapter, error) {
	p, err := bleAdapterPath()
	if err != nil {
		return nil, err
	}
	return bluetooth.NewAdapter(path.Base(string(p))), nil
}
