package rt

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
	"github.com/projectqai/hydris/hal"
)

// ConnectBLEFunc establishes a BLE GATT connection via the HAL.
var ConnectBLEFunc = func(address string) (hal.BLEConnection, error) {
	return hal.ConnectBLE(address)
}

// WatchBLEAdvertisementsFunc subscribes to received BLE advertisements via the HAL.
var WatchBLEAdvertisementsFunc = func(cb func(hal.BLEDevice)) func() {
	return hal.WatchBLEAdvertisements(cb)
}

// OpenSerialFunc opens a serial port via the HAL.
var OpenSerialFunc = func(path string, baudRate int) (io.ReadWriteCloser, error) {
	return hal.OpenSerial(path, baudRate)
}

// setupDevice registers the Hydris.bluetooth and Hydris.serial namespaces on
// the VM. What they open is tracked in res and closed when the runtime ends.
func setupDevice(loop *eventloop.EventLoop, vm *goja.Runtime, res *resources) {
	bluetooth := vm.NewObject()

	// requestDevice(address) → BluetoothDevice
	// Modeled after navigator.bluetooth.requestDevice()
	// Returns a device object with a .gatt property for connecting.
	bluetooth.Set("requestDevice", func(call goja.FunctionCall) goja.Value {
		address := call.Argument(0).String()
		return wrapBluetoothDevice(loop, vm, address, res)
	})

	serial := vm.NewObject()

	// open(path, baudRate?) → Promise<SerialPort>
	serial.Set("open", func(call goja.FunctionCall) goja.Value {
		path := call.Argument(0).String()
		baudRate := 115200
		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Argument(1)) {
			baudRate = int(call.Argument(1).ToInteger())
		}
		promise, resolve, reject := vm.NewPromise()

		go func() {
			if OpenSerialFunc == nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(fmt.Errorf("serial not available on this platform")))
				})
				return
			}

			port, err := OpenSerialFunc(path, baudRate)
			if err != nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(err))
				})
				return
			}

			release := res.add(func() { _ = port.Close() })
			loop.RunOnLoop(func(vm *goja.Runtime) {
				obj := wrapSerialPort(loop, vm, port, release)
				_ = resolve(obj)
			})
		}()

		return vm.ToValue(promise)
	})

	// openBLEStream(address, { writeCharacteristic, readCharacteristic }) → Promise<SerialPort>
	// Convenience: wraps a BLE connection into a serial-like byte stream.
	bluetooth.Set("openBLEStream", func(call goja.FunctionCall) goja.Value {
		address := call.Argument(0).String()
		opts := call.Argument(1).ToObject(vm)
		writeUUID := opts.Get("writeCharacteristic").String()
		readUUID := opts.Get("readCharacteristic").String()

		promise, resolve, reject := vm.NewPromise()

		go func() {
			if ConnectBLEFunc == nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(fmt.Errorf("BLE not available on this platform")))
				})
				return
			}

			conn, err := ConnectBLEFunc(address)
			if err != nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(err))
				})
				return
			}

			stream, err := hal.NewStreamAdapter(conn, writeUUID, readUUID)
			if err != nil {
				_ = conn.Close()
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(err))
				})
				return
			}

			release := res.add(func() { _ = stream.Close() })
			loop.RunOnLoop(func(vm *goja.Runtime) {
				obj := wrapSerialPort(loop, vm, stream, release)
				_ = resolve(obj)
			})
		}()

		return vm.ToValue(promise)
	})

	hydris := vm.Get("Hydris")
	var hydrisObj *goja.Object
	if hydris == nil || goja.IsUndefined(hydris) {
		hydrisObj = vm.NewObject()
		vm.Set("Hydris", hydrisObj)
	} else {
		hydrisObj = hydris.ToObject(vm)
	}
	// watchAdvertisements(callback) → stop()
	// Calls callback(event) for every received advertisement, with the
	// same fields as a Web Bluetooth "advertisementreceived" event.
	bluetooth.Set("watchAdvertisements", func(call goja.FunctionCall) goja.Value {
		cb, ok := goja.AssertFunction(call.Argument(0))
		if !ok {
			panic(vm.NewTypeError("watchAdvertisements: callback required"))
		}
		stop := res.add(watchAdvertisements(loop, WatchBLEAdvertisementsFunc, func(vm *goja.Runtime, d hal.BLEDevice) {
			_, _ = cb(goja.Undefined(), advertisementEvent(vm, nil, d))
		}))
		return vm.ToValue(func(goja.FunctionCall) goja.Value {
			stop()
			return goja.Undefined()
		})
	})

	hydrisObj.Set("bluetooth", bluetooth)
	hydrisObj.Set("serial", serial)

}

