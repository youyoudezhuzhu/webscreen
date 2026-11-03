package com.webscreen.app

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.ColorStateList
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import com.google.android.material.appbar.MaterialToolbar
import com.google.android.material.button.MaterialButton
import com.google.android.material.card.MaterialCardView

/**
 * Home screen: read-only view of the service state machine plus the start/stop
 * controls and the address the operator should open in a browser.
 *
 * All status shown here comes from [ServerState], which is owned by
 * [WebScreenService]; the activity never probes /proc, pgrep or PIDs itself.
 */
class MainActivity : AppCompatActivity() {

    private lateinit var prefs: Prefs
    private val handler = Handler(Looper.getMainLooper())

    private lateinit var statusDot: android.view.View
    private lateinit var stateText: TextView
    private lateinit var stateBadge: TextView
    private lateinit var stateDetail: TextView
    private lateinit var stateMeta: TextView
    private lateinit var startButton: MaterialButton
    private lateinit var stopButton: MaterialButton
    private lateinit var restartButton: MaterialButton
    private lateinit var addressView: TextView
    private lateinit var addressHint: TextView
    private lateinit var rootStatus: TextView
    private lateinit var connectionsText: TextView
    private lateinit var devicesText: TextView
    private lateinit var warningCard: MaterialCardView
    private lateinit var warningText: TextView
    private lateinit var errorCard: MaterialCardView
    private lateinit var errorText: TextView
    private lateinit var logCount: TextView

    @Volatile
    private var rootGranted = false

    @Volatile
    private var rootCheckInFlight = false

    private var rootChecking = false
    private var lastRootCheckAt = 0L

    private val stateListener = ServerState.Listener { _, _ ->
        handler.post { renderAll() }
    }

    private val tick = object : Runnable {
        override fun run() {
            renderMeta()
            renderConnections()
            // While root is missing, keep probing: as soon as the user approves
            // the request in Magisk/KernelSU the start button becomes usable.
            if (!rootGranted && !rootChecking &&
                System.currentTimeMillis() - lastRootCheckAt >= ROOT_RETRY_INTERVAL_MS
            ) {
                checkRoot()
            }
            handler.postDelayed(this, TICK_INTERVAL_MS)
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)
        prefs = Prefs(this)
        bindViews()

        (findViewById<MaterialToolbar>(R.id.toolbar)).setOnMenuItemClickListener { item ->
            handleMenuItem(item.itemId)
        }

        startButton.setOnClickListener { onStartClicked() }
        stopButton.setOnClickListener { onStopClicked() }
        restartButton.setOnClickListener {
            ServerState.append("[app] 用户请求重启 webscreen")
            WebScreenService.restart(this)
        }
        findViewById<MaterialButton>(R.id.copyButton).setOnClickListener { copyAddress() }
        findViewById<MaterialButton>(R.id.openConsoleButton).setOnClickListener { openConsole() }
        findViewById<MaterialButton>(R.id.recheckRootButton).setOnClickListener { checkRoot(force = true) }
        findViewById<MaterialButton>(R.id.openLogsButton).setOnClickListener { openLogs() }
        findViewById<MaterialButton>(R.id.exportButton).setOnClickListener { exportDiagnostics() }

        requestNotificationPermissionIfNeeded()
        renderAll()
    }

    override fun onResume() {
        super.onResume()
        ServerState.addListener(stateListener)
        checkRoot()
        adoptRunningInstanceIfAny()
        handler.post(tick)
    }

    override fun onPause() {
        handler.removeCallbacks(tick)
        ServerState.removeListener(stateListener)
        super.onPause()
    }

    private fun bindViews() {
        statusDot = findViewById(R.id.statusDot)
        stateText = findViewById(R.id.stateText)
        stateBadge = findViewById(R.id.stateBadge)
        stateDetail = findViewById(R.id.stateDetail)
        stateMeta = findViewById(R.id.stateMeta)
        startButton = findViewById(R.id.startButton)
        stopButton = findViewById(R.id.stopButton)
        restartButton = findViewById(R.id.restartButton)
        addressView = findViewById(R.id.addressView)
        addressHint = findViewById(R.id.addressHint)
        rootStatus = findViewById(R.id.rootStatus)
        connectionsText = findViewById(R.id.connectionsText)
        devicesText = findViewById(R.id.devicesText)
        warningCard = findViewById(R.id.warningCard)
        warningText = findViewById(R.id.warningText)
        errorCard = findViewById(R.id.errorCard)
        errorText = findViewById(R.id.errorText)
        logCount = findViewById(R.id.logCount)
    }

    private fun handleMenuItem(itemId: Int): Boolean = when (itemId) {
        R.id.action_settings -> {
            startActivity(Intent(this, SettingsActivity::class.java))
            true
        }
        R.id.action_logs -> {
            openLogs()
            true
        }
        else -> false
    }

