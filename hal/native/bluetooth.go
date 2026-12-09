//go:build linux || windows

package platform

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/projectqai/hydris/hal"
	"tinygo.org/x/bluetooth"
)

const bleScanInterval = 5 * time.Second

var (
	bleMu          sync.Mutex
	bleConnections = make(map[int64]*bleConn)
	bleNextHandle  atomic.Int64
)

// bleScanner owns the single BlueZ/WinRT scan per process. The tinygo
// adapter allows only one Scan at a time, so snapshot watchers and
// per-advertisement watchers share it through subscribe.
type bleScanner struct {
	mu      sync.Mutex
	adapter *bluetooth.Adapter
	subs    map[int]func(hal.BLEDevice)
	next    int
	running bool
}

var scanner = &bleScanner{subs: make(map[int]func(hal.BLEDevice))}

// subscribe registers cb for every received advertisement and starts
// the scan if it is not running. cb runs on the scan goroutine and
// must not block.
func (s *bleScanner) subscribe(cb func(hal.BLEDevice)) (stop func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.running {
		adapter, err := bleAdapter()
		if err != nil {
			return nil, fmt.Errorf("find BLE adapter: %w", err)
		}
		if err := adapter.Enable(); err != nil {
			return nil, fmt.Errorf("enable BLE adapter: %w", err)
		}
		s.adapter = adapter
		s.running = true
		go s.scan(adapter)
	}

	id := s.next
	s.next++
	s.subs[id] = cb

	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.subs, id)
		if len(s.subs) == 0 && s.running {
			s.running = false
			_ = s.adapter.StopScan()
		}
	}, nil
}

func (s *bleScanner) scan(adapter *bluetooth.Adapter) {
	err := adapter.Scan(func(_ *bluetooth.Adapter, result bluetooth.ScanResult) {
		dev := bleDeviceFromScan(result)

		s.mu.Lock()
		// The last watcher may have stopped before Scan was far enough in
		// for StopScan to take, or a newer scan replaced this one: stop from
		// here, on the scan's own goroutine. (On Windows the adapter is one
		// object, so only the first applies.)
		if len(s.subs) == 0 || s.adapter != adapter {
			s.mu.Unlock()
			_ = adapter.StopScan()
			return
		}
		cbs := make([]func(hal.BLEDevice), 0, len(s.subs))
		for _, cb := range s.subs {
			cbs = append(cbs, cb)
		}
		s.mu.Unlock()

		for _, cb := range cbs {
			cb(dev)
		}
	})
	if err != nil {
		slog.Error("BLE scan failed", "error", err)
	}
	// The scan ended on its own (adapter off, discovery stopped).
	// Allow the next subscribe to restart it.
	s.mu.Lock()
	if s.adapter == adapter {
		s.running = false
	}
	s.mu.Unlock()
}

func bleDeviceFromScan(result bluetooth.ScanResult) hal.BLEDevice {
	dev := hal.BLEDevice{
		Address: result.Address.String(),
		Name:    result.LocalName(),
		RSSI:    int(result.RSSI),

		LastSeen: time.Now(),
	}
	for _, u := range result.ServiceUUIDs() {
		dev.ServiceUUIDs = append(dev.ServiceUUIDs, u.String())
	}
	for _, m := range result.ManufacturerData() {
		dev.ManufacturerData = append(dev.ManufacturerData, hal.BLEManufacturerData{
			CompanyID: m.CompanyID,
			Data:      append([]byte(nil), m.Data...),
		})
	}
	for _, sd := range result.ServiceData() {
		dev.ServiceData = append(dev.ServiceData, hal.BLEServiceData{
			UUID: sd.UUID.String(),
			Data: append([]byte(nil), sd.Data...),
		})
	}
	return dev
}

func bleWatchAdvertisements(cb func(hal.BLEDevice)) (stop func()) {
	stop, err := scanner.subscribe(cb)
	if err != nil {
		slog.Error("BLE advertisement watch failed", "error", err)
		return func() {}
	}
	return stop
}