// --- Web Bluetooth-style API ---
//
// Usage:
//   const device = Hydris.bluetooth.requestDevice("AA:BB:CC:DD:EE:FF");
//   const server = await device.gatt.connect();
//   const service = await server.getPrimaryService("service-uuid");
//   const char = await service.getCharacteristic("char-uuid");
//   await char.startNotifications();
//   char.addEventListener("characteristicvaluechanged", (evt) => {
//       const data = evt.target.value; // ArrayBuffer
//   });
//   await char.writeValue(new Uint8Array([...]));              // without response
//   await char.writeValueWithResponse(new Uint8Array([...]));  // acknowledged
//   await device.watchAdvertisements();
//   device.addEventListener("advertisementreceived", (evt) => {
//       evt.rssi; evt.manufacturerData; /* Map<companyId, ArrayBuffer> */
//       evt.serviceData;                /* Map<uuid, ArrayBuffer> */
//   });
//   const val = await char.readValue(); // ArrayBuffer
//   device.gatt.disconnect();

// bleListener is one addEventListener registration.
type bleListener struct {
	fn      goja.Value
	cb      goja.Callable
	once    bool
	removed bool
}

// bleListeners holds the listeners of one event. Callbacks may add or remove
// listeners while the event is firing.
type bleListeners struct {
	items []*bleListener
}

// add registers the handler and options of an addEventListener call.
func (ls *bleListeners) add(vm *goja.Runtime, call goja.FunctionCall) {
	fn := call.Argument(1)
	cb, ok := goja.AssertFunction(fn)
	if !ok {
		return
	}
	once := false
	if len(call.Arguments) > 2 && !goja.IsUndefined(call.Argument(2)) {
		opts := call.Argument(2).ToObject(vm)
		if v := opts.Get("once"); v != nil {
			once = v.ToBoolean()
		}
	}
	ls.items = append(ls.items, &bleListener{fn: fn, cb: cb, once: once})
}

// remove unregisters the first listener using fn, if there is one.
func (ls *bleListeners) remove(fn goja.Value) {
	for _, l := range ls.items {
		if l.fn.StrictEquals(fn) {
			ls.drop(l)
			return
		}
	}
}

func (ls *bleListeners) drop(target *bleListener) {
	target.removed = true
	ls.items = slices.DeleteFunc(slices.Clone(ls.items), func(l *bleListener) bool {
		return l == target
	})
}

// fire calls the listeners registered when the event started, skipping any
// that an earlier callback removed.
func (ls *bleListeners) fire(this goja.Value, args ...goja.Value) {
	for _, l := range slices.Clone(ls.items) {
		if l.removed {
			continue
		}
		if l.once {
			ls.drop(l)
		}
		_, _ = l.cb(this, args...)
	}
}

