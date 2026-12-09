package ai.projectq.hydris.hal

import android.Manifest
import android.bluetooth.*
import android.bluetooth.le.ScanCallback
import android.bluetooth.le.ScanResult
import android.content.Context
import android.os.Build
import android.os.SystemClock
import android.util.Base64
import android.util.Log
import org.json.JSONArray
import org.json.JSONObject
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.withLock

/**
 * Per-connection state holding the GATT instance and pending operation latches.
 * Android runs one GATT operation per connection at a time, so every operation
 * holds [opLock] until its callback arrives or it times out.
 */
private class GattConnection(val gatt: BluetoothGatt) {
    val opLock = ReentrantLock()

    @Volatile var readUuid: UUID? = null
    var readLatch: CountDownLatch? = null
    var readResult: ByteArray? = null
    var readError: Exception? = null

    // The characteristic (or, for a CCCD, its characteristic) the write in
    // flight is for: a late callback of a write that timed out must not
    // complete the next one.
    @Volatile var writeUuid: UUID? = null
    var writeLatch: CountDownLatch? = null
    var writeError: Exception? = null

    fun completeWrite(uuid: UUID, status: Int, what: String) {
        if (uuid != writeUuid) return
        if (status != BluetoothGatt.GATT_SUCCESS) {
            writeError = Exception("$what failed with status $status")
        }
        writeLatch?.countDown()
    }

    /** Fails what is in flight: the link is gone and no callback will come. */
    fun abort() {
        readError = Exception("Disconnected")
        readLatch?.countDown()
        writeError = Exception("Disconnected")
        writeLatch?.countDown()
    }

    fun find(uuid: UUID): BluetoothGattCharacteristic? =
        gatt.services.flatMap { it.characteristics }.find { it.uuid == uuid }

    fun completeRead(uuid: UUID, value: ByteArray?, status: Int) {
        if (uuid != readUuid) return
        if (status == BluetoothGatt.GATT_SUCCESS) {
            readResult = value
        } else {
            readError = Exception("Read failed with status $status")
        }
        readLatch?.countDown()
    }
}

private class DiscoveredDevice(val json: JSONObject, val lastSeenMs: Long)

/**
 * Result of probing the GATT services of a device that is already connected
 * at the OS level. [uuids] is null when the probe failed.
 */
private class ConnectedProbe(val uuids: List<String>?, val atMs: Long)

/**
 * Kotlin implementation of hydris.PlatformBLE (gomobile interface).
 */
