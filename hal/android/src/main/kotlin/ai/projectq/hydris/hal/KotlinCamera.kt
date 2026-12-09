package ai.projectq.hydris.hal

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.graphics.ImageFormat
import android.hardware.camera2.CameraCaptureSession
import android.hardware.camera2.CameraCharacteristics
import android.hardware.camera2.CameraDevice
import android.hardware.camera2.CameraManager
import android.hardware.camera2.CaptureRequest
import android.hardware.camera2.params.OutputConfiguration
import android.hardware.camera2.params.SessionConfiguration
import android.media.Image
import android.media.ImageReader
import android.os.Build
import android.os.Handler
import android.os.HandlerThread
import android.os.SystemClock
import android.util.Log
import android.util.Range
import android.util.Size
import org.json.JSONArray
import org.json.JSONObject
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executor
import java.util.concurrent.TimeUnit
import kotlin.math.abs
import kotlin.math.roundToInt
import kotlin.math.sqrt

/**
 * Kotlin implementation of hydris.PlatformCamera (gomobile interface): the
 * device's cameras through Camera2.
 *
 * Every camera an app may open is listed, and so is each physical camera of
 * a logical multi-camera that has no ID of its own (the ultrawide and tele
 * lenses behind a phone's main camera), as "<logical>:<physical>". Listing
 * needs no permission; open asks for it, when something actually reads the
 * camera, and then tells the engine service it uses a camera ([onCapturing]),
 * which Android wants before a foreground service may.
 *
 * Frames go to Go as I420 with their capture time on the wall clock.
 */
