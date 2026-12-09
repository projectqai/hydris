package ai.projectq.hydris.hal

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Test

class KnownDevicesTest {
    private val keep = 600_000L

    @Test
    fun keepsWhatWasSeenLately() {
        val known = KnownDevices<String>(keep)
        known.seen("AA", "scan-AA", 0)
        known.prune(keep, emptySet())
        assertEquals("scan-AA", known["AA"])
    }

    @Test
    fun dropsWhatWasNotSeenForTooLong() {
        val known = KnownDevices<String>(keep)
        known.seen("AA", "scan-AA", 0)
        known.prune(keep + 1, emptySet())
        assertNull(known["AA"])
        assertEquals(0, known.size)
    }

    @Test
    fun seeingAgainKeepsItLonger() {
        val known = KnownDevices<String>(keep)
        known.seen("AA", "scan-AA", 0)
        known.seen("AA", "scan-AA-2", keep)
        known.prune(keep + 1, emptySet())
        assertEquals("scan-AA-2", known["AA"])
    }

    @Test
    fun keepsConnectedDevicesHoweverOld() {
        val known = KnownDevices<String>(keep)
        known.seen("AA", "scan-AA", 0)
        known.prune(10 * keep, setOf("AA"))
        assertEquals("scan-AA", known["AA"])
    }

    @Test
    fun stillThereKeepsTheScanResultsDevice() {
        val known = KnownDevices<String>(keep)
        val fromScan = "scan-AA"
        known.seen("AA", fromScan, 0)
        known.stillThere("AA", "os-AA", keep)
        known.prune(keep + 1, emptySet())
        assertSame(fromScan, known["AA"])
    }

    @Test
    fun stillThereAddsWhatWasUnknown() {
        val known = KnownDevices<String>(keep)
        known.stillThere("AA", "os-AA", 0)
        assertEquals("os-AA", known["AA"])
    }

    // Addresses that rotate, as most phones and trackers do: the map holds
    // only those seen within keep, not every one ever seen.
    @Test
    fun rotatingAddressesStayBounded() {
        val known = KnownDevices<String>(keep)
        val step = 5_000L
        for (i in 0 until 10_000) {
            val now = i * step
            known.seen("addr-$i", "d$i", now)
            known.prune(now, emptySet())
        }
        assertEquals((keep / step + 1).toInt(), known.size)
    }
}
