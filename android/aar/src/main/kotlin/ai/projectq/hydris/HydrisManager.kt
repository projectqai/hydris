package ai.projectq.hydris

import android.app.Activity
import android.app.ActivityManager
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.os.IBinder
import android.os.Message
import android.os.Messenger
import android.os.RemoteException
import android.util.Log
import androidx.core.content.ContextCompat
import hydris.Hydris
import ai.projectq.hydris.hal.KotlinBLE
import ai.projectq.hydris.hal.KotlinCamera
import ai.projectq.hydris.hal.KotlinNsd
import ai.projectq.hydris.hal.KotlinSerial
import ai.projectq.hydris.hal.KotlinJoystick
import ai.projectq.hydris.hal.KotlinLocation
import ai.projectq.hydris.hal.KotlinSensors
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

/**
 * The app's side and the engine's side of hydris on Android.
 *
 * The engine runs in a process of its own (":engine", see the manifest), in
 * the foreground service [HydrisEngineService], so that Android may end the
 * app's process, React Native and all, while the engine goes on. The app's
 * process only starts and stops the service, and forwards what only its
 * activity gets: gamepad input ([setActivity]). The engine's process asks for
 * runtime permissions itself, through [PermissionActivity].
 */
object HydrisManager {
    private const val TAG = "HydrisManager"
    private const val PERMISSION_REQUEST_BASE = 9000
    // how long the permission activity may take to come up before it is
    // taken that Android does not let it (the app is not visible)
    private const val PERMISSION_ACTIVITY_START_S = 5L
    private const val PERMISSION_ANSWER_S = 60L
    internal const val ACTION_UI_READY = "ai.projectq.hydris.action.UI_READY"

    // --- the app's process ---

    // captures gamepad input in the activity, and sends it to the engine
    private var appJoystick: KotlinJoystick? = null
    @Volatile
    private var bridge: Messenger? = null
    private var bridgeBound = false
    private val bridgeConnection = object : ServiceConnection {
        override fun onServiceConnected(name: ComponentName?, service: IBinder?) {
            bridge = service?.let { Messenger(it) }
        }

        override fun onServiceDisconnected(name: ComponentName?) {
            bridge = null
        }
    }

    // the application's context while one of its activities is in the
    // foreground, null otherwise
    private var foreground: Context? = null

    /**
     * The app's activity, while it is in the foreground: gamepad input is
     * taken from its window and sent to the engine. Call from onResume,
     * clear in onPause.
     */
    @Synchronized
    fun setActivity(activity: Activity?) {
        if (activity == null) {
            // Once the window is gone it no longer sees a held stick let go:
            // forget what is held, here and (by unbinding) in the engine.
            appJoystick?.reset()
            foreground?.let(::unbindBridge)
            foreground = null

            return
        }

        val context = activity.applicationContext
        foreground = context
        appJoystick(context).attach(activity)

        if (isRunning(context)) bindBridge(context)
    }

    private fun appJoystick(context: Context): KotlinJoystick =
        appJoystick ?: KotlinJoystick(context).also {
            it.onState = ::sendPadState
            appJoystick = it
        }

    private fun sendPadState(id: String, state: String) {
        val messenger = bridge ?: return
        val message = Message.obtain(null, JoystickBridgeService.MSG_STATE).apply {
            data = Bundle().apply {
                putString(JoystickBridgeService.KEY_ID, id)
                putString(JoystickBridgeService.KEY_STATE, state)
            }
        }

        try {
            messenger.send(message)
        } catch (e: RemoteException) {
            Log.w(TAG, "Gamepad state not sent", e)
        }
    }

    // Binding starts the engine's process, so it is done only while the
    // engine runs.
    private fun bindBridge(context: Context) {
        if (bridgeBound) return

        bridgeBound = context.bindService(
            Intent(context, JoystickBridgeService::class.java),
            bridgeConnection,
            Context.BIND_AUTO_CREATE,
        )
    }

    private fun unbindBridge(context: Context) {
        if (!bridgeBound) return

        context.unbindService(bridgeConnection)
        bridgeBound = false
        bridge = null
    }

    // --- the engine's process ---

    @Volatile
    private var engineContext: Context? = null
    @Volatile
    private var joystick: KotlinJoystick? = null
    @Volatile
    private var location: KotlinLocation? = null
    // the app's UI has come up, so that a permission dialog does not disturb it
    @Volatile
    private var uiReady = false
    private val requestCode = AtomicInteger(PERMISSION_REQUEST_BASE)
    private val pendingRequests = mutableMapOf<Int, CountDownLatch>()
    private val startedRequests = mutableMapOf<Int, CountDownLatch>()

    /** The app's UI is up: the engine may ask for permissions now. */
    internal fun onUiReady() {
        uiReady = true
        location?.onUiReady()
    }

    /** The engine's joystick, which takes the states the app sends. */
    fun engineJoystick(): KotlinJoystick? = joystick

    /**
     * Request a runtime permission if not already granted.
     * Blocks the calling thread until the user responds.
     * Returns true if permission is granted.
     * Must NOT be called from the main thread.
     */
    fun requestPermission(permission: String): Boolean = requestPermissions(listOf(permission))

