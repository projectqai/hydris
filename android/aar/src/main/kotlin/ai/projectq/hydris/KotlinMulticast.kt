package ai.projectq.hydris

import android.content.Context
import android.net.wifi.WifiManager

/**
 * Holds Wi-Fi's multicast lock while the engine receives multicast, such as
 * the TAK mesh (gomobile hydris.PlatformMulticast). Without it Android filters
 * multicast out before it reaches the app; it only seems to work while another
 * app, say ATAK, happens to hold one.
 */
class KotlinMulticast(context: Context) : hydris.PlatformMulticast {
    private val lock = (context.applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager)
        .createMulticastLock("hydris").apply { setReferenceCounted(true) }

    override fun acquireMulticastLock() {
        lock.acquire()
    }

    override fun releaseMulticastLock() {
        if (lock.isHeld) lock.release()
    }
}
