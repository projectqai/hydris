package ai.projectq.hydris.hal

import java.util.concurrent.ConcurrentHashMap

/**
 * The devices seen lately, by address, so a connect to an address the scan
 * reported uses the device object the OS handed over: it carries the address
 * type (public/random), which getRemoteDevice() does not.
 *
 * Entries go once unseen for keepMs. Most phones and trackers rotate their
 * address every 15 minutes, so in a busy place a map that only grows takes on
 * a new entry every few seconds.
 *
 * D is BluetoothDevice on the phone; it is generic so the rules can be tested
 * on the JVM.
 */
internal class KnownDevices<D : Any>(private val keepMs: Long) {
    private class Entry<D>(val device: D, val lastSeenMs: Long)

    private val entries = ConcurrentHashMap<String, Entry<D>>()

    /** Records device as seen at nowMs, replacing what was known of it. */
    fun seen(address: String, device: D, nowMs: Long) {
        entries[address] = Entry(device, nowMs)
    }

    /**
     * Marks address as seen at nowMs, keeping the device object already known:
     * one from a scan result carries more than one from the OS link list.
     */
    fun stillThere(address: String, device: D, nowMs: Long) {
        entries.compute(address) { _, known -> Entry(known?.device ?: device, nowMs) }
    }

    operator fun get(address: String): D? = entries[address]?.device

    /** Drops what was last seen before nowMs - keepMs, except addresses in keep. */
    fun prune(nowMs: Long, keep: Set<String>) {
        val cutoff = nowMs - keepMs
        entries.entries.removeAll { (address, e) -> e.lastSeenMs < cutoff && address !in keep }
    }

    val size: Int get() = entries.size
}