func bleWatch(serviceUUIDs []string, cb func([]hal.BLEDevice)) (stop func()) {
	done := make(chan struct{})

	var mu sync.Mutex
	devices := make(map[string]*hal.BLEDevice)

	stopScan, err := scanner.subscribe(func(d hal.BLEDevice) {
		mu.Lock()
		defer mu.Unlock()
		existing, ok := devices[d.Address]
		if !ok {
			devices[d.Address] = &d
			return
		}
		// Merge: Windows delivers advertisement and scan response as
		// separate events, so keep the best data seen across packets.
		if d.Name != "" {
			existing.Name = d.Name
		}
		if len(d.ServiceUUIDs) > 0 {
			existing.ServiceUUIDs = d.ServiceUUIDs
		}
		if len(d.ManufacturerData) > 0 {
			existing.ManufacturerData = d.ManufacturerData
		}
		if len(d.ServiceData) > 0 {
			existing.ServiceData = d.ServiceData
		}
		existing.RSSI = d.RSSI
		existing.LastSeen = d.LastSeen
	})
	if err != nil {
		slog.Error("failed to start BLE scan", "error", err)
		return func() {}
	}

	// Probe devices for GATT services in the background so it
	// doesn't block the ticker from delivering snapshots.
	probed := make(map[string]bool)
	probeCh := make(chan hal.BLEDevice, 16)
	go func() {
		for d := range probeCh {
			addr, err := parseAddress(d.Address)
			if err != nil {
				continue
			}
			if uuids := bleProbeServices(addr); len(uuids) > 0 {
				mu.Lock()
				if dev, ok := devices[d.Address]; ok {
					dev.ServiceUUIDs = uuids
				}
				mu.Unlock()
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(bleScanInterval)
		defer ticker.Stop()
		defer close(probeCh)
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				mu.Lock()
				for _, d := range devices {
					if len(d.ServiceUUIDs) == 0 && !probed[d.Address] {
						probed[d.Address] = true
						select {
						case probeCh <- *d:
						default:
						}
					}
				}
				snapshot := make([]hal.BLEDevice, 0, len(devices))
				for _, d := range devices {
					snapshot = append(snapshot, *d)
				}
				mu.Unlock()
				cb(snapshot)
			}
		}
	}()

	return func() {
		close(done)
		stopScan()
	}
}

func bleConnect(address string) (int64, error) {
	adapter, err := bleAdapter()
	if err != nil {
		return 0, fmt.Errorf("find BLE adapter: %w", err)
	}
	if err := adapter.Enable(); err != nil {
		return 0, fmt.Errorf("enable BLE adapter: %w", err)
	}

	addr, err := parseAddress(address)
	if err != nil {
		return 0, fmt.Errorf("parse BLE address %q: %w", address, err)
	}

	device, err := adapter.Connect(addr, bluetooth.ConnectionParams{})
	if err != nil {
		return 0, fmt.Errorf("BLE connect %s: %w", address, err)
	}

	conn := &bleConn{
		address: address,
		device:  device,
		chars:   make(map[string]bluetooth.DeviceCharacteristic),
		subs:    make(map[string]*bleSubscription),
	}

	services, err := device.DiscoverServices(nil)
	if err != nil {
		_ = device.Disconnect()
		return 0, fmt.Errorf("discover services: %w", err)
	}

	for _, svc := range services {
		chars, err := svc.DiscoverCharacteristics(nil)
		if err != nil {
			continue
		}
		for _, c := range chars {
			conn.chars[c.UUID().String()] = c
		}
	}

	handle := bleNextHandle.Add(1)
	bleMu.Lock()
	bleConnections[handle] = conn
	bleMu.Unlock()

	// Started last so a drop during discovery surfaces as a connect
	// error rather than racing the handle registration.
	conn.stopWatch = bleWatchDisconnect(addr, conn.dropped)

	return handle, nil
}

func bleOnDisconnect(handle int64, cb func()) {
	bleMu.Lock()
	conn, ok := bleConnections[handle]
	bleMu.Unlock()
	if !ok {
		return
	}
	conn.mu.Lock()
	conn.onDisconnect = cb
	gone := conn.lost
	conn.mu.Unlock()
	// The link may have dropped before the callback was registered.
	if gone {
		cb()
	}
}

func bleDisconnect(handle int64) error {
	bleMu.Lock()
	conn, ok := bleConnections[handle]
	if ok {
		delete(bleConnections, handle)
	}
	bleMu.Unlock()
	if !ok {
		return fmt.Errorf("unknown BLE handle %d", handle)
	}
	return conn.Close()
}

func getbleConn(handle int64) (*bleConn, error) {
	bleMu.Lock()
	conn, ok := bleConnections[handle]
	bleMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown BLE handle %d", handle)
	}
	return conn, nil
}

func bleRead(handle int64, charUUID string) ([]byte, error) {
	conn, err := getbleConn(handle)
	if err != nil {
		return nil, err
	}
	return conn.ReadCharacteristic(charUUID)
}

func bleWriteWithResponse(handle int64, charUUID string, data []byte) error {
	conn, err := getbleConn(handle)
	if err != nil {
		return err
	}
	return conn.WriteCharacteristicWithResponse(charUUID, data)
}

func bleWrite(handle int64, charUUID string, data []byte) error {
	conn, err := getbleConn(handle)
	if err != nil {
		return err
	}
	return conn.WriteCharacteristic(charUUID, data)
}