    // ------------------------------------------------------------------ clicks

    private fun onStartClicked() {
        if (!rootGranted) {
            toast(getString(R.string.need_root))
            checkRoot(andThenStart = true, force = true)
            return
        }
        ServerState.clearLog()
        ServerState.append("[app] 用户请求启动 webscreen")
        WebScreenService.start(this)
    }

    private fun onStopClicked() {
        ServerState.append("[app] 用户请求停止 webscreen")
        WebScreenService.stop(this)
    }

    private fun copyAddress() {
        val address = NetUtils.addressFor(currentPort())
        val clipboard = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        clipboard.setPrimaryClip(ClipData.newPlainText("webscreen", address))
        toast(getString(R.string.copied, address))
    }

    private fun openConsole() {
        val url = NetUtils.consoleUrl(currentPort())
        try {
            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
        } catch (t: Throwable) {
            toast(getString(R.string.toast_no_browser, url))
        }
    }

    private fun openLogs() {
        startActivity(Intent(this, LogActivity::class.java))
    }

    private fun exportDiagnostics() {
        Diagnostics.exportAndShare(
            this,
            rootStatusString(),
            mapOf(
                "healthz_state" to (ServerState.healthState ?: "-"),
                "healthz_last_probe" to if (ServerState.lastHealthAt > 0L) "有响应" else "无响应"
            )
        )
    }

    private fun currentPort(): Int =
        if (ServerState.state.isUp && ServerState.activePort > 0) ServerState.activePort else prefs.port

    // ------------------------------------------------------------------- root

    private fun checkRoot(andThenStart: Boolean = false, force: Boolean = false) {
        if (rootCheckInFlight) return
        if (!force && rootChecking) return
        rootCheckInFlight = true
        rootChecking = true
        lastRootCheckAt = System.currentTimeMillis()
        renderRoot()
        Thread {
            val granted = try {
                RootShell.hasRoot()
            } catch (t: Throwable) {
                false
            } finally {
                rootCheckInFlight = false
            }
            handler.post {
                rootChecking = false
                rootGranted = granted
                renderRoot()
                renderStatus()
                if (granted && andThenStart) {
                    ServerState.clearLog()
                    ServerState.append("[app] 已获得 Root，开始启动 webscreen")
                    WebScreenService.start(this)
                }
            }
        }.apply {
            name = "root-check"
            isDaemon = true
        }.start()
    }

    private fun rootStatusString(): String = when {
        rootChecking -> getString(R.string.root_checking)
        rootGranted -> getString(R.string.root_granted)
        else -> getString(R.string.root_missing)
    }

    /**
     * If a webscreen instance is already listening on our port (started by a
     * previous app process, by boot, or manually), ask the service to adopt it
     * so the UI and the notification reflect reality. This is a one-shot check
     * on resume, not periodic UI-side polling.
     */
    private fun adoptRunningInstanceIfAny() {
        if (ServerState.state != ServiceState.STOPPED) return
        val port = prefs.port
        Thread {
            val health = HttpProbe.health(port, timeoutMs = 700)
            if (health != null && health.reachable) {
                handler.post { WebScreenService.start(this) }
            }
        }.apply {
            name = "adopt-probe"
            isDaemon = true
        }.start()
    }

    // ------------------------------------------------------------------ render

    private fun renderAll() {
        renderStatus()
        renderRoot()
        renderAddress()
        renderConnections()
        renderWarning()
        renderError()
        renderMeta()
    }

    private fun renderStatus() {
        val state = ServerState.state
        val color = ContextCompat.getColor(this, StatusUi.colorRes(state))
        statusDot.backgroundTintList = ColorStateList.valueOf(color)
        stateText.text = StatusUi.label(this, state)
        stateBadge.text = when (state) {
            ServiceState.RUNNING -> getString(R.string.badge_healthy)
            ServiceState.DEGRADED -> getString(R.string.badge_degraded)
            ServiceState.ERROR -> getString(R.string.badge_error)
            ServiceState.STOPPED -> getString(R.string.badge_idle)
            else -> getString(R.string.badge_busy)
        }
        stateBadge.setTextColor(color)
        stateBadge.backgroundTintList = ColorStateList.valueOf(withAlpha(color, 0x26))
        stateDetail.text = StatusUi.hint(this, state, ServerState.detail)

        startButton.isEnabled = rootGranted && !state.isUp && !state.isTransitioning
        stopButton.isEnabled = state != ServiceState.STOPPED && state != ServiceState.STOPPING
        restartButton.isEnabled = state.isUp
        restartButton.visibility =
            if (state.isUp) android.view.View.VISIBLE else android.view.View.GONE
    }

