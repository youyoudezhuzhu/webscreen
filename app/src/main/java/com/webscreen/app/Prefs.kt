package com.webscreen.app

import android.content.Context

/**
 * Persistent user settings.
 *
 * The port is validated on read *and* write: it ends up on a root shell command
 * line and in the URL the operator copies, so an out-of-range value must never
 * reach either place.
 */
class Prefs(context: Context) {

    private val sp = context.applicationContext
        .getSharedPreferences("webscreen", Context.MODE_PRIVATE)

    var port: Int
        get() {
            val stored = sp.getInt("port", DEFAULT_PORT)
            return if (isValidPort(stored)) stored else DEFAULT_PORT
        }
        set(value) = sp.edit().putInt("port", value.coerceIn(MIN_PORT, MAX_PORT)).apply()

    /** Empty string = authentication disabled (the service then passes -no-auth). */
    var pin: String
        get() = (sp.getString("pin", "") ?: "").trim()
        set(value) = sp.edit().putString("pin", value.trim()).apply()

    var autoStart: Boolean
        get() = sp.getBoolean("auto_start", false)
        set(value) = sp.edit().putBoolean("auto_start", value).apply()

    companion object {
        const val DEFAULT_PORT = 8079
        const val MIN_PORT = 1024
        const val MAX_PORT = 65535

        fun isValidPort(port: Int): Boolean = port in MIN_PORT..MAX_PORT

        fun isValidPin(pin: String): Boolean =
            pin.length == 6 && pin.all { it in '0'..'9' }
    }
}
