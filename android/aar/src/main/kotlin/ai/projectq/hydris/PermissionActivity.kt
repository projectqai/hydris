package ai.projectq.hydris

import android.app.Activity
import android.os.Bundle

/**
 * Asks for runtime permissions on behalf of the engine, which runs in a
 * process of its own (":engine") without the app's activity: transparent, it
 * shows nothing but Android's dialog, then reports to [HydrisManager] and goes.
 * Android lets it start only while the app is visible.
 */
class PermissionActivity : Activity() {
    companion object {
        const val EXTRA_PERMISSIONS = "permissions"
        const val EXTRA_REQUEST_CODE = "requestCode"
    }

    private var code = -1

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        code = intent.getIntExtra(EXTRA_REQUEST_CODE, -1)
        val permissions = intent.getStringArrayExtra(EXTRA_PERMISSIONS)
        HydrisManager.onPermissionActivityStarted(code)
        if (permissions.isNullOrEmpty()) {
            finish()
            return
        }

        // Recreated (say, rotated) with the dialog still up: Android delivers
        // its answer to this instance, so wait for it instead of asking again.
        if (savedInstanceState == null) requestPermissions(permissions, code)
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        HydrisManager.onPermissionsResult(requestCode)
        finish()
    }

    override fun onDestroy() {
        // dismissed without an answer: whoever waits stops waiting
        if (isFinishing) HydrisManager.onPermissionsResult(code)
        super.onDestroy()
    }
}