func bleSubscribe(handle int64, charUUID string, cb func([]byte)) error {
	conn, err := getbleConn(handle)
	if err != nil {
		return err
	}
	conn.mu.Lock()
	defer conn.mu.Unlock()

	if conn.closed || conn.lost {
		return fmt.Errorf("BLE connection closed")
	}
	char, ok := conn.chars[charUUID]
	if !ok {
		return fmt.Errorf("characteristic %s not found", charUUID)
	}
	if _, dup := conn.subs[charUUID]; dup {
		return fmt.Errorf("characteristic %s already has notifications enabled", charUUID)
	}

	sub := &bleSubscription{ch: make(chan []byte, 64)}

	err = char.EnableNotifications(func(buf []byte) {
		data := make([]byte, len(buf))
		copy(data, buf)
		sub.send(data)
	})
	if err != nil {
		sub.close()
		return fmt.Errorf("enable notifications: %w", err)
	}
	// EnableNotifications records its D-Bus state on the receiver, and
	// char is a copy: store it back so Unsubscribe can undo it.
	conn.chars[charUUID] = char
	conn.subs[charUUID] = sub

	go func() {
		for data := range sub.ch {
			cb(data)
		}
	}()

	return nil
}

func bleUnsubscribe(handle int64, charUUID string) error {
	conn, err := getbleConn(handle)
	if err != nil {
		return err
	}
	return conn.Unsubscribe(charUUID)
}

// bleSubscription is a notification stream. send and close are
// serialized so a notification racing teardown never hits a closed channel.
type bleSubscription struct {
	mu     sync.Mutex
	ch     chan []byte
	closed bool
}

func (s *bleSubscription) send(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- data:
	default:
	}
}

func (s *bleSubscription) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

// bleConn wraps a tinygo bluetooth.Device.
type bleConn struct {
	address      string
	device       bluetooth.Device
	mu           sync.Mutex
	chars        map[string]bluetooth.DeviceCharacteristic
	subs         map[string]*bleSubscription
	closed       bool
	lost         bool // peripheral dropped the link
	onDisconnect func()
	stopWatch    func()
}

func (c *bleConn) ReadCharacteristic(uuid string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	char, ok := c.chars[uuid]
	if !ok {
		return nil, fmt.Errorf("characteristic %s not found", uuid)
	}
	buf := make([]byte, 512)
	n, err := char.Read(buf)
	if err != nil {
		return nil, err
	}
	if n > len(buf) {
		n = len(buf)
	}
	return buf[:n], nil
}

// WriteCharacteristic writes without response (ATT write command).
func (c *bleConn) WriteCharacteristic(uuid string, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	char, ok := c.chars[uuid]
	if !ok {
		return fmt.Errorf("characteristic %s not found", uuid)
	}
	_, err := char.WriteWithoutResponse(data)
	return err
}

// WriteCharacteristicWithResponse writes with response (ATT write
// request) and returns once the peripheral has acknowledged.
func (c *bleConn) WriteCharacteristicWithResponse(uuid string, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	char, ok := c.chars[uuid]
	if !ok {
		return fmt.Errorf("characteristic %s not found", uuid)
	}
	_, err := char.Write(data)
	return err
}

// Unsubscribe clears the CCCD (StopNotify on BlueZ) and ends the stream.
func (c *bleConn) Unsubscribe(uuid string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unsubscribeLocked(uuid)
}

func (c *bleConn) unsubscribeLocked(uuid string) error {
	sub, ok := c.subs[uuid]
	if !ok {
		return nil
	}
	delete(c.subs, uuid)

	var err error
	if char, ok := c.chars[uuid]; ok && !c.lost {
		// Disable first so no callback fires after the channel closes.
		err = char.EnableNotifications(nil)
		c.chars[uuid] = char
	}
	sub.close()
	if err != nil {
		return fmt.Errorf("disable notifications: %w", err)
	}
	return nil
}

// dropped is called when the platform reports the peripheral went away.
func (c *bleConn) dropped() {
	c.mu.Lock()
	if c.closed || c.lost {
		c.mu.Unlock()
		return
	}
	c.lost = true
	// The link is gone, so there is no CCCD to clear; just release
	// the local notification state and end the streams.
	for uuid, sub := range c.subs {
		if char, ok := c.chars[uuid]; ok {
			_ = char.EnableNotifications(nil)
			c.chars[uuid] = char
		}
		sub.close()
		delete(c.subs, uuid)
	}
	cb := c.onDisconnect
	c.mu.Unlock()

	if cb != nil {
		cb()
	}
}

func (c *bleConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	for uuid := range c.subs {
		_ = c.unsubscribeLocked(uuid)
	}
	stop := c.stopWatch
	c.mu.Unlock()

	// Stop watching first: an intentional disconnect is not a drop.
	if stop != nil {
		stop()
	}
	return c.device.Disconnect()
}

func parseAddress(addr string) (bluetooth.Address, error) {
	mac, err := bluetooth.ParseMAC(strings.ToUpper(addr))
	if err != nil {
		return bluetooth.Address{}, err
	}
	return bluetooth.Address{MACAddress: bluetooth.MACAddress{MAC: mac}}, nil
}