// wrapBluetoothDevice creates a BluetoothDevice-like object.
func wrapBluetoothDevice(loop *eventloop.EventLoop, vm *goja.Runtime, address string, res *resources) *goja.Object {
	device := vm.NewObject()
	device.Set("id", address)
	device.Set("name", address)

	// One listener list per supported event.
	deviceListeners := map[string]*bleListeners{
		"gattserverdisconnected": {},
		"advertisementreceived":  {},
	}

	gatt := vm.NewObject()

	device.Set("addEventListener", func(call goja.FunctionCall) goja.Value {
		if ls, ok := deviceListeners[call.Argument(0).String()]; ok {
			ls.add(vm, call)
		}
		return goja.Undefined()
	})

	device.Set("removeEventListener", func(call goja.FunctionCall) goja.Value {
		if ls, ok := deviceListeners[call.Argument(0).String()]; ok {
			ls.remove(call.Argument(1))
		}
		return goja.Undefined()
	})

	fireEvent := func(event string, evt *goja.Object) {
		deviceListeners[event].fire(device, evt)
	}
	fireDisconnect := func() {
		gatt.Set("connected", false)
		evt := vm.NewObject()
		evt.Set("type", "gattserverdisconnected")
		fireEvent("gattserverdisconnected", evt)
	}

	// watchAdvertisements() → Promise<void>
	// Starts delivering "advertisementreceived" events for this device.
	var stopAdverts func()
	device.Set("watchingAdvertisements", false)
	device.Set("watchAdvertisements", func(call goja.FunctionCall) goja.Value {
		promise, resolve, _ := vm.NewPromise()
		if stopAdverts == nil {
			stopAdverts = res.add(watchAdvertisements(loop, WatchBLEAdvertisementsFunc, func(vm *goja.Runtime, d hal.BLEDevice) {
				if !strings.EqualFold(d.Address, address) {
					return
				}
				fireEvent("advertisementreceived", advertisementEvent(vm, device, d))
			}))
			device.Set("watchingAdvertisements", true)
		}
		_ = resolve(goja.Undefined())
		return vm.ToValue(promise)
	})
	device.Set("unwatchAdvertisements", func(call goja.FunctionCall) goja.Value {
		if stopAdverts != nil {
			stopAdverts()
			stopAdverts = nil
			device.Set("watchingAdvertisements", false)
		}
		return goja.Undefined()
	})
	gatt.Set("connected", false)

	// set on the loop once connected: closes the connection and stops
	// tracking it
	var closeConn func()

	// gatt.connect() → Promise<BluetoothRemoteGATTServer>
	gatt.Set("connect", func(call goja.FunctionCall) goja.Value {
		promise, resolve, reject := vm.NewPromise()

		go func() {
			if ConnectBLEFunc == nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(fmt.Errorf("BLE not available on this platform")))
				})
				return
			}

			c, err := ConnectBLEFunc(address)
			if err != nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(err))
				})
				return
			}

			release := res.add(func() { _ = c.Close() })
			go func() {
				<-c.Disconnected()
				// a link the device dropped is closed here and no longer tracked
				release()
				loop.RunOnLoop(func(vm *goja.Runtime) {
					fireDisconnect()
				})
			}()
			loop.RunOnLoop(func(vm *goja.Runtime) {
				closeConn = release
				gatt.Set("connected", true)
				server := wrapGATTServer(loop, vm, c, gatt)
				_ = resolve(server)
			})
		}()

		return vm.ToValue(promise)
	})

	// gatt.disconnect()
	gatt.Set("disconnect", func(call goja.FunctionCall) goja.Value {
		if closeConn != nil {
			go closeConn()
		}
		return goja.Undefined()
	})

	device.Set("gatt", gatt)
	return device
}

// wrapGATTServer creates a BluetoothRemoteGATTServer-like object.
func wrapGATTServer(loop *eventloop.EventLoop, vm *goja.Runtime, conn hal.BLEConnection, gatt *goja.Object) *goja.Object {
	server := vm.NewObject()
	server.Set("connected", true)

	// getPrimaryService(uuid) → Promise<BluetoothRemoteGATTService>
	// We don't filter by service — all characteristics were discovered at connect time.
	server.Set("getPrimaryService", func(call goja.FunctionCall) goja.Value {
		serviceUUID := call.Argument(0).String()
		promise, resolve, _ := vm.NewPromise()

		// Resolve synchronously — services were already discovered.
		service := wrapGATTService(loop, vm, conn, serviceUUID)
		_ = resolve(service)

		return vm.ToValue(promise)
	})

	return server
}

// wrapGATTService creates a BluetoothRemoteGATTService-like object.
func wrapGATTService(loop *eventloop.EventLoop, vm *goja.Runtime, conn hal.BLEConnection, serviceUUID string) *goja.Object {
	service := vm.NewObject()
	service.Set("uuid", serviceUUID)

	// getCharacteristic(uuid) → Promise<BluetoothRemoteGATTCharacteristic>
	service.Set("getCharacteristic", func(call goja.FunctionCall) goja.Value {
		charUUID := call.Argument(0).String()
		promise, resolve, _ := vm.NewPromise()

		char := wrapGATTCharacteristic(loop, vm, conn, charUUID)
		_ = resolve(char)

		return vm.ToValue(promise)
	})

	return service
}

