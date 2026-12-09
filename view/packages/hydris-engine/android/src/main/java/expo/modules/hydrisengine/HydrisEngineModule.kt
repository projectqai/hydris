package expo.modules.hydrisengine

import android.Manifest
import android.app.Activity
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.content.ContextCompat
import ai.projectq.hydris.HydrisManager
import expo.modules.kotlin.exception.CodedException
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.withLock

class HydrisEngineModule : Module() {

  companion object {
    // HydrisManager uses request codes from 9000 for HAL runtime requests, so this one stays below.
    private const val PERMISSIONS_REQUEST_CODE = 8999

    private val permissionLock = ReentrantLock()
    @Volatile private var permissionLatch: CountDownLatch? = null

    /**
     * Called from MainActivity.onRequestPermissionsResult to unblock
     * [requestRequiredPermissions]. Other request codes are ignored.
     */
    fun onPermissionsResult(requestCode: Int) {
      if (requestCode == PERMISSIONS_REQUEST_CODE) {
        permissionLatch?.countDown()
      }
    }
  }

  // the UI has come up: returning to the app need not wait for it again
  @Volatile private var uiUp = false

  override fun definition() = ModuleDefinition {
    Name("HydrisEngine")

    OnActivityEntersForeground {
      appContext.currentActivity?.let { HydrisManager.setActivity(it) }
      // Permissions may have changed in the system settings meanwhile.
      if (uiUp) {
        appContext.reactContext?.let { HydrisManager.startService(it, uiReady = true) }
      }
    }

    OnActivityEntersBackground {
      HydrisManager.setActivity(null)
    }

    AsyncFunction("requestRequiredPermissions") {
      val activity = appContext.currentActivity
        ?: throw CodedException("No activity available")

      requestViaActivity(activity, requiredPermissions())
    }

    AsyncFunction("startEngineService") {
      val context = appContext.reactContext
        ?: throw CodedException("React context not available")
      HydrisManager.startService(context)
      "started"
    }

    // Permission dialogs pause the activity: call once the UI is up.
    AsyncFunction("uiReady") {
      val context = appContext.reactContext
        ?: throw CodedException("React context not available")
      val activity = appContext.currentActivity ?: return@AsyncFunction false

      val granted =
        Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU ||
          requestViaActivity(activity, listOf(Manifest.permission.POST_NOTIFICATIONS))
      uiUp = true
      // Posts the notification if just permitted, and lets the engine ask for
      // what it needs, one dialog after the other.
      HydrisManager.startService(context, uiReady = true)
      granted
    }

    AsyncFunction("stopEngine") {
      val context = appContext.reactContext
        ?: throw CodedException("React context not available")
      HydrisManager.stopService(context)
      "stopped"
    }

    AsyncFunction("isRunning") {
      val context = appContext.reactContext
        ?: throw CodedException("React context not available")
      HydrisManager.isRunning(context)
    }
  }

  /**
   * Asks for whichever of [permissions] are missing, in one system dialog.
   * Returns whether all of them are granted afterwards.
   */
  private fun requestViaActivity(activity: Activity, permissions: List<String>): Boolean {
    fun granted(permission: String) =
      ContextCompat.checkSelfPermission(activity, permission) == PackageManager.PERMISSION_GRANTED

    return permissionLock.withLock {
      val needed = permissions.filterNot(::granted)
      if (needed.isEmpty()) return@withLock true

      val latch = CountDownLatch(1)
      permissionLatch = latch
      activity.runOnUiThread {
        activity.requestPermissions(needed.toTypedArray(), PERMISSIONS_REQUEST_CODE)
      }
      latch.await(60, TimeUnit.SECONDS)
      permissionLatch = null
      permissions.all(::granted)
    }
  }

  private fun requiredPermissions(): List<String> = buildList {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
      add(Manifest.permission.BLUETOOTH_SCAN)
      add(Manifest.permission.BLUETOOTH_CONNECT)
    } else {
      add(Manifest.permission.ACCESS_FINE_LOCATION)
    }
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
      add(Manifest.permission.POST_NOTIFICATIONS)
    }
  }
}
