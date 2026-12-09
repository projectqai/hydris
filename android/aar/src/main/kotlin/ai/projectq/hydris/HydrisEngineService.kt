package ai.projectq.hydris

import android.app.ActivityManager
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import android.os.Process
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import hydris.Hydris
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

class HydrisEngineService : Service() {
    companion object {
        private const val TAG = "HydrisEngineService"
        private const val CHANNEL_ID = "hydris_engine_channel"
        private const val NOTIFICATION_ID = 1001
        private const val WAKE_LOCK_TAG = "hydris:engine"
        private const val ACTION_REPOST = "ai.projectq.hydris.REPOST_NOTIFICATION"

        // One for the process, not per service instance: a stop queued by an
        // instance being destroyed must run before the next instance's start.
        private val executor = Executors.newSingleThreadExecutor()

        @Volatile
        private var instance: HydrisEngineService? = null

        /**
         * Starts the service in the foreground again with the types its
         * permissions allow now: a camera may only be used by a foreground
         * service of that type, and the type only once the permission is
         * granted. Android accepts a new type only while the app is visible.
         * Waits until done, unless called on the main thread.
         */
        fun refreshForeground() {
            val service = instance ?: return
            val apply = {
                try {
                    service.startInForeground()
                } catch (e: RuntimeException) {
                    Log.w(TAG, "Foreground types not updated", e)
                }
            }
            if (Looper.myLooper() == Looper.getMainLooper()) {
                apply()
                return
            }
            val done = CountDownLatch(1)
            Handler(Looper.getMainLooper()).post {
                try {
                    apply()
                } finally {
                    done.countDown()
                }
            }
            done.await(5, TimeUnit.SECONDS)
        }
    }

    private lateinit var wakeLock: PowerManager.WakeLock

    override fun onCreate() {
        super.onCreate()
        instance = this
        createNotificationChannel()
        // A foreground service does not keep the CPU awake: without this the
        // engine stops making progress once the screen is off.
        wakeLock = getSystemService(PowerManager::class.java)
            .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, WAKE_LOCK_TAG)
            .apply { setReferenceCounted(false) }
    }

    private fun granted(permission: String) =
        ContextCompat.checkSelfPermission(this, permission) == PackageManager.PERMISSION_GRANTED

    /**
     * The service's foreground types: connected devices; camera once its
     * permission is granted, so that capture goes on while the app is in the
     * background (capturing itself starts only when something reads a
     * camera); and location, which goes on in the background only for a
     * foreground service of that type. Android refuses the location type
     * while the app is not visible, as after a restart: the service then runs
     * without it until the app opens.
     */
    private fun startInForeground() {
        val notification = createNotification()
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) {
            startForeground(NOTIFICATION_ID, notification)
            return
        }
        var base = ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R && granted(Manifest.permission.CAMERA)) {
            base = base or ServiceInfo.FOREGROUND_SERVICE_TYPE_CAMERA
        }
        val located = granted(Manifest.permission.ACCESS_COARSE_LOCATION) ||
            granted(Manifest.permission.ACCESS_FINE_LOCATION)
        if (!located) {
            startForeground(NOTIFICATION_ID, notification, base)
            return
        }
        try {
            startForeground(NOTIFICATION_ID, notification, base or ServiceInfo.FOREGROUND_SERVICE_TYPE_LOCATION)
        } catch (e: SecurityException) {
            Log.w(TAG, "Foreground without location", e)
            startForeground(NOTIFICATION_ID, notification, base)
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_REPOST) {
            // The notification was swiped away. The service is still in the
            // foreground; posting it again under its ID attaches it again.
            getSystemService(NotificationManager::class.java)
                .notify(NOTIFICATION_ID, createNotification())
            return START_STICKY
        }

        Log.d(TAG, "Starting")

        try {
            startInForeground()
        } catch (e: IllegalStateException) {
            // Android 12+ may refuse this when it restarts the service from
            // the background. The engine starts again with the app.
            Log.e(TAG, "Not allowed into the foreground", e)
            stopSelf()
            return START_NOT_STICKY
        }

        // checked on the executor: the app may start the service again while
        // the engine is still coming up
        val uiReady = intent?.action == HydrisManager.ACTION_UI_READY
        executor.execute {
            // taken and released on the executor, so that a failed start does
            // not release it under a start queued after it
            wakeLock.acquire()
            if (Hydris.isEngineRunning()) {
                Log.d(TAG, "Engine already running")
            } else {
                try {
                    HydrisManager.registerProviders(this)
                    Hydris.startEngine()
                    Log.d(TAG, "Engine started")
                } catch (e: Exception) {
                    Log.e(TAG, "Failed to start engine", e)
                    wakeLock.release()
                    // a later start request keeps the service
                    stopSelf(startId)
                    return@execute
                }
            }
            if (uiReady) HydrisManager.onUiReady()
        }

        return START_STICKY
    }

    override fun onDestroy() {
        Log.d(TAG, "Stopping")
        instance = null
        executor.execute {
            try {
                Hydris.stopEngine()
            } catch (e: Exception) {
                Log.e(TAG, "Failed to stop engine", e)
            } finally {
                if (wakeLock.isHeld) wakeLock.release()
            }
        }
        super.onDestroy()
    }

    /**
     * The app was swiped away: its process goes, the engine stays, in the
     * foreground with its notification. The world is flushed now in case
     * Android ends this process later.
     */
    override fun onTaskRemoved(rootIntent: Intent?) {
        Log.d(TAG, "Task removed, the engine runs on")
        try {
            val result = Hydris.flushWorldState()
            if (result.isNotEmpty()) {
                Log.e(TAG, "Flush failed: $result")
            }
        } catch (e: Exception) {
            Log.e(TAG, "Failed to flush world state", e)
        }
        endAppProcess()
        super.onTaskRemoved(rootIntent)
    }

    /**
     * Android keeps all of the package's processes while one of them runs a
     * foreground service, as this one does, and the next launch would reuse
     * the app's with the state of the removed task. A process back in the
     * foreground belongs to an app opened anew, and stays.
     */
    private fun endAppProcess() {
        getSystemService(ActivityManager::class.java).runningAppProcesses
            ?.filter {
                it.processName == packageName &&
                    it.importance > ActivityManager.RunningAppProcessInfo.IMPORTANCE_FOREGROUND
            }
            ?.forEach {
                Log.d(TAG, "Ending the app's process ${it.pid}")
                Process.killProcess(it.pid)
            }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    private fun createNotificationChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val channel = NotificationChannel(CHANNEL_ID, "Hydris Engine", NotificationManager.IMPORTANCE_LOW)
            channel.setShowBadge(false)
            getSystemService(NotificationManager::class.java).createNotificationChannel(channel)
        }
    }

    private fun createNotification(): Notification {
        val icon = applicationInfo.icon.takeIf { it != 0 } ?: android.R.drawable.ic_dialog_info
        // tapping it opens the app again
        val open = packageManager.getLaunchIntentForPackage(packageName)?.let {
            PendingIntent.getActivity(this, 0, it, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        }
        // Android 14+ lets the user swipe away even an ongoing foreground
        // service notification. The service runs on; this posts it again.
        val repost = PendingIntent.getService(
            this, 0,
            Intent(this, HydrisEngineService::class.java).setAction(ACTION_REPOST),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle("Hydris Active")
            .setContentText("Running in the background")
            .setContentIntent(open)
            .setDeleteIntent(repost)
            .setSmallIcon(icon)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .setOngoing(true)
            .build()
    }
}