class KotlinBLE(
    private val context: Context,
    private val requestPermission: (String) -> Boolean,
    private val requestPermissions: (List<String>) -> Boolean = { perms -> perms.all { requestPermission(it) } }
) : hydris.PlatformBLE {

    companion object {
        private const val TAG = "HydrisBLE"
        private val CCCD_UUID = UUID.fromString("00002902-0000-1000-8000-00805f9b34fb")
        private const val SCAN_PUBLISH_INTERVAL_MS = 5_000L

        // A long-running scan can stop reporting new devices, and Android
        // downgrades scans that run for 30 minutes, so scans are restarted.
        private const val SCAN_RESTART_INTERVAL_MS = 30_000L

        // Two restart cycles without an advertisement means the address is gone.
        private const val DEVICE_STALE_MS = 60_000L

        // How long a device object is kept after it was last seen, for a
        // connect to an address the scan reported a while ago.
        private const val KNOWN_DEVICE_KEEP_MS = 10 * 60_000L

        private const val PROBE_TIMEOUT_S = 5L
        private const val PROBE_RETRY_MS = 60_000L
    }

    private val bluetoothManager = context.getSystemService(Context.BLUETOOTH_SERVICE) as? BluetoothManager
    private val adapter: BluetoothAdapter? get() = bluetoothManager?.adapter
    private val nextHandle = AtomicLong(1)
    private val connections = ConcurrentHashMap<Long, GattConnection>()
    // SimpleDateFormat is not thread-safe; scan callbacks run on one binder thread.
    private val isoFormat = SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss.SSS'Z'", Locale.US)
        .apply { timeZone = TimeZone.getTimeZone("UTC") }
    private val discoveredDevices = ConcurrentHashMap<String, DiscoveredDevice>()
    // BluetoothDevice objects from scan results and the OS connection list.
    // They carry the address type (public/random), which getRemoteDevice() does not.
    private val knownDevices = KnownDevices<BluetoothDevice>(KNOWN_DEVICE_KEEP_MS)
    // Service UUIDs of devices that are connected at the OS level but do not advertise.
    private val connectedProbes = ConcurrentHashMap<String, ConnectedProbe>()
    private var scanThread: Thread? = null

    private val scanCallback = object : ScanCallback() {
        override fun onScanResult(callbackType: Int, result: ScanResult) {
            val device = result.device
            knownDevices.seen(device.address, device, SystemClock.elapsedRealtime())
            val name = try { device.name ?: "" } catch (_: SecurityException) { "" }
            val uuids = JSONArray().apply {
                result.scanRecord?.serviceUuids?.forEach { put(it.toString()) }
            }
            val record = result.scanRecord
            val mfg = JSONArray()
            val sparse = record?.manufacturerSpecificData
            if (sparse != null) {
                for (i in 0 until sparse.size()) {
                    mfg.put(JSONObject().apply {
                        put("CompanyID", sparse.keyAt(i))
                        put("Data", Base64.encodeToString(sparse.valueAt(i), Base64.NO_WRAP))
                    })
                }
            }
            val svcData = JSONArray()
            record?.serviceData?.forEach { (uuid, bytes) ->
                svcData.put(JSONObject().apply {
                    put("UUID", uuid.toString())
                    put("Data", Base64.encodeToString(bytes, Base64.NO_WRAP))
                })
            }
            // timestampNanos is elapsed-realtime; convert to wall clock.
            val seenMs = System.currentTimeMillis() -
                (SystemClock.elapsedRealtimeNanos() - result.timestampNanos) / 1_000_000
            val packet = JSONObject().apply {
                put("Address", device.address)
                put("Name", name)
                put("RSSI", result.rssi)
                put("ServiceUUIDs", uuids)
                put("ManufacturerData", mfg)
                put("ServiceData", svcData)
                put("LastSeen", isoFormat.format(Date(seenMs)))
            }

            // Snapshot keeps the best data across packets (advert vs scan response).
            val entry = JSONObject(packet.toString())
            discoveredDevices[device.address]?.json?.let { prev ->
                if (name.isEmpty()) entry.put("Name", prev.optString("Name"))
                if (uuids.length() == 0) entry.put("ServiceUUIDs", prev.optJSONArray("ServiceUUIDs"))
                if (mfg.length() == 0) entry.put("ManufacturerData", prev.optJSONArray("ManufacturerData"))
                if (svcData.length() == 0) entry.put("ServiceData", prev.optJSONArray("ServiceData"))
            }
            discoveredDevices[device.address] = DiscoveredDevice(entry, SystemClock.elapsedRealtime())

            // Per-packet delivery; carries only this packet's data.
            try {
                hydris.Hydris.getHalHandler()?.onBLEAdvertisement(packet.toString())
            } catch (_: Exception) {}
        }
    }

    // Connected peripherals usually stop advertising, so they are kept.
    private fun publishDevices() {
        val cutoff = SystemClock.elapsedRealtime() - DEVICE_STALE_MS
        val connected = connections.values.map { it.gatt.device.address }.toSet()
        discoveredDevices.entries.removeAll { (address, device) ->
            device.lastSeenMs < cutoff && address !in connected
        }
        knownDevices.prune(SystemClock.elapsedRealtime(), connected)

        val arr = JSONArray()
        discoveredDevices.values.forEach { arr.put(it.json) }
        osConnectedDevices().forEach { arr.put(it) }
        try {
            hydris.Hydris.getHalHandler()?.onBLEDevices(arr.toString())
        } catch (_: Exception) {}
    }

    /**
     * Returns the devices that the OS holds a GATT link to and that are not
     * in the scan results.
     *
     * A peripheral that has a connection usually stops advertising, so the scan
     * never reports it. This happens when another app holds the link, or when
     * Android keeps the link after this process closed its GATT client (for
     * example after an engine hard reset or an app restart). Without this list
     * such a device stays invisible until its link drops.
     */
    private fun osConnectedDevices(): List<JSONObject> {
        val connected = try {
            bluetoothManager?.getConnectedDevices(BluetoothProfile.GATT) ?: emptyList()
        } catch (_: SecurityException) {
            emptyList()
        }
        connectedProbes.keys.retainAll(connected.map { it.address }.toSet())

        val now = SystemClock.elapsedRealtime()
        val result = mutableListOf<JSONObject>()
        for (device in connected) {
            knownDevices.stillThere(device.address, device, now)
            if (discoveredDevices.containsKey(device.address)) continue

            var probe = connectedProbes[device.address]
            if (probe == null || (probe.uuids == null && now - probe.atMs > PROBE_RETRY_MS)) {
                probe = ConnectedProbe(probeServiceUuids(device), now)
                connectedProbes[device.address] = probe
            }
            val uuids = probe.uuids ?: continue
            val name = try { device.name ?: "" } catch (_: SecurityException) { "" }
            result += JSONObject().apply {
                put("Address", device.address)
                put("Name", name)
                put("RSSI", 0) // no advertisement, so no RSSI. 0 means unknown.
                put("ServiceUUIDs", JSONArray(uuids))
            }
        }
        return result
    }

    /**
     * Reads the GATT service list of a device that is already connected.
     * The link is already up and the stack caches the GATT database, so this is fast.
     * Returns null on failure.
     */
    private fun probeServiceUuids(device: BluetoothDevice): List<String>? {
        val latch = CountDownLatch(1)
        val result = AtomicReference<List<String>?>(null)
        val gatt = try {
            device.connectGatt(context, false, object : BluetoothGattCallback() {
                override fun onConnectionStateChange(gatt: BluetoothGatt, status: Int, newState: Int) {
                    if (newState != BluetoothProfile.STATE_CONNECTED) {
                        latch.countDown()
                        return
                    }
                    try {
                        if (!gatt.discoverServices()) latch.countDown()
                    } catch (_: SecurityException) {
                        latch.countDown()
                    }
                }

                override fun onServicesDiscovered(gatt: BluetoothGatt, status: Int) {
                    if (status == BluetoothGatt.GATT_SUCCESS) {
                        result.set(gatt.services.map { it.uuid.toString() })
                    }
                    latch.countDown()
                }
            }, BluetoothDevice.TRANSPORT_LE)
        } catch (e: SecurityException) {
            Log.w(TAG, "GATT probe permission denied", e)
            return null
        } ?: return null

        try {
            latch.await(PROBE_TIMEOUT_S, TimeUnit.SECONDS)
        } finally {
            try { gatt.disconnect(); gatt.close() } catch (_: SecurityException) {}
        }
        val uuids = result.get()
        Log.i(TAG, "probed connected device ${device.address}: ${uuids?.size ?: "failed"} services")
        return uuids
    }

    @Synchronized
    private fun restartScan(owner: Thread) {
        if (scanThread !== owner) return
        try {
            adapter?.bluetoothLeScanner?.let {
                it.stopScan(scanCallback)
                it.startScan(scanCallback)
            }
        } catch (e: SecurityException) {
            Log.w(TAG, "BLE scan restart denied", e)
        } catch (e: IllegalStateException) {
            Log.w(TAG, "BLE scan restart failed", e)
        }
    }

    private fun runScanLoop() {
        val self = Thread.currentThread()
        var lastRestart = SystemClock.elapsedRealtime()
        try {
            while (!self.isInterrupted) {
                Thread.sleep(SCAN_PUBLISH_INTERVAL_MS)
                val now = SystemClock.elapsedRealtime()
                if (now - lastRestart >= SCAN_RESTART_INTERVAL_MS) {
                    restartScan(self)
                    lastRestart = now
                }
                publishDevices()
            }
        } catch (_: InterruptedException) {}
    }

    @Synchronized
    override fun startScan() {
        if (scanThread != null) return
        val perms = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            listOf(Manifest.permission.BLUETOOTH_SCAN, Manifest.permission.BLUETOOTH_CONNECT)
        } else {
            listOf(Manifest.permission.ACCESS_FINE_LOCATION)
        }
        requestPermissions(perms)

        try {
            adapter?.bluetoothLeScanner?.startScan(scanCallback)
            scanThread = Thread { runScanLoop() }.also { it.start() }
        } catch (e: SecurityException) {
            Log.w(TAG, "BLE scan permission denied", e)
        }
    }

    @Synchronized
    override fun stopScan() {
        scanThread?.interrupt()
        scanThread = null
        try { adapter?.bluetoothLeScanner?.stopScan(scanCallback) } catch (_: SecurityException) {}
        discoveredDevices.clear()
        // GATT connections stay: their owners close them with disconnect().
        // The scan stops when its last watcher goes, which says nothing about
        // links opened to devices it found.
    }

    override fun connect(address: String): Long {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            if (!requestPermission(Manifest.permission.BLUETOOTH_CONNECT)) {
                throw Exception("BLE connect permission not granted")
            }
        }
        val device = knownDevices[address] ?: adapter?.getRemoteDevice(address)
            ?: throw Exception("Device not found: $address")

        val handle = nextHandle.getAndIncrement()
        val latch = CountDownLatch(1)
        var connectError: Exception? = null

        val pendingGatt = device.connectGatt(context, false, object : BluetoothGattCallback() {
            override fun onMtuChanged(gatt: BluetoothGatt, mtu: Int, status: Int) {
                try { gatt.discoverServices() } catch (e: SecurityException) {
                    connectError = e
                    latch.countDown()
                }
            }

            override fun onConnectionStateChange(gatt: BluetoothGatt, status: Int, newState: Int) {
                if (newState == BluetoothProfile.STATE_CONNECTED) {
                    connections[handle] = GattConnection(gatt)
                    try {
                        if (!gatt.requestMtu(517)) {
                            gatt.discoverServices()
                        }
                    } catch (e: SecurityException) {
                        connectError = e
                        latch.countDown()
                    }
                } else if (newState == BluetoothProfile.STATE_DISCONNECTED && connections.containsKey(handle)) {
                    connections.remove(handle)?.abort()
                    if (latch.count > 0) {
                        // still connecting: fail the connect instead of letting it time out
                        connectError = Exception("Disconnected while connecting, status=$status")
                        latch.countDown()
                    } else {
                        try {
                            hydris.Hydris.getHalHandler()?.onBLEDisconnect(handle)
                        } catch (_: Exception) {}
                    }
                    try { gatt.close() } catch (_: SecurityException) {}
                } else {
                    connectError = Exception("Connection failed status=$status newState=$newState")
                    try { gatt.close() } catch (_: SecurityException) {}
                    latch.countDown()
                }
            }

            override fun onServicesDiscovered(gatt: BluetoothGatt, status: Int) {
                if (status != BluetoothGatt.GATT_SUCCESS) {
                    connectError = Exception("Service discovery failed with status $status")
                }
                latch.countDown()
            }

            override fun onCharacteristicRead(gatt: BluetoothGatt, characteristic: BluetoothGattCharacteristic, value: ByteArray, status: Int) {
                connections[handle]?.completeRead(characteristic.uuid, value, status)
            }

            @Suppress("DEPRECATION")
            override fun onCharacteristicRead(gatt: BluetoothGatt, characteristic: BluetoothGattCharacteristic, status: Int) {
                connections[handle]?.completeRead(characteristic.uuid, characteristic.value, status)
            }

            override fun onCharacteristicWrite(gatt: BluetoothGatt, characteristic: BluetoothGattCharacteristic, status: Int) {
                connections[handle]?.completeWrite(characteristic.uuid, status, "Write")
            }

            override fun onDescriptorWrite(gatt: BluetoothGatt, descriptor: BluetoothGattDescriptor, status: Int) {
                val uuid = descriptor.characteristic?.uuid ?: return
                connections[handle]?.completeWrite(uuid, status, "Descriptor write")
            }

            override fun onCharacteristicChanged(gatt: BluetoothGatt, characteristic: BluetoothGattCharacteristic, value: ByteArray) {
                try {
                    hydris.Hydris.getHalHandler()?.onBLENotification(handle, characteristic.uuid.toString(), value)
                } catch (_: Exception) {}
            }

            @Suppress("DEPRECATION")
            override fun onCharacteristicChanged(gatt: BluetoothGatt, characteristic: BluetoothGattCharacteristic) {
                val value = characteristic.value ?: return
                try {
                    hydris.Hydris.getHalHandler()?.onBLENotification(handle, characteristic.uuid.toString(), value)
                } catch (_: Exception) {}
            }
        }, BluetoothDevice.TRANSPORT_LE)

        // connections has no entry until the link is up, so a failed attempt
        // must close the client returned by connectGatt or it stays registered.
        val closePending = {
            connections.remove(handle)
            try { pendingGatt?.disconnect(); pendingGatt?.close() } catch (_: SecurityException) {}
        }
        val connected = latch.await(10, TimeUnit.SECONDS)
        if (connectError != null) {
            closePending()
            throw connectError!!
        }
        if (!connected) {
            closePending()
            throw Exception("GATT connect timed out")
        }
        return handle
    }

    override fun disconnect(handle: Long) {
        val conn = connections.remove(handle) ?: return
        try { conn.gatt.disconnect(); conn.gatt.close() } catch (_: SecurityException) {}
    }

    override fun readCharacteristic(handle: Long, charUUID: String): ByteArray {
        val conn = connections[handle] ?: throw Exception("Not connected")
        val uuid = UUID.fromString(charUUID)

        conn.opLock.withLock {
            val char = conn.find(uuid) ?: throw Exception("Characteristic not found")
            val latch = CountDownLatch(1)
            conn.readResult = null
            conn.readError = null
            conn.readLatch = latch
            conn.readUuid = uuid
            try {
                if (!conn.gatt.readCharacteristic(char)) throw Exception("Read could not be started")
                if (!latch.await(5, TimeUnit.SECONDS)) throw Exception("Read timed out")
            } finally {
                conn.readUuid = null
            }
            conn.readError?.let { throw it }
            return conn.readResult ?: throw Exception("Read returned no value")
        }
    }

    /**
     * Write without response (ATT write command). Falls back to a write with
     * response when the characteristic does not allow writes without response,
     * as Web Bluetooth's writeValue() does.
     */
    override fun writeCharacteristic(handle: Long, charUUID: String, data: ByteArray) {
        write(handle, charUUID, data, BluetoothGattCharacteristic.WRITE_TYPE_NO_RESPONSE)
    }

    /** Write with response; returns once the peripheral acknowledged. */
    override fun writeCharacteristicWithResponse(handle: Long, charUUID: String, data: ByteArray) {
        write(handle, charUUID, data, BluetoothGattCharacteristic.WRITE_TYPE_DEFAULT)
    }

    private fun write(handle: Long, charUUID: String, data: ByteArray, requestedType: Int) {
        val conn = connections[handle] ?: throw Exception("Not connected")
        val uuid = UUID.fromString(charUUID)

        conn.opLock.withLock {
            val char = conn.find(uuid) ?: throw Exception("Characteristic not found")
            val canWriteNoResponse =
                (char.properties and BluetoothGattCharacteristic.PROPERTY_WRITE_NO_RESPONSE) != 0
            val writeType =
                if (requestedType == BluetoothGattCharacteristic.WRITE_TYPE_NO_RESPONSE && !canWriteNoResponse) {
                    BluetoothGattCharacteristic.WRITE_TYPE_DEFAULT
                } else {
                    requestedType
                }
            awaitWrite(conn, uuid, "Write") {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    conn.gatt.writeCharacteristic(char, data, writeType) == BluetoothStatusCodes.SUCCESS
                } else {
                    @Suppress("DEPRECATION")
                    char.writeType = writeType
                    @Suppress("DEPRECATION")
                    char.value = data
                    @Suppress("DEPRECATION")
                    conn.gatt.writeCharacteristic(char)
                }
            }
        }
    }

    private fun writeCccd(conn: GattConnection, char: BluetoothGattCharacteristic, cccd: BluetoothGattDescriptor, value: ByteArray) {
        awaitWrite(conn, char.uuid, "Descriptor write") {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                conn.gatt.writeDescriptor(cccd, value) == BluetoothStatusCodes.SUCCESS
            } else {
                @Suppress("DEPRECATION")
                cccd.value = value
                @Suppress("DEPRECATION")
                conn.gatt.writeDescriptor(cccd)
            }
        }
    }

    /**
     * Runs start, which begins a write and reports whether the stack took it,
     * then waits for its callback. Throws when the write was refused, failed,
     * timed out or the link dropped. The caller holds opLock.
     */
    private fun awaitWrite(conn: GattConnection, uuid: UUID, what: String, start: () -> Boolean) {
        val latch = CountDownLatch(1)
        conn.writeError = null
        conn.writeLatch = latch
        conn.writeUuid = uuid
        try {
            if (!start()) throw Exception("$what could not be started")
            if (!latch.await(5, TimeUnit.SECONDS)) throw Exception("$what timed out")
        } finally {
            conn.writeUuid = null
            conn.writeLatch = null
        }
        conn.writeError?.let { throw it }
    }

    override fun subscribe(handle: Long, charUUID: String) {
        val conn = connections[handle] ?: throw Exception("Not connected")
        val uuid = UUID.fromString(charUUID)

        conn.opLock.withLock {
            val char = conn.find(uuid) ?: throw Exception("Characteristic not found")
            conn.gatt.setCharacteristicNotification(char, true)

            // prefer notification over indication when both supported
            val cccd = char.getDescriptor(CCCD_UUID) ?: return
            val isNotify = (char.properties and BluetoothGattCharacteristic.PROPERTY_NOTIFY) != 0
            writeCccd(
                conn,
                char,
                cccd,
                if (isNotify) BluetoothGattDescriptor.ENABLE_NOTIFICATION_VALUE
                else BluetoothGattDescriptor.ENABLE_INDICATION_VALUE,
            )
        }
    }

    override fun unsubscribe(handle: Long, charUUID: String) {
        val conn = connections[handle] ?: return
        val uuid = UUID.fromString(charUUID)

        conn.opLock.withLock {
            val char = conn.find(uuid) ?: return
            conn.gatt.setCharacteristicNotification(char, false)

            val cccd = char.getDescriptor(CCCD_UUID) ?: return
            writeCccd(conn, char, cccd, BluetoothGattDescriptor.DISABLE_NOTIFICATION_VALUE)
        }
    }
}
