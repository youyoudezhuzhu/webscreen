package com.webscreen.app

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log

/**
 * Starts the server after boot when "开机自动启动" is enabled.
 *
 * Only ACTION_BOOT_COMPLETED is handled. LOCKED_BOOT_COMPLETED is intentionally
 * not subscribed: it is only delivered to directBootAware components and the
 * settings live in credential-encrypted storage, so it would be read before the
 * user unlocks the device and always see the defaults.
 *
 * The receiver always goes through startForegroundService(); WebScreenService
 * calls startForeground() as its first action, so the Android 15/16
 * "did not then call Service.startForeground()" RemoteServiceException that
 * used to make boot-start unusable cannot happen.
 */
class BootReceiver : BroadcastReceiver() {

    override fun onReceive(context: Context, intent: Intent?) {
        if (intent?.action != Intent.ACTION_BOOT_COMPLETED) return

        val prefs = try {
            Prefs(context)
        } catch (t: Throwable) {
            Log.w(TAG, "cannot read prefs on boot: ${t.message}")
            return
        }
        if (!prefs.autoStart) {
            Log.i(TAG, "auto start disabled, nothing to do")
            return
        }
        try {
            WebScreenService.start(context)
            Log.i(TAG, "boot: requested webscreen foreground service start")
            ServerState.append("[app] 开机自启：已请求启动 webscreen 服务")
        } catch (t: Throwable) {
            // ForegroundServiceStartNotAllowedException / SecurityException:
            // some ROMs restrict background starts. Nothing else we can do from
            // a receiver; the failure is visible in logcat and the app UI.
            Log.e(TAG, "could not start service on boot: ${t.javaClass.simpleName}: ${t.message}", t)
        }
    }

    companion object {
        private const val TAG = "webscreen-boot"
    }
}
