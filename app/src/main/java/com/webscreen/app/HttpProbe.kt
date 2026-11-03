package com.webscreen.app

import android.util.Log
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedReader
import java.io.IOException
import java.io.InputStreamReader
import java.io.OutputStreamWriter
import java.net.HttpURLConnection
import java.net.URL

/**
 * Tiny HTTP client for the *local* webscreen server.
 *
 * The service uses it as the second half of the state machine:
 *
 *  - `GET /healthz` (always unauthenticated) tells us STARTING / RUNNING /
 *    DEGRADED / ERROR and which build is actually running.
 *  - `GET /api/status` (behind the PIN when auth is enabled) provides the
 *    viewer/device counters shown on the home screen. When a PIN is configured
 *    the probe unlocks once and reuses the returned JWT.
 *
 * It only ever talks to 127.0.0.1: the app has no business reaching the LAN
 * server over the network stack of the phone.
 */
object HttpProbe {

    private const val TAG = "webscreen-probe"
    private const val MAX_BODY_CHARS = 256 * 1024
    private const val UNLOCK_RETRY_MS = 30_000L

    @Volatile
    private var token: String? = null

    @Volatile
    private var lastUnlockFailureAt: Long = 0L

    data class Health(
        val httpCode: Int,
        val status: String,
        val state: String,
        val version: String?,
        val uptimeSeconds: Double
    ) {
        /** HTTP 200 with a state that means "the server is actually serving". */
        val healthy: Boolean
            get() = httpCode == 200 && (state == "RUNNING" || state == "DEGRADED")

        /** Any well-formed /healthz answer (200 or 503): the process is ours. */
        val reachable: Boolean
            get() = httpCode == 200 || httpCode == 503
    }

    data class Status(
        val sessions: Int,
        val onlineDevices: Int,
        val totalDevices: Int,
        val authEnabled: Boolean,
        val state: String?,
        val warnings: List<String>
    )

    /** Forget a cached JWT (called whenever the local server restarts). */
    fun resetAuth() {
        token = null
        lastUnlockFailureAt = 0L
    }

    fun health(port: Int, timeoutMs: Int = 900): Health? {
        val response = request("http://127.0.0.1:$port/healthz", timeoutMs) ?: return null
        val json = try {
            JSONObject(response.body)
        } catch (t: Throwable) {
            return null
        }
        val state = json.optString("state")
        if (state.isEmpty()) return null
        return Health(
            httpCode = response.code,
            status = json.optString("status"),
            state = state,
            version = json.optString("version").ifEmpty { null },
            uptimeSeconds = json.optDouble("uptime_seconds", 0.0)
        )
    }

    fun status(port: Int, pin: String, timeoutMs: Int = 1500): Status? {
        var response = request("http://127.0.0.1:$port/api/status", timeoutMs, token)
        if (response?.code == 401 && Prefs.isValidPin(pin)) {
            val now = System.currentTimeMillis()
            if (now - lastUnlockFailureAt > UNLOCK_RETRY_MS) {
                val fresh = unlock(port, pin, timeoutMs)
                if (fresh != null) {
                    token = fresh
                    response = request("http://127.0.0.1:$port/api/status", timeoutMs, token)
                } else {
                    lastUnlockFailureAt = now
                }
            }
        }
        val result = response ?: return null
        if (result.code != 200) return null
        val json = try {
            JSONObject(result.body)
        } catch (t: Throwable) {
            return null
        }
        val sessions = json.optJSONObject("sessions")?.optInt("active", -1) ?: -1
        val devices = json.optJSONObject("devices")
        return Status(
            sessions = sessions,
            onlineDevices = devices?.optInt("online", -1) ?: -1,
            totalDevices = devices?.optInt("total", -1) ?: -1,
            authEnabled = json.optBoolean("auth_enabled", false),
            state = json.optString("state").ifEmpty { null },
            warnings = toStringList(json.optJSONArray("warnings"))
        )
    }

    private fun unlock(port: Int, pin: String, timeoutMs: Int): String? {
        val body = JSONObject().put("pin", pin).toString()
        val response = request(
            "http://127.0.0.1:$port/api/unlock",
            timeoutMs,
            bearer = null,
            method = "POST",
            body = body
        ) ?: return null
        if (response.code != 200) return null
        val json = try {
            JSONObject(response.body)
        } catch (t: Throwable) {
            return null
        }
        if (json.optString("result") != "success") return null
        return json.optString("token").ifEmpty { null }
    }

    private fun toStringList(array: JSONArray?): List<String> {
        if (array == null) return emptyList()
        val out = ArrayList<String>(array.length())
        for (i in 0 until array.length()) {
            val value = array.optString(i)
            if (value.isNotEmpty()) out.add(value)
        }
        return out
    }

    private data class Response(val code: Int, val body: String)

    private fun request(
        url: String,
        timeoutMs: Int,
        bearer: String? = null,
        method: String = "GET",
        body: String? = null
    ): Response? {
        var connection: HttpURLConnection? = null
        return try {
            val conn = (URL(url).openConnection() as HttpURLConnection).apply {
                requestMethod = method
                connectTimeout = timeoutMs
                readTimeout = timeoutMs
                useCaches = false
                setRequestProperty("Accept", "application/json")
                setRequestProperty("Connection", "close")
                if (bearer != null) setRequestProperty("Authorization", "Bearer $bearer")
                if (body != null) {
                    doOutput = true
                    setRequestProperty("Content-Type", "application/json")
                }
            }
            connection = conn
            if (body != null) {
                OutputStreamWriter(conn.outputStream, Charsets.UTF_8).use { it.write(body) }
            }
            val code = conn.responseCode
            val stream = if (code >= 400) conn.errorStream else conn.inputStream
            val text = if (stream == null) {
                ""
            } else {
                BufferedReader(InputStreamReader(stream, Charsets.UTF_8)).use { reader ->
                    val builder = StringBuilder()
                    val buffer = CharArray(2048)
                    while (true) {
                        val read = reader.read(buffer)
                        if (read < 0) break
                        builder.append(buffer, 0, read)
                        if (builder.length > MAX_BODY_CHARS) break
                    }
                    builder.toString()
                }
            }
            Response(code, text)
        } catch (t: Throwable) {
            // Connection refused / timeout is the normal "not running" answer.
            if (t !is IOException) Log.d(TAG, "probe failed: ${t.javaClass.simpleName}: ${t.message}")
            null
        } finally {
            connection?.disconnect()
        }
    }
}