// wrapGATTCharacteristic creates a BluetoothRemoteGATTCharacteristic-like object.
func wrapGATTCharacteristic(loop *eventloop.EventLoop, vm *goja.Runtime, conn hal.BLEConnection, charUUID string) *goja.Object {
	char := vm.NewObject()
	char.Set("uuid", charUUID)

	listeners := map[string]*bleListeners{}
	listenersFor := func(event string) *bleListeners {
		ls := listeners[event]
		if ls == nil {
			ls = &bleListeners{}
			listeners[event] = ls
		}
		return ls
	}

	char.Set("addEventListener", func(call goja.FunctionCall) goja.Value {
		listenersFor(call.Argument(0).String()).add(vm, call)
		return goja.Undefined()
	})

	char.Set("removeEventListener", func(call goja.FunctionCall) goja.Value {
		listenersFor(call.Argument(0).String()).remove(call.Argument(1))
		return goja.Undefined()
	})

	fire := func(event string, args ...goja.Value) {
		listenersFor(event).fire(nil, args...)
	}

	// startNotifications() → Promise<void>
	char.Set("startNotifications", func(call goja.FunctionCall) goja.Value {
		promise, resolve, reject := vm.NewPromise()

		go func() {
			ch, err := conn.Subscribe(charUUID)
			if err != nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					_ = reject(vm.NewGoError(err))
				})
				return
			}

			loop.RunOnLoop(func(vm *goja.Runtime) {
				_ = resolve(char)
			})

			// Read loop — dispatches "characteristicvaluechanged" events.
			for data := range ch {
				d := data
				loop.RunOnLoop(func(vm *goja.Runtime) {
					// Web Bluetooth uses evt.target.value
					evt := vm.NewObject()
					evt.Set("type", "characteristicvaluechanged")
					target := vm.NewObject()
					target.Set("uuid", charUUID)
					target.Set("value", vm.NewArrayBuffer(d))
					evt.Set("target", target)
					fire("characteristicvaluechanged", evt)
				})
			}
		}()

		return vm.ToValue(promise)
	})

	// stopNotifications() → Promise<void>
	char.Set("stopNotifications", func(call goja.FunctionCall) goja.Value {
		promise, resolve, reject := vm.NewPromise()

		go func() {
			err := conn.Unsubscribe(charUUID)
			loop.RunOnLoop(func(vm *goja.Runtime) {
				if err != nil {
					_ = reject(vm.NewGoError(err))
				} else {
					_ = resolve(char)
				}
			})
		}()

		return vm.ToValue(promise)
	})

	// writeValue / writeValueWithoutResponse: ATT write command.
	// writeValueWithResponse: ATT write request, resolves on acknowledgement.
	// All → Promise<void>
	writer := func(write func(string, []byte) error) func(goja.FunctionCall) goja.Value {
		return func(call goja.FunctionCall) goja.Value {
			data := exportBytes(vm, call.Argument(0))
			promise, resolve, reject := vm.NewPromise()

			go func() {
				err := write(charUUID, data)
				loop.RunOnLoop(func(vm *goja.Runtime) {
					if err != nil {
						_ = reject(vm.NewGoError(err))
					} else {
						_ = resolve(goja.Undefined())
					}
				})
			}()

			return vm.ToValue(promise)
		}
	}
	char.Set("writeValue", writer(conn.WriteCharacteristic))
	char.Set("writeValueWithoutResponse", writer(conn.WriteCharacteristic))
	char.Set("writeValueWithResponse", writer(conn.WriteCharacteristicWithResponse))

	// readValue() → Promise<ArrayBuffer>
	char.Set("readValue", func(call goja.FunctionCall) goja.Value {
		promise, resolve, reject := vm.NewPromise()

		go func() {
			data, err := conn.ReadCharacteristic(charUUID)
			loop.RunOnLoop(func(vm *goja.Runtime) {
				if err != nil {
					_ = reject(vm.NewGoError(err))
				} else {
					_ = resolve(vm.NewArrayBuffer(data))
				}
			})
		}()

		return vm.ToValue(promise)
	})

	return char
}

// --- Serial Port API ---

