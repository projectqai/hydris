package ai.projectq.hydris

import android.app.Service
import android.content.Intent
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.Message
import android.os.Messenger

/**
 * Takes gamepad states into the engine's process (":engine"). Android gives
 * gamepad input only to the focused window, which is the app's activity in
 * the app's process: that binds here and sends each state as it changes
 * ([HydrisManager.setActivity]). When the app's process goes, so do its pads'
 * states, as a pad does nothing while the app is in the background.
 */
class JoystickBridgeService : Service() {
    companion object {
        const val MSG_STATE = 1
        const val KEY_ID = "id"
        const val KEY_STATE = "state"
    }

    private val messenger = Messenger(object : Handler(Looper.getMainLooper()) {
        override fun handleMessage(msg: Message) {
            if (msg.what != MSG_STATE) return super.handleMessage(msg)
            val id = msg.data.getString(KEY_ID) ?: return
            val state = msg.data.getString(KEY_STATE) ?: return
            HydrisManager.engineJoystick()?.setRemoteState(id, state)
        }
    })

    override fun onBind(intent: Intent?): IBinder = messenger.binder

    override fun onUnbind(intent: Intent?): Boolean {
        HydrisManager.engineJoystick()?.clearRemoteStates()
        return false
    }
}
