package ai.projectq.hydris.hal

import android.Manifest
import android.content.Context
import android.content.pm.PackageManager
import android.location.Location
import android.location.LocationListener
import android.location.LocationManager
import android.location.LocationRequest
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.HandlerThread
import android.os.SystemClock
import android.util.Log
import androidx.core.content.ContextCompat
import androidx.core.location.LocationManagerCompat
import org.json.JSONObject
import java.util.concurrent.Executor

/**
 * Kotlin implementation of hydris.PlatformLocation (gomobile interface), on
 * Android's own LocationManager.
 *
 * Coarse keeps GNSS off to save energy, fine uses it. Both ask for precise
 * location, which sharpens what the low-power sources report, and both work
 * with approximate location if that is all the user grants. Permissions are
 * asked for only once [canAsk] says the app's UI is up, and once per accuracy
 * while the engine runs, so that an answer is not asked for again at every
 * start of the app.
 */
class KotlinLocation(
    private val context: Context,
    private val requestPermissions: (List<String>) -> Boolean,
    private val canAsk: () -> Boolean,
    private val onGranted: () -> Unit,
) : hydris.PlatformLocation {

    private val manager = context.getSystemService(Context.LOCATION_SERVICE) as LocationManager

    private var accuracy: String? = null
    private var listening = false
    private var listeningPrecise = false
    private var asking = false
    // the device has turned location off
    private var lost = false
    private val asked = mutableSetOf<String>()

    private val listener = object : LocationListener {
        override fun onLocationChanged(location: Location) = publish(location)

        override fun onProviderEnabled(provider: String) {
            synchronized(this@KotlinLocation) {
                if (!lost) return
                lost = false
                // At rest the minimum distance holds fixes back; a new request
                // gets one at once.
                val wanted = accuracy ?: return
                stopUpdates()
                startUpdates(wanted)
            }
        }

        override fun onProviderDisabled(provider: String) {
            synchronized(this@KotlinLocation) {
                // At rest no fixes come either, so the engine must be told.
                if (lost || LocationManagerCompat.isLocationEnabled(manager)) return
                lost = true
            }
            hydris.Hydris.getHalHandler()?.onLocationLost()
        }
        @Deprecated("Called only before Android 11")
        override fun onStatusChanged(provider: String?, status: Int, extras: Bundle?) {}
    }

    @Synchronized
    override fun startLocation(accuracy: String) {
        stopUpdates()
        this.accuracy = accuracy
        refresh()
    }

    @Synchronized
    override fun stopLocation() {
        accuracy = null
        stopUpdates()
    }

    /** The app's UI is up: asks for what is still missing. */
    @Synchronized
    fun onUiReady() = refresh()

    private fun granted(permission: String) =
        ContextCompat.checkSelfPermission(context, permission) == PackageManager.PERMISSION_GRANTED

    private fun fineGranted() = granted(Manifest.permission.ACCESS_FINE_LOCATION)
    private fun anyGranted() = fineGranted() || granted(Manifest.permission.ACCESS_COARSE_LOCATION)

    private fun refresh() {
        val wanted = accuracy ?: return
        // granted or taken back in the system settings meanwhile
        if (listening && listeningPrecise != fineGranted()) stopUpdates()
        if (!listening && anyGranted()) startUpdates(wanted)

        if (fineGranted() || asking || wanted in asked || !canAsk()) return

        asked += wanted
        asking = true
        val hadAny = anyGranted()
        // blocks until answered
        Thread {
            val answered = requestPermissions(
                listOf(Manifest.permission.ACCESS_FINE_LOCATION, Manifest.permission.ACCESS_COARSE_LOCATION),
            )
            synchronized(this) {
                asking = false
                if (answered || (!hadAny && anyGranted())) {
                    onGranted()
                    if (accuracy == wanted) {
                        stopUpdates()
                        startUpdates(wanted)
                    }
                }
            }
        }.start()
    }

    private fun startUpdates(accuracy: String) {
        val fine = accuracy == ACCURACY_FINE && fineGranted()
        val intervalMs = if (fine) FINE_INTERVAL_MS else COARSE_INTERVAL_MS
        val distanceM = if (fine) FINE_DISTANCE_M else COARSE_DISTANCE_M
        val providers = manager.allProviders
        val sources = if (fine) {
            listOf(LocationManager.GPS_PROVIDER, LocationManager.NETWORK_PROVIDER)
        } else {
            listOf(LocationManager.NETWORK_PROVIDER, LocationManager.PASSIVE_PROVIDER)
        }.filter { it in providers }

        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S &&
                LocationManager.FUSED_PROVIDER in providers
            ) {
                val request = LocationRequest.Builder(intervalMs)
                    .setQuality(
                        if (fine) LocationRequest.QUALITY_HIGH_ACCURACY
                        else LocationRequest.QUALITY_BALANCED_POWER_ACCURACY,
                    )
                    .setMinUpdateDistanceMeters(distanceM)
                    .build()
                val executor = Executor { handler.post(it) }
                manager.requestLocationUpdates(LocationManager.FUSED_PROVIDER, request, executor, listener)
            } else {
                for (source in sources) {
                    manager.requestLocationUpdates(source, intervalMs, distanceM, listener, handler.looper)
                }
            }
            listening = true
            listeningPrecise = fineGranted()
        } catch (e: SecurityException) {
            Log.w(TAG, "Location not permitted", e)
            return
        } catch (e: IllegalArgumentException) {
            Log.w(TAG, "Location not available", e)
            return
        }

        // something to show until the first update arrives, if still current
        sources.mapNotNull { source ->
            try {
                manager.getLastKnownLocation(source)
            } catch (_: SecurityException) {
                null
            }
        }.maxByOrNull { it.elapsedRealtimeNanos }
            ?.takeIf { SystemClock.elapsedRealtimeNanos() - it.elapsedRealtimeNanos < MAX_LAST_KNOWN_AGE_NS }
            ?.let { last -> handler.post { publish(last) } }
    }

    private fun stopUpdates() {
        if (listening) manager.removeUpdates(listener)
        listening = false
    }

    private fun publish(location: Location) {
        val fix = JSONObject().apply {
            put("Latitude", location.latitude)
            put("Longitude", location.longitude)
            if (location.hasAltitude()) put("Altitude", location.altitude)
            if (location.hasAccuracy()) put("AccuracyM", location.accuracy.toDouble())
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O && location.hasVerticalAccuracy()) {
                put("VerticalAccuracyM", location.verticalAccuracyMeters.toDouble())
            }
        }
        hydris.Hydris.getHalHandler()?.onLocation(fix.toString())
    }

    private companion object {
        const val TAG = "KotlinLocation"
        const val ACCURACY_FINE = "fine"
        const val COARSE_INTERVAL_MS = 60_000L
        const val COARSE_DISTANCE_M = 50f
        const val FINE_INTERVAL_MS = 5_000L
        const val FINE_DISTANCE_M = 5f
        // an older fix may show a place the device has since left
        const val MAX_LAST_KNOWN_AGE_NS = 120_000_000_000L

        // one for the process: a KotlinLocation is made at every engine start
        val handler by lazy {
            Handler(HandlerThread("hydris-location").also { it.start() }.looper)
        }
    }
}