    /**
     * Request runtime permissions in a single system dialog, shown by
     * [PermissionActivity]. That needs the app to be visible: otherwise it
     * returns false. Returns true if all are granted.
     * Must NOT be called from the main thread.
     */
    fun requestPermissions(permissions: List<String>): Boolean {
        val context = engineContext ?: run {
            Log.w(TAG, "No context to request permissions")
            return false
        }
        val needed = permissions.filter {
            ContextCompat.checkSelfPermission(context, it) != PackageManager.PERMISSION_GRANTED
        }
        if (needed.isEmpty()) return true

        val code = requestCode.getAndIncrement()
        val answered = CountDownLatch(1)
        val started = CountDownLatch(1)
        synchronized(pendingRequests) {
            pendingRequests[code] = answered
            startedRequests[code] = started
        }
        try {
            context.startActivity(Intent(context, PermissionActivity::class.java).apply {
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_NO_ANIMATION)
                putExtra(PermissionActivity.EXTRA_PERMISSIONS, needed.toTypedArray())
                putExtra(PermissionActivity.EXTRA_REQUEST_CODE, code)
            })
            if (!started.await(PERMISSION_ACTIVITY_START_S, TimeUnit.SECONDS)) {
                Log.w(TAG, "Cannot ask for $needed while the app is not visible")
                return false
            }
            answered.await(PERMISSION_ANSWER_S, TimeUnit.SECONDS)
        } catch (e: InterruptedException) {
            Thread.currentThread().interrupt()
            return false
        } finally {
            synchronized(pendingRequests) {
                pendingRequests.remove(code)
                startedRequests.remove(code)
            }
        }
        return permissions.all {
            ContextCompat.checkSelfPermission(context, it) == PackageManager.PERMISSION_GRANTED
        }
    }

    /** Called by [PermissionActivity] once it is up. */
    fun onPermissionActivityStarted(requestCode: Int) {
        synchronized(pendingRequests) {
            startedRequests[requestCode]?.countDown()
        }
    }

    /**
     * Called by [PermissionActivity] with the answer, to unblock the provider
     * waiting for it.
     */
    fun onPermissionsResult(requestCode: Int) {
        synchronized(pendingRequests) {
            pendingRequests[requestCode]?.countDown()
        }
    }

    /**
     * Register all peripheral providers with the Go engine.
     * Called internally by HydrisEngineService before starting the engine.
     */
    fun registerProviders(context: Context) {
        engineContext = context.applicationContext
        // os.Hostname() is "localhost" on Android; use the user-visible device name.
        val deviceName = try {
            android.provider.Settings.Global.getString(context.contentResolver, "device_name")
        } catch (_: Exception) { null }
        Hydris.setDeviceName(if (!deviceName.isNullOrBlank()) deviceName else Build.MODEL)

        Log.d(TAG, "Registering HAL platform")
        Hydris.setHalPlatform(
            KotlinBLE(context, ::requestPermission, ::requestPermissions),
            KotlinSerial(context),
            KotlinSensors(context),
            KotlinNsd(context),
        )
        // Cameras are listed at once, and asked for when something reads
        // one; then the service takes on their foreground type.
        val capturing: (String) -> Unit = { HydrisEngineService.refreshForeground() }
        Hydris.setHalCamera(KotlinCamera(context, ::requestPermission, capturing))
        // gamepad states come from the app's process (JoystickBridgeService)
        joystick = KotlinJoystick(context).also { Hydris.setHalJoystick(it) }
        location = KotlinLocation(
            context,
            ::requestPermissions,
            canAsk = { uiReady },
            onGranted = { HydrisEngineService.refreshForeground() },
        ).also { Hydris.setHalLocation(it) }
        Hydris.setHalTAK(KotlinTak(context))
        Hydris.setHalMulticast(KotlinMulticast(context))
        Log.d(TAG, "HAL platform registered")
    }

    /**
     * Starts the engine's service, or refreshes it if it runs. Pass [uiReady]
     * from the app, while visible, once its UI has come up.
     */
    @Synchronized
    fun startService(context: Context, uiReady: Boolean = false) {
        val intent = Intent(context, HydrisEngineService::class.java)
        if (uiReady) intent.action = ACTION_UI_READY
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            context.startForegroundService(intent)
        } else {
            context.startService(intent)
        }
        // the app may already be in the foreground, with no bridge yet
        foreground?.let(::bindBridge)
    }

    @Synchronized
    fun stopService(context: Context) {
        foreground?.let(::unbindBridge)
        val intent = Intent(context, HydrisEngineService::class.java)
        context.stopService(intent)
    }

    /**
     * Whether the engine's service runs. Asked of Android, not of the engine,
     * which is in another process: the app's process does not load it.
     */
    @Suppress("DEPRECATION") // still returns the caller's own services
    fun isRunning(context: Context): Boolean {
        val am = context.getSystemService(Context.ACTIVITY_SERVICE) as ActivityManager
        return am.getRunningServices(Int.MAX_VALUE).any {
            it.service.className == HydrisEngineService::class.java.name && it.started
        }
    }
}