class KotlinCamera(
    context: Context,
    private val requestPermission: (String) -> Boolean,
    private val onCapturing: (String) -> Unit,
) : hydris.PlatformCamera {

    companion object {
        private const val TAG = "KotlinCamera"
        private const val DEFAULT_WIDTH = 1280
        private const val DEFAULT_HEIGHT = 720
        private const val MAX_FPS = 30
        private const val OPEN_TIMEOUT_S = 10L
    }

    private val manager = context.getSystemService(Context.CAMERA_SERVICE) as CameraManager
    private val thread = HandlerThread("hydris-camera").apply { start() }
    private val handler = Handler(thread.looper)
    private val executor = Executor { handler.post(it) }
    private val sessions = ConcurrentHashMap<Long, Session>()

    /** A camera that can be opened: a logical one, or a physical one of it. */
    private class Entry(
        val id: String,
        val logicalId: String,
        val physicalId: String?,
        val chars: CameraCharacteristics,
        val logicalChars: CameraCharacteristics,
    )

    private fun entries(): List<Entry> {
        val out = mutableListOf<Entry>()
        val ids = try {
            manager.cameraIdList.toList()
        } catch (e: Exception) {
            Log.w(TAG, "camera list", e)
            return out
        }
        val listed = ids.toMutableSet()
        for (id in ids) {
            val ch = try {
                manager.getCameraCharacteristics(id)
            } catch (e: Exception) {
                continue
            }
            out += Entry(id, id, null, ch, ch)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                for (pid in ch.physicalCameraIds) {
                    if (!listed.add(pid)) continue
                    val pch = try {
                        manager.getCameraCharacteristics(pid)
                    } catch (e: Exception) {
                        continue
                    }
                    out += Entry("$id:$pid", id, pid, pch, ch)
                }
            }
        }
        return out
    }

    private fun facing(ch: CameraCharacteristics): String = when (ch.get(CameraCharacteristics.LENS_FACING)) {
        CameraCharacteristics.LENS_FACING_BACK -> "back"
        CameraCharacteristics.LENS_FACING_FRONT -> "front"
        CameraCharacteristics.LENS_FACING_EXTERNAL -> "external"
        else -> ""
    }

    /** The 35 mm equivalent focal length of its widest lens, 0 when unknown. */
    private fun equivalentFocal(ch: CameraCharacteristics): Int {
        val f = ch.get(CameraCharacteristics.LENS_INFO_AVAILABLE_FOCAL_LENGTHS)?.minOrNull() ?: return 0
        val sensor = ch.get(CameraCharacteristics.SENSOR_INFO_PHYSICAL_SIZE) ?: return 0
        val diagonal = sqrt(sensor.width * sensor.width + sensor.height * sensor.height)
        if (diagonal <= 0f) return 0
        return (f * 43.27f / diagonal).roundToInt()
    }

    private fun name(e: Entry): String {
        val side = when (facing(e.chars)) {
            "back" -> "Back camera"
            "front" -> "Front camera"
            "external" -> "External camera"
            else -> "Camera"
        }
        val mm = equivalentFocal(e.chars)
        return if (mm > 0) "$side $mm mm" else "$side ${e.id}"
    }

    override fun listCameras(): String {
        val arr = JSONArray()
        for (e in entries()) {
            arr.put(JSONObject().apply {
                put("ID", e.id)
                put("Name", name(e))
                put("Facing", facing(e.chars))
                put("Path", e.id)
            })
        }
        return arr.toString()
    }

    private fun yuvSizes(e: Entry): List<Size> {
        val own = e.chars.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP)
            ?.getOutputSizes(ImageFormat.YUV_420_888)?.toList().orEmpty()
        if (own.isNotEmpty()) return own
        return e.logicalChars.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP)
            ?.getOutputSizes(ImageFormat.YUV_420_888)?.toList().orEmpty()
    }

    /** The supported size nearest w×h, preferring its aspect ratio. */
    private fun chooseSize(e: Entry, w: Int, h: Int): Size {
        val sizes = yuvSizes(e)
        if (sizes.isEmpty()) return Size(w, h)
        val aspect = w.toDouble() / h
        return sizes.minByOrNull { s ->
            val a = abs(s.width.toDouble() / s.height - aspect)
            a * 10_000 + abs(s.width * s.height - w * h).toDouble() / (w * h)
        } ?: sizes.first()
    }

    /** The frame rate range to ask for: the fastest up to MAX_FPS, fixed if it can be. */
    private fun fpsRange(ch: CameraCharacteristics): Range<Int>? {
        val ranges = ch.get(CameraCharacteristics.CONTROL_AE_AVAILABLE_TARGET_FPS_RANGES) ?: return null
        return ranges.filter { it.upper <= MAX_FPS }
            .maxWithOrNull(compareBy<Range<Int>> { it.upper }.thenBy { it.lower })
    }

    @SuppressLint("MissingPermission") // asked for in open
    override fun open(handle: Long, id: String, width: Long, height: Long) {
        if (!requestPermission(Manifest.permission.CAMERA)) {
            throw Exception("camera permission not granted (it is asked for while the app is open)")
        }
        onCapturing(Manifest.permission.CAMERA)
        val e = entries().firstOrNull { it.id == id } ?: throw Exception("no camera $id")
        val w = if (width > 0) width.toInt() else DEFAULT_WIDTH
        val h = if (height > 0) height.toInt() else DEFAULT_HEIGHT
        val size = chooseSize(e, w, h)
        val realtime = e.logicalChars.get(CameraCharacteristics.SENSOR_INFO_TIMESTAMP_SOURCE) ==
            CameraCharacteristics.SENSOR_INFO_TIMESTAMP_SOURCE_REALTIME
        val s = Session(handle, e, size, realtime)
        sessions[handle] = s
        try {
            s.start()
        } catch (ex: Exception) {
            sessions.remove(handle)
            s.close()
            throw ex
        }
        Log.i(TAG, "camera ${e.id} open at ${size.width}x${size.height}")
    }

    override fun close(handle: Long) {
        sessions.remove(handle)?.close()
    }

    private inner class Session(
        val handle: Long,
        val entry: Entry,
        val size: Size,
        val realtime: Boolean,
    ) {
        private val reader = ImageReader.newInstance(size.width, size.height, ImageFormat.YUV_420_888, 3)
        private var device: CameraDevice? = null
        private var session: CameraCaptureSession? = null
        private val buffer = ByteArray(size.width * size.height + 2 * ((size.width + 1) / 2) * ((size.height + 1) / 2))
        @Volatile private var closed = false
        private var failure: String? = null
        private val ready = CountDownLatch(1)

        private fun fail(message: String) {
            if (closed) return
            failure = message
            ready.countDown()
            hydris.Hydris.getHalHandler()?.onCameraError(handle, message)
        }

        @SuppressLint("MissingPermission")
        fun start() {
            reader.setOnImageAvailableListener({ r ->
                val img = try {
                    r.acquireLatestImage()
                } catch (_: Exception) {
                    null
                } ?: return@setOnImageAvailableListener
                try {
                    if (!closed) deliver(img)
                } finally {
                    img.close()
                }
            }, handler)
            manager.openCamera(entry.logicalId, object : CameraDevice.StateCallback() {
                override fun onOpened(d: CameraDevice) {
                    if (closed) {
                        d.close()
                        return
                    }
                    device = d
                    try {
                        configure(d)
                    } catch (ex: Exception) {
                        fail("configure: ${ex.message}")
                    }
                }

                override fun onDisconnected(d: CameraDevice) {
                    fail("disconnected")
                    d.close()
                }

                override fun onError(d: CameraDevice, error: Int) {
                    fail("error $error")
                    d.close()
                }
            }, handler)
            if (!ready.await(OPEN_TIMEOUT_S, TimeUnit.SECONDS)) throw Exception("camera ${entry.id} did not open")
            failure?.let { throw Exception(it) }
        }

        private fun configure(d: CameraDevice) {
            val cb = object : CameraCaptureSession.StateCallback() {
                override fun onConfigured(s: CameraCaptureSession) {
                    if (closed) {
                        s.close()
                        return
                    }
                    session = s
                    try {
                        val req = d.createCaptureRequest(CameraDevice.TEMPLATE_RECORD).apply {
                            addTarget(reader.surface)
                            fpsRange(entry.logicalChars)?.let { set(CaptureRequest.CONTROL_AE_TARGET_FPS_RANGE, it) }
                        }
                        s.setRepeatingRequest(req.build(), null, handler)
                        ready.countDown()
                    } catch (ex: Exception) {
                        fail("start: ${ex.message}")
                    }
                }

                override fun onConfigureFailed(s: CameraCaptureSession) {
                    fail("this camera cannot stream ${size.width}x${size.height}")
                }
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                val out = OutputConfiguration(reader.surface)
                entry.physicalId?.let { out.setPhysicalCameraId(it) }
                d.createCaptureSession(SessionConfiguration(SessionConfiguration.SESSION_REGULAR, listOf(out), executor, cb))
            } else {
                @Suppress("DEPRECATION")
                d.createCaptureSession(listOf(reader.surface), cb, handler)
            }
        }

        /** Packs the image as I420 and hands it to Go. */
        private fun deliver(img: Image) {
            val w = img.width
            val h = img.height
            val cw = (w + 1) / 2
            val ch = (h + 1) / 2
            if (buffer.size < w * h + 2 * cw * ch) return
            val planes = img.planes
            copyPlane(planes[0], w, h, buffer, 0)
            copyPlane(planes[1], cw, ch, buffer, w * h)
            copyPlane(planes[2], cw, ch, buffer, w * h + cw * ch)
            // the sensor's clock to the wall clock
            val captured = if (realtime) {
                System.currentTimeMillis() * 1_000_000L - (SystemClock.elapsedRealtimeNanos() - img.timestamp)
            } else {
                System.currentTimeMillis() * 1_000_000L
            }
            hydris.Hydris.getHalHandler()?.onCameraFrame(handle, w.toLong(), h.toLong(), captured, buffer)
        }

        private fun copyPlane(p: Image.Plane, w: Int, h: Int, out: ByteArray, at: Int) {
            val buf = p.buffer
            val row = p.rowStride
            val px = p.pixelStride
            var o = at
            if (px == 1) {
                for (y in 0 until h) {
                    buf.position(y * row)
                    buf.get(out, o, w)
                    o += w
                }
                return
            }
            // interleaved chroma (NV12, NV21): each row read at once, then
            // picked from an array; ByteBuffer.get per sample is ten times slower
            val span = (w - 1) * px + 1
            if (rowBuf.size < span) rowBuf = ByteArray(span)
            val tmp = rowBuf
            for (y in 0 until h) {
                buf.position(y * row)
                buf.get(tmp, 0, span)
                var i = 0
                for (x in 0 until w) {
                    out[o++] = tmp[i]
                    i += px
                }
            }
        }

        private var rowBuf = ByteArray(0)

        fun close() {
            closed = true
            ready.countDown()
            try {
                session?.close()
            } catch (_: Exception) {
            }
            try {
                device?.close()
            } catch (_: Exception) {
            }
            reader.close()
        }
    }
}