    private fun renderMeta() {
        val state = ServerState.state
        val parts = ArrayList<String>()
        when {
            state.isUp -> {
                if (ServerState.uptimeSeconds > 0.5) {
                    parts.add(getString(R.string.meta_uptime, formatDuration(ServerState.uptimeSeconds)))
                }
                ServerState.version?.let { parts.add(getString(R.string.meta_version, it)) }
                ServerState.foregroundType?.let { parts.add(getString(R.string.meta_foreground, it)) }
            }
            state.isTransitioning -> {
                val elapsed = (System.currentTimeMillis() - ServerState.stateSince) / 1000
                parts.add(getString(R.string.meta_transition, elapsed))
            }
            else -> parts.add(getString(R.string.meta_not_running))
        }
        stateMeta.text = parts.joinToString("  ·  ")
        logCount.text = getString(R.string.log_lines, ServerState.logLineCount())
    }

    private fun renderRoot() {
        when {
            rootChecking -> {
                rootStatus.text = getString(R.string.root_checking)
                rootStatus.setTextColor(ContextCompat.getColor(this, R.color.status_busy))
            }
            rootGranted -> {
                rootStatus.text = getString(R.string.root_granted)
                rootStatus.setTextColor(ContextCompat.getColor(this, R.color.status_ok))
            }
            else -> {
                rootStatus.text = getString(R.string.root_missing)
                rootStatus.setTextColor(ContextCompat.getColor(this, R.color.status_warn))
            }
        }
    }

    private fun renderAddress() {
        val port = currentPort()
        addressView.text = NetUtils.addressFor(port)
        val running = ServerState.state.isUp
        addressView.setTextColor(
            ContextCompat.getColor(this, if (running) R.color.primary else R.color.on_surface_variant)
        )
        addressHint.text = if (running) {
            getString(R.string.address_running, port)
        } else {
            getString(R.string.address_stopped, port)
        }
    }

    private fun renderConnections() {
        val sessions = ServerState.sessionCount
        connectionsText.text = if (sessions >= 0) sessions.toString() else "—"
        connectionsText.setTextColor(
            ContextCompat.getColor(
                this,
                when {
                    sessions > 0 -> R.color.primary
                    sessions == 0 -> R.color.on_surface
                    else -> R.color.on_surface_variant
                }
            )
        )
        devicesText.text = if (ServerState.onlineDevices >= 0) {
            getString(R.string.devices_online, ServerState.onlineDevices, ServerState.totalDevices)
        } else {
            getString(R.string.devices_unknown)
        }
    }

    private fun renderWarning() {
        val noAuth = prefs.pin.isEmpty()
        warningCard.visibility = if (noAuth) android.view.View.VISIBLE else android.view.View.GONE
        if (noAuth) {
            warningText.text = getString(R.string.warning_no_auth)
        }
    }

    private fun renderError() {
        val error = ServerState.lastError
        val show = error != null && (!ServerState.state.isUp || ServerState.state == ServiceState.ERROR)
        errorCard.visibility = if (show) android.view.View.VISIBLE else android.view.View.GONE
        if (show) errorText.text = error
    }

    private fun formatDuration(totalSeconds: Double): String {
        val seconds = totalSeconds.toLong().coerceAtLeast(0L)
        val hours = seconds / 3600
        val minutes = (seconds % 3600) / 60
        val secs = seconds % 60
        return when {
            hours > 0 -> "${hours}h ${minutes}m"
            minutes > 0 -> "${minutes}m ${secs}s"
            else -> "${secs}s"
        }
    }

    private fun withAlpha(color: Int, alpha: Int): Int =
        (color and 0x00FFFFFF) or ((alpha and 0xFF) shl 24)

    // -------------------------------------------------------------------- misc

    private fun requestNotificationPermissionIfNeeded() {
        if (Build.VERSION.SDK_INT >= 33) {
            if (checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) !=
                PackageManager.PERMISSION_GRANTED
            ) {
                requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQUEST_NOTIFICATIONS)
            }
        }
    }

    override fun onRequestPermissionsResult(
        requestCode: Int,
        permissions: Array<out String>,
        grantResults: IntArray
    ) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQUEST_NOTIFICATIONS &&
            grantResults.isNotEmpty() &&
            grantResults[0] != PackageManager.PERMISSION_GRANTED
        ) {
            toast(getString(R.string.toast_notifications_denied))
        }
    }

    private fun toast(message: String) {
        Toast.makeText(this, message, Toast.LENGTH_SHORT).show()
    }

    companion object {
        private const val TICK_INTERVAL_MS = 1000L
        private const val ROOT_RETRY_INTERVAL_MS = 8_000L
        private const val REQUEST_NOTIFICATIONS = 1
    }
}
