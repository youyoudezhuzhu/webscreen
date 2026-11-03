package com.webscreen.app

import android.os.Build
import android.util.Log
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.concurrent.CopyOnWriteArrayList

/**
 * Real lifecycle state of the webscreen server.
 *
 * The state is owned by [WebScreenService] and is derived from exactly two
 * sources of truth:
 *
 *  1. the exit code of the Go process we started (Process.waitFor), and
 *  2. the HTTP response of `http://127.0.0.1:<port>/healthz` inside that
 *     process (HTTP 200/503 + the JSON `state`/`status` fields).
 *
 * The UI must only display this value. It must never scan /proc, run
 * `su -c pgrep`, or otherwise guess whether the server is alive: on modern
 * Android those guesses are wrong (root processes are hidden by hidepid) and
 * the three historical "is it running?" criteria contradicted each other.
 */
enum class ServiceState {
    STOPPED,
    STARTING,
    RUNNING,
    DEGRADED,
    RECOVERING,
    STOPPING,
    ERROR;

    /** The server process is expected to be serving traffic (maybe degraded). */
    val isUp: Boolean
        get() = this == RUNNING || this == DEGRADED

    /** A transition is in progress: the UI shows a spinner/disabled buttons. */
    val isTransitioning: Boolean
        get() = this == STARTING || this == RECOVERING || this == STOPPING
}

/**
 * Shared in-process state of the webscreen server.
 *
 * Both the service (writer) and the activities (read-only observers) live in
 * the same process, so a small thread-safe singleton is enough: no Room, no
 * DataStore, no broadcast plumbing.
 */
object ServerState {

    const val MAX_LOG_LINES = 1000
    const val MAX_AUTO_RESTARTS = 3

    private const val TAG = "WebScreen"

    /** Called on an arbitrary worker thread whenever state/detail changes. */
    fun interface Listener {
        fun onStateChanged(state: ServiceState, detail: String?)
    }

    @Volatile
    var state: ServiceState = ServiceState.STOPPED
        private set

    /** Human readable reason for the current state (shown in the UI). */
    @Volatile
    var detail: String? = null
        private set

    @Volatile
    var stateSince: Long = System.currentTimeMillis()
        private set

    /** Last error message, kept until the next successful start. */
    @Volatile
    var lastError: String? = null

    /** Exit code of the last Go process (null when it never exited). */
    @Volatile
    var exitCode: Int? = null

    /** Port the *running* server listens on (0 when stopped). */
    @Volatile
    var activePort: Int = 0

    /** Version reported by /healthz (single source of truth for "which build"). */
    @Volatile
    var version: String? = null

    /** Raw `state` field from /healthz, e.g. RUNNING / DEGRADED / ERROR. */
    @Volatile
    var healthState: String? = null

    /** `status` field from /healthz: ok / degraded / error. */
    @Volatile
    var healthStatus: String? = null

    /** Uptime reported by /healthz. */
    @Volatile
    var uptimeSeconds: Double = 0.0

    /** Active WebRTC viewers from /api/status; -1 = unknown. */
    @Volatile
    var sessionCount: Int = -1

    /** Online / total devices from /api/status; -1 = unknown. */
    @Volatile
    var onlineDevices: Int = -1

    @Volatile
    var totalDevices: Int = -1

    /** Whether the Go server currently has PIN auth enabled; null = unknown. */
    @Volatile
    var authEnabled: Boolean? = null

    /** Warnings reported by /api/status (e.g. no-auth exposure). */
    @Volatile
    var warnings: List<String> = emptyList()

    /** How many automatic restarts happened for the current crash sequence. */
    @Volatile
    var autoRestartCount: Int = 0

    /** Foreground service type actually accepted by the system, if any. */
    @Volatile
    var foregroundType: String? = null

    /** Elapsed time of the last successful /healthz probe. */
    @Volatile
    var lastHealthAt: Long = 0L

    private val logLines = ArrayDeque<String>()
    private val logLock = Any()

    @Volatile
    private var logGeneration: Int = 0

    private val listeners = CopyOnWriteArrayList<Listener>()

    // ------------------------------------------------------------------ state

    fun setState(next: ServiceState, nextDetail: String? = null) {
        val changed = state != next || detail != nextDetail
        if (!changed) return
        if (state != next) {
            stateSince = System.currentTimeMillis()
            if (next == ServiceState.ERROR) {
                lastError = nextDetail ?: lastError
            }
        }
        state = next
        detail = nextDetail
        notifyListeners()
    }

    fun updateDetail(nextDetail: String?) {
        if (detail == nextDetail) return
        detail = nextDetail
        notifyListeners()
    }

    /** Update the "meta" line (version/uptime) without a state transition. */
    fun updateHealth(
        healthState: String?,
        healthStatus: String?,
        version: String?,
        uptimeSeconds: Double,
        healthy: Boolean
    ) {
        this.healthState = healthState
        this.healthStatus = healthStatus
        if (version != null) this.version = version
        this.uptimeSeconds = uptimeSeconds
        this.lastHealthAt = System.currentTimeMillis()
        if (!healthy && this.state == ServiceState.RUNNING) {
            setState(ServiceState.DEGRADED, "服务自检报告 $healthState")
        }
    }

    fun recordAutoRestart(count: Int) {
        autoRestartCount = count
    }

    fun setSessions(sessions: Int, online: Int, total: Int, authEnabled: Boolean?, warnings: List<String>) {
        sessionCount = sessions
        onlineDevices = online
        totalDevices = total
        this.authEnabled = authEnabled
        this.warnings = warnings
    }

    fun addListener(listener: Listener) {
        listeners.addIfAbsent(listener)
    }

    fun removeListener(listener: Listener) {
        listeners.remove(listener)
    }

    private fun notifyListeners() {
        for (listener in listeners) {
            try {
                listener.onStateChanged(state, detail)
            } catch (t: Throwable) {
                Log.w(TAG, "state listener failed: ${t.message}")
            }
        }
    }

    // -------------------------------------------------------------------- log

    /**
     * Append one line to the in-memory ring buffer.
     *
     * Every line gets a timestamp so a report exported after the fact is
     * actually readable. Only app-level lines are mirrored to logcat: the Go
     * server prints a line per scrcpy frame in verbose scenarios and flooding
     * logcat would push the real errors out of the ring buffer.
     */
    fun append(line: String) {
        synchronized(logLock) {
            val time = SimpleDateFormat("HH:mm:ss", Locale.US).format(Date())
            val value = "$time $line"
            if (logLines.size >= MAX_LOG_LINES) {
                logLines.removeFirst()
            }
            logLines.addLast(value)
            logGeneration++
        }
        if (line.startsWith("[app]") || line.startsWith("[service]")) {
            Log.i(TAG, line)
        }
    }

    fun snapshot(): List<String> = synchronized(logLock) { logLines.toList() }

    fun logLineCount(): Int = synchronized(logLock) { logLines.size }

    /** Changes whenever the log content changes (cheap UI refresh check). */
    fun logGeneration(): Int = logGeneration

    fun clearLog() {
        synchronized(logLock) {
            logLines.clear()
            logGeneration++
        }
    }

    fun deviceSummary(): String = "${Build.MANUFACTURER} ${Build.MODEL} · Android ${Build.VERSION.RELEASE}"
}