// wrapSerialPort wraps an io.ReadWriteCloser in a JS object with
// addEventListener("data"), write(), close(). close() closes the port through
// release, which the runtime's resources also run when it ends.
func wrapSerialPort(loop *eventloop.EventLoop, vm *goja.Runtime, port io.ReadWriteCloser, release func()) *goja.Object {
	obj := vm.NewObject()
	obj.Set("readyState", 1) // OPEN

	type listener struct {
		cb   goja.Callable
		once bool
	}
	listeners := map[string][]listener{}

	obj.Set("addEventListener", func(call goja.FunctionCall) goja.Value {
		event := call.Argument(0).String()
		cb, ok := goja.AssertFunction(call.Argument(1))
		if !ok {
			return goja.Undefined()
		}
		once := false
		if len(call.Arguments) > 2 && !goja.IsUndefined(call.Argument(2)) {
			opts := call.Argument(2).ToObject(vm)
			if v := opts.Get("once"); v != nil {
				once = v.ToBoolean()
			}
		}
		listeners[event] = append(listeners[event], listener{cb, once})
		return goja.Undefined()
	})

	fire := func(event string, args ...goja.Value) {
		remaining := listeners[event][:0]
		for _, l := range listeners[event] {
			_, _ = l.cb(nil, args...)
			if !l.once {
				remaining = append(remaining, l)
			}
		}
		listeners[event] = remaining
	}

	// Background read loop.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := port.Read(buf)
			if n > 0 {
				data := make([]byte, n)
				copy(data, buf[:n])
				loop.RunOnLoop(func(vm *goja.Runtime) {
					evt := vm.NewObject()
					evt.Set("type", "data")
					evt.Set("data", vm.NewArrayBuffer(data))
					fire("data", evt)
				})
			}
			if err != nil {
				loop.RunOnLoop(func(vm *goja.Runtime) {
					obj.Set("readyState", 3)
					evt := vm.NewObject()
					evt.Set("type", "close")
					if err != io.EOF {
						evt.Set("error", err.Error())
					}
					fire("close", evt)
				})
				return
			}
		}
	}()

	// write(data) → Promise<void>
	obj.Set("write", func(call goja.FunctionCall) goja.Value {
		data := exportBytes(vm, call.Argument(0))
		promise, resolve, reject := vm.NewPromise()

		go func() {
			_, err := port.Write(data)
			loop.RunOnLoop(func(vm *goja.Runtime) {
				if err != nil {
					_ = reject(vm.NewGoError(err))
				} else {
					_ = resolve(goja.Undefined())
				}
			})
		}()

		return vm.ToValue(promise)
	})

	// close()
	obj.Set("close", func(call goja.FunctionCall) goja.Value {
		obj.Set("readyState", 3)
		go func() {
			release()
			loop.RunOnLoop(func(vm *goja.Runtime) {
				evt := vm.NewObject()
				evt.Set("type", "close")
				fire("close", evt)
			})
		}()
		return goja.Undefined()
	})

	return obj
}

// watchAdvertisements subscribes via sub and runs handle on the event
// loop for each advertisement. Returns a stop function.
func watchAdvertisements(
	loop *eventloop.EventLoop,
	sub func(func(hal.BLEDevice)) func(),
	handle func(vm *goja.Runtime, d hal.BLEDevice),
) (stop func()) {
	var mu sync.Mutex
	stopped := false
	unsub := sub(func(d hal.BLEDevice) {
		loop.RunOnLoop(func(vm *goja.Runtime) {
			mu.Lock()
			s := stopped
			mu.Unlock()
			if !s {
				handle(vm, d)
			}
		})
	})
	return func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		unsub()
	}
}

// advertisementEvent builds a Web Bluetooth BluetoothAdvertisingEvent-like
// object. manufacturerData is a Map<companyId, ArrayBuffer> and
// serviceData a Map<uuid, ArrayBuffer>.
func advertisementEvent(vm *goja.Runtime, device *goja.Object, d hal.BLEDevice) *goja.Object {
	newMap := func() (*goja.Object, func(k, v goja.Value)) {
		ctor, _ := goja.AssertConstructor(vm.Get("Map"))
		m, _ := ctor(nil)
		setFn, _ := goja.AssertFunction(m.Get("set"))
		return m, func(k, v goja.Value) { _, _ = setFn(m, k, v) }
	}

	evt := vm.NewObject()
	evt.Set("type", "advertisementreceived")
	if device != nil {
		evt.Set("device", device)
	}
	evt.Set("address", d.Address)
	evt.Set("name", d.Name)
	evt.Set("rssi", d.RSSI)
	// a copy: JS may change the array, and the slice is the watcher's
	evt.Set("uuids", slices.Clone(d.ServiceUUIDs))

	mfg, mfgSet := newMap()
	for _, m := range d.ManufacturerData {
		mfgSet(vm.ToValue(int(m.CompanyID)), vm.ToValue(vm.NewArrayBuffer(append([]byte(nil), m.Data...))))
	}
	evt.Set("manufacturerData", mfg)

	svc, svcSet := newMap()
	for _, sd := range d.ServiceData {
		svcSet(vm.ToValue(sd.UUID), vm.ToValue(vm.NewArrayBuffer(append([]byte(nil), sd.Data...))))
	}
	evt.Set("serviceData", svc)
	return evt
}
