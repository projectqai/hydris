package ai.projectq.hydris

import android.content.ClipData
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.util.Log
import androidx.core.content.FileProvider
import java.io.File

/**
 * Reaches ATAK on this device (gomobile hydris.PlatformTAK).
 *
 * Files are handed to ATAK's ImportFileActivity the way a user's "share"
 * would: an ACTION_SEND with a content:// stream from our FileProvider. ATAK
 * refuses file:// URIs, and hydris may not write into ATAK's folders.
 * ATAK keys an import by file name: importing the same name again asks the
 * user whether to overwrite it, a new name adds to what was imported before.
 */
class KotlinTak(private val context: Context) : hydris.PlatformTAK {
    companion object {
        private const val TAG = "HydrisTak"

        // ATAK flavors, preferred first. Also listed under <queries> in the
        // manifest, without which Android 11+ hides them from us.
        private val PACKAGES = listOf("com.atakmap.app.civ", "com.atakmap.app")
        private const val IMPORT_ACTIVITY = "com.atakmap.android.maps.ImportFileActivity"
        private const val SHARE_DIR = "tak"
    }

    override fun installedApp(): String = PACKAGES.firstOrNull(::installed) ?: ""

    private fun installed(pkg: String): Boolean = try {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            context.packageManager.getPackageInfo(pkg, PackageManager.PackageInfoFlags.of(0))
        } else {
            @Suppress("DEPRECATION")
            context.packageManager.getPackageInfo(pkg, 0)
        }
        true
    } catch (_: PackageManager.NameNotFoundException) {
        false
    }

    override fun importFile(filename: String, data: ByteArray) {
        val pkg = installedApp()
        if (pkg.isEmpty()) throw Exception("ATAK is not installed")

        // the name is what ATAK keys the import by, so keep only its last part
        val name = File(filename).name
        if (name.isEmpty()) throw Exception("no file name")

        val dir = File(context.cacheDir, SHARE_DIR).apply { mkdirs() }
        val file = File(dir, name)
        file.writeBytes(data)

        val uri = FileProvider.getUriForFile(context, HydrisFileProvider.authority(context), file)
        val intent = Intent(Intent.ACTION_SEND).apply {
            component = ComponentName(pkg, IMPORT_ACTIVITY)
            type = "application/octet-stream"
            putExtra(Intent.EXTRA_STREAM, uri)
            // the read grant travels with the clip data
            clipData = ClipData.newRawUri(name, uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        Log.d(TAG, "Handing $name to $pkg")
        context.startActivity(intent)
    }
}

/** Our FileProvider, a subclass so it cannot clash with the app's own. */
class HydrisFileProvider : FileProvider() {
    companion object {
        fun authority(context: Context) = "${context.packageName}.hydris.files"
    }
}
