package com.webscreen.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.SystemClock
import android.util.Log
import java.net.InetSocketAddress
import java.net.Socket

/**
 * Hosts the webscreen server (the Go binary shipped as libwebscreen.so) as root
 * in the background and owns its **real lifecycle state machine**.
 *
 * State is derived from two facts and nothing else:
 *
 *  1. the exit code of the Go process started below (`Process.waitFor`), and
 *  2. `GET http://127.0.0.1:<port>/healthz` (HTTP 200/503 + JSON `state`).
 *
 * There is deliberately no /proc scan, no `su -c pgrep` and no PID file: those
 * three historical criteria contradicted each other on Android 10+ (root
 * processes are hidden), which made the UI lie about the server being stopped.
 *
 * The service also implements:
 *  - Android 15/16-compatible foreground service handling (startForeground()
 *    within the 5 second window, connectedDevice preferred, specialUse and
 *    mediaPlayback as fallbacks, graceful downgrade instead of crashing),
 *  - exponential backoff auto restart (max 3) with debounce, so a crash loop
 *    cannot spin,
 *  - adoption of an already-running instance (e.g. after the app process was
 *    killed while the root Go process survived) instead of starting a second
 *    instance that could not bind the port.
 */
class WebScreenService : Service() {

    @Volatile
    private var process: Process? = null

    @Volatile
    private var stopping = false

    @Volatile
    private var starting = false

    /** True while we only monitor a server started outside this service. */
    @Volatile
    private var adopted = false

    /** True once this service observed the server healthy at least once. */
    @Volatile
    private var everUp = false

    /**
     * PIN the currently running server was started with. Polling /api/status
     * must unlock with *this* PIN, not the one currently in settings: changing
     * the PIN in settings without restarting the server would otherwise produce
     * failed unlock attempts (and a 10 minute lockout) every few seconds.
     */
    @Volatile
    private var authPinForPoll: String = ""

    @Volatile
    private var foregroundStarted = false

    @Volatile
    private var healthThread: Thread? = null

    private var processStartedAt = 0L
    private var restartAttempts = 0
    private var restartAfterStop = false

    private val handler = Handler(Looper.getMainLooper())

    private val stateListener = ServerState.Listener { _, _ -> updateNotification() }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        createNotificationChannel()
        ServerState.addListener(stateListener)
    }

    override fun onDestroy() {
        ServerState.removeListener(stateListener)
        handler.removeCallbacksAndMessages(null)
        healthThread?.interrupt()
        healthThread = null
        if (!stopping && ServerState.state.isUp) {
            // The Go process is exec'd through su and survives the service; the
            // next time the app opens, start() adopts it again.
            ServerState.append("[service] 服务被系统回收，webscreen 进程可能仍在运行；下次打开 App 会自动接管")
        }
        super.onDestroy()
    }

    // ------------------------------------------------------------- lifecycle

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val action = intent?.action
        val fromForegroundService = intent?.getBooleanExtra(EXTRA_FROM_FGS, false) ?: false

        // Android gives a startForegroundService() caller only ~5 seconds to
        // call startForeground(); failing that kills the process with
        // RemoteServiceException. Therefore every path that may have been
        // started as an FGS promotes itself *first*, before any root/shell work.
        when (action) {
            ACTION_STOP -> {
                if (fromForegroundService && !ensureForeground(startId)) {
                    return START_NOT_STICKY
                }
                beginStop(startId, restart = false)
                return START_NOT_STICKY
            }
            ACTION_RESTART -> {
                if (!ensureForeground(startId)) {
                    return START_NOT_STICKY
                }
                beginStop(startId, restart = true)
                return START_STICKY
            }
            else -> {
                // ACTION_START, or a system restart of a START_STICKY service.
                if (!ensureForeground(startId)) {
                    return START_NOT_STICKY
                }
                requestStart()
                return START_STICKY
            }
        }
    }

    // ------------------------------------------------------------------ start

    private fun requestStart() {
        if (stopping) return
        if (ServerState.state.isUp) {
            // Already running (this service owns the process, or we adopted an
            // external instance): only refresh the notification.
            updateNotification()
            return
        }
        if (starting) return
        starting = true
        Thread {
            try {
                startServerInternal()
            } catch (t: Throwable) {
                fail("启动异常：${t.javaClass.simpleName}: ${t.message}")
            } finally {
                starting = false
            }
        }.apply {
            name = "webscreen-start"
            isDaemon = true
        }.start()
    }

    private fun startServerInternal() {
        if (stopping) return
        val prefs = Prefs(this)
        val port = prefs.port
        if (!Prefs.isValidPort(port)) {
            fail("端口 $port 无效（允许 ${Prefs.MIN_PORT}-${Prefs.MAX_PORT}），请在设置中修改")
            return
        }
        ServerState.activePort = port

        // 1. Adopt an existing instance first. This happens after the app
        //    process was killed while the root Go process survived, or when the
        //    server was started from boot/manually: starting a second instance
        //    would only fail to bind the port.
        val existing = HttpProbe.health(port, timeoutMs = 900)
        if (existing != null && existing.reachable) {
            adopted = true
            process = null
            everUp = true
            authPinForPoll = prefs.pin
            HttpProbe.resetAuth()
            ServerState.version = existing.version
            ServerState.healthState = existing.state
            ServerState.healthStatus = existing.status
            ServerState.uptimeSeconds = existing.uptimeSeconds
            ServerState.lastError = null
            ServerState.exitCode = null
            val target = if (existing.healthy) ServiceState.RUNNING else ServiceState.DEGRADED
            ServerState.setState(
                target,
                "已接管本机运行中的 webscreen（端口 $port，${existing.state}）"
            )
            ServerState.append("[app] 检测到端口 $port 上已有 webscreen 服务，接管状态监控")
            startHealthPoller(null, port)
            updateNotification()
            return
        }

        adopted = false
        everUp = false

        val pin = prefs.pin
        if (pin.isNotEmpty() && !Prefs.isValidPin(pin)) {
            fail("PIN 必须是 6 位数字（当前配置无效），请在设置中修改")
            return
        }

        authPinForPoll = pin
        ServerState.lastError = null
        ServerState.exitCode = null
        ServerState.healthState = null
        ServerState.healthStatus = null
        ServerState.version = null
        ServerState.uptimeSeconds = 0.0
        ServerState.recordAutoRestart(restartAttempts)
        HttpProbe.resetAuth()

        val authNote = if (pin.isEmpty()) "无认证(-no-auth)" else "PIN 已启用"
        ServerState.setState(ServiceState.STARTING, "正在启动 webscreen（端口 $port，$authNote）…")
        ServerState.append("[app] 启动 webscreen：port=$port auth=${if (pin.isEmpty()) "no-auth" else "pin"}")

        // Root is required for app_process/scrcpy. RootShell.hasRoot() is
        // timeout-bounded, so a Magisk/KernelSU prompt that is never answered
        // shows up as "not granted" instead of hanging the start forever.
        if (!RootShell.hasRoot()) {
            fail(getString(R.string.need_root))
            return
        }
        if (stopping) return

        val binary = RootShell.packagedBinary(this)
        if (!binary.exists() || !binary.isFile) {
            fail("APK 中缺少 webscreen 二进制（${binary.absolutePath}），请重新安装 APK")
            return
        }
        val remote = RootShell.REMOTE_BINARY
        val temp = "$remote.new"
        val prepared = RootShell.runRaw(
            "mkdir -p ${RootShell.quote(RootShell.WORK_DIR)} && " +
                "cp -f ${RootShell.quote(binary.absolutePath)} ${RootShell.quote(temp)} && " +
                "chmod 755 ${RootShell.quote(temp)} && " +
                // Atomic replace: `cp -f` over a running executable can fail
                // with ETXTBSY on some toybox versions.
                "mv -f ${RootShell.quote(temp)} ${RootShell.quote(remote)}",
            timeoutSeconds = 30
        )
        if (!prepared.ok) {
            val reason = if (prepared.timedOut) "，超时" else ""
            fail(
                "部署 webscreen 二进制失败（exit=${prepared.exitCode}$reason）：" +
                    prepared.output.takeLast(300).trim()
            )
            return
        }
        if (stopping) return

        // The PIN goes through the environment, not -pin: the command line is
        // readable by local processes. main.go reads webscreen_pin explicitly.
        val command = StringBuilder()
        command.append("webscreen_datadir=").append(RootShell.quote(RootShell.WORK_DIR)).append(' ')
        if (pin.isNotEmpty()) {
            command.append("webscreen_pin=").append(RootShell.quote(pin)).append(' ')
        }
        command.append("exec ").append(RootShell.quote(remote))
        command.append(" -host 0.0.0.0 -port ").append(port).append(" -local-root")
        if (pin.isEmpty()) {
            // main.go refuses an empty PIN unless -no-auth is passed explicitly:
            // the app's "no authentication" choice must be visible, not implicit.
            command.append(" -no-auth")
        }
        ServerState.append(
            "[app] 启动命令：$remote -host 0.0.0.0 -port $port -local-root " +
                (if (pin.isEmpty()) "-no-auth" else "(PIN 通过环境变量传入)")
        )

        val started = try {
            ProcessBuilder(listOf("su", "-c", command.toString()))
                .redirectErrorStream(true)
                .start()
        } catch (t: Throwable) {
            fail("无法启动 webscreen 进程：${t.javaClass.simpleName}: ${t.message}")
            return
        }
        process = started
        processStartedAt = SystemClock.elapsedRealtime()
        if (stopping) {
            try {
                started.destroy()
            } catch (_: Throwable) {
            }
            return
        }

        ServerState.setState(ServiceState.STARTING, "webscreen 进程已启动，等待 /healthz 就绪…")
        ServerState.append("[app] webscreen 进程已启动，等待健康检查")
        startMonitor(started)
        startHealthPoller(started, port)
        updateNotification()
    }

    private fun startMonitor(proc: Process) {
        Thread {
            try {
                proc.inputStream.bufferedReader().forEachLine { line ->
                    ServerState.append(line)
                }
            } catch (t: Throwable) {
                ServerState.append("[app] 日志读取结束：${t.javaClass.simpleName}: ${t.message}")
            }
            val code = try {
                proc.waitFor()
            } catch (e: InterruptedException) {
                Thread.currentThread().interrupt()
                -1
            }
            if (process === proc) process = null
            onProcessExited(proc, code)
        }.apply {
            name = "webscreen-monitor"
            isDaemon = true
        }.start()
    }

    // ------------------------------------------------------------ health poll

    /**
     * Polls /healthz once per second while the process is alive. This is the
     * only thing that promotes STARTING -> RUNNING or flags DEGRADED; the
     * process exit code remains the only thing that declares the process dead.
     */
    private fun startHealthPoller(proc: Process?, port: Int) {
        stopHealthPoller()
        val thread = Thread {
            var failures = 0
            var lastStatusPollAt = 0L
            val startedAt = SystemClock.elapsedRealtime()
            while (!stopping && !Thread.currentThread().isInterrupted) {
                if (proc != null && !proc.isAlive) return@Thread
                if (proc == null && !adopted) return@Thread

                val health = HttpProbe.health(port)
                if (health != null) {
                    failures = 0
                    ServerState.updateHealth(
                        health.state,
                        health.status,
                        health.version,
                        health.uptimeSeconds,
                        health.healthy
                    )
                    applyHealth(health)
                    if (health.uptimeSeconds >= STABLE_UPTIME_SECONDS && restartAttempts > 0) {
                        restartAttempts = 0
                        ServerState.recordAutoRestart(0)
                        ServerState.append("[app] 服务已稳定运行 ${health.uptimeSeconds.toInt()}s，自动重启计数清零")
                    }
                    val now = SystemClock.elapsedRealtime()
                    if (ServerState.state.isUp && now - lastStatusPollAt >= STATUS_POLL_INTERVAL_MS) {
                        lastStatusPollAt = now
                        pollStatus(port, authPinForPoll)
                    }
                } else {
                    failures++
                    val elapsed = SystemClock.elapsedRealtime() - startedAt
                    if (adopted && proc == null && failures >= 3) {
                        onAdoptedInstanceLost()
                        return@Thread
                    }
                    if (ServerState.state == ServiceState.STARTING && elapsed < START_GRACE_MS) {
                        // The Go process is still booting (or su is answering):
                        // keep reporting STARTING instead of a scary DEGRADED.
                    } else if (failures == 3 || (failures > 3 && failures % 15 == 0)) {
                        if (proc == null || proc.isAlive) {
                            ServerState.setState(
                                ServiceState.DEGRADED,
                                "健康检查不可达：webscreen 进程存活但 /healthz 无响应（连续 $failures 次）"
                            )
                        }
                    }
                }
                try {
                    Thread.sleep(HEALTH_POLL_INTERVAL_MS)
                } catch (e: InterruptedException) {
                    return@Thread
                }
            }
        }.apply {
            name = "webscreen-health"
            isDaemon = true
        }
        healthThread = thread
        thread.start()
    }

    private fun stopHealthPoller() {
        val thread = healthThread ?: return
        healthThread = null
        thread.interrupt()
        if (thread !== Thread.currentThread()) {
            try {
                thread.join(1500)
            } catch (e: InterruptedException) {
                Thread.currentThread().interrupt()
            }
        }
    }

    private fun applyHealth(health: HttpProbe.Health) {
        if (stopping) return
        when (health.state) {
            "RUNNING" -> {
                if (health.healthy) {
                    everUp = true
                    if (ServerState.state != ServiceState.RUNNING) {
                        ServerState.setState(ServiceState.RUNNING, "健康检查正常（HTTP 200，state=RUNNING）")
                    }
                } else {
                    ServerState.setState(ServiceState.DEGRADED, "自检返回 RUNNING 但 HTTP ${health.httpCode}")
                }
            }
            "DEGRADED", "RECOVERING" -> {
                everUp = true
                ServerState.setState(
                    ServiceState.DEGRADED,
                    "服务自检状态 ${health.state}（HTTP ${health.httpCode}）"
                )
            }
            "STARTING" -> {
                if (ServerState.state != ServiceState.RUNNING && ServerState.state != ServiceState.DEGRADED) {
                    ServerState.setState(ServiceState.STARTING, "服务正在启动（HTTP ${health.httpCode}）")
                }
            }
            "ERROR", "STOPPED", "STOPPING" -> {
                // The process is alive (we are polling it) but the server says it
                // cannot serve: degraded, not stopped.
                ServerState.setState(
                    ServiceState.DEGRADED,
                    "进程存活但服务自检状态为 ${health.state}（HTTP ${health.httpCode}）"
                )
            }
            else -> ServerState.setState(ServiceState.DEGRADED, "未知自检状态：${health.state}")
        }
    }

    private fun pollStatus(port: Int, pin: String) {
        val status = HttpProbe.status(port, pin) ?: return
        ServerState.setSessions(
            status.sessions,
            status.onlineDevices,
            status.totalDevices,
            status.authEnabled,
            status.warnings
        )
    }

    // -------------------------------------------------------------- recovery

    private fun onProcessExited(proc: Process?, exitCode: Int) {
        if (process === proc) process = null
        if (stopping) return
        ServerState.exitCode = exitCode
        val lifetime = if (processStartedAt > 0L) {
            SystemClock.elapsedRealtime() - processStartedAt
        } else {
            0L
        }
        ServerState.append("[app] webscreen 进程已退出（exit=$exitCode，存活 ${lifetime / 1000}s）")
        if (lifetime >= STABLE_AFTER_MS) {
            // It ran long enough to be considered a fresh crash sequence.
            restartAttempts = 0
            ServerState.recordAutoRestart(0)
        }
        if (!everUp && restartAttempts == 0) {
            // The very first start attempt failed outright (no root, port in
            // use, su denied...): retrying blindly would be a crash loop, so
            // report it and let the operator retry after fixing the cause.
            fail(
                "webscreen 启动失败（退出码 $exitCode）。" +
                    "请检查 Root 授权、端口 ${Prefs(this).port} 是否被占用，以及日志。"
            )
            return
        }
        scheduleAutoRestart("进程意外退出（退出码 $exitCode）")
    }

    private fun onAdoptedInstanceLost() {
        if (stopping) return
        adopted = false
        process = null
        ServerState.append("[app] 接管的 webscreen 实例已停止响应")
        scheduleAutoRestart("本机已运行实例停止响应")
    }

    /**
     * Exponential backoff: 2s, 4s, 8s (capped), at most MAX_AUTO_RESTARTS times.
     * Every attempt is serialized by [starting]/[handler] so a signalled exit
     * cannot schedule two restarts (debounce).
     */
    private fun scheduleAutoRestart(reason: String) {
        if (stopping) return
        if (restartAttempts >= ServerState.MAX_AUTO_RESTARTS) {
            ServerState.setState(
                ServiceState.ERROR,
                "$reason；已自动重启 $restartAttempts 次仍失败，停止自动重启。请查看日志后手动启动。"
            )
            ServerState.append("[app] 自动重启达到上限（${ServerState.MAX_AUTO_RESTARTS} 次），进入 ERROR")
            updateNotification()
            return
        }
        restartAttempts++
        ServerState.recordAutoRestart(restartAttempts)
        val delayMs = minOf(RESTART_BASE_DELAY_MS shl (restartAttempts - 1), RESTART_MAX_DELAY_MS)
        val message = "$reason，${delayMs / 1000} 秒后自动重启（第 $restartAttempts/${ServerState.MAX_AUTO_RESTARTS} 次）"
        ServerState.setState(ServiceState.RECOVERING, message)
        ServerState.append("[app] 自动恢复：${delayMs}ms 后重启（第 $restartAttempts/${ServerState.MAX_AUTO_RESTARTS} 次）")
        updateNotification()
        handler.postDelayed({
            if (!stopping) requestStart()
        }, delayMs)
    }

    // ------------------------------------------------------------------- stop

    private fun beginStop(startId: Int, restart: Boolean) {
        if (stopping) return
        stopping = true
        restartAfterStop = restart
        handler.removeCallbacksAndMessages(null)
        ServerState.setState(
            ServiceState.STOPPING,
            if (restart) "正在重启 webscreen…" else "正在停止 webscreen…"
        )
        updateNotification()

        Thread {
            stopHealthPoller()
            val proc = process
            try {
                proc?.destroy()
            } catch (_: Throwable) {
            }
            // The scrcpy server is a grandchild started through su; kill the
            // leftovers with the "[x]" trick so pkill cannot match our own
            // shell command line (which contains the pattern text).
            RootShell.runRaw(
                "pkill -f '[c]om.genymobile.scrcpy.Server'; pkill -f '[w]ebscreen/webscreen'",
                timeoutSeconds = 15
            )
            val port = Prefs(this).port
            val released = waitPortReleased(port, 6000)
            process = null
            adopted = false
            HttpProbe.resetAuth()
            stopping = false
            if (restartAfterStop) {
                restartAfterStop = false
                ServerState.append("[app] 旧实例已停止，开始重启")
                requestStart()
                return@Thread
            }
            restartAttempts = 0
            ServerState.recordAutoRestart(0)
            ServerState.activePort = 0
            ServerState.setSessions(-1, -1, -1, null, emptyList())
            ServerState.setState(
                ServiceState.STOPPED,
                if (released) "已停止" else "已停止（端口 $port 可能仍被残留进程占用）"
            )
            ServerState.append("[app] webscreen 已停止")
            updateNotification()
            stopForegroundCompat()
            stopSelf(startId)
        }.apply {
            name = "webscreen-stop"
            isDaemon = true
        }.start()
    }

    private fun fail(message: String) {
        val text = message.trim()
        ServerState.lastError = text
        ServerState.append("[app] $text")
        ServerState.setState(ServiceState.ERROR, text)
        updateNotification()
    }

    private fun isPortListening(port: Int): Boolean = try {
        Socket().use { socket ->
            socket.connect(InetSocketAddress("127.0.0.1", port), 250)
        }
        true
    } catch (t: Throwable) {
        false
    }

    private fun waitPortReleased(port: Int, timeoutMs: Long): Boolean {
        val deadline = SystemClock.elapsedRealtime() + timeoutMs
        while (SystemClock.elapsedRealtime() < deadline) {
            if (!isPortListening(port)) return true
            try {
                Thread.sleep(200)
            } catch (e: InterruptedException) {
                Thread.currentThread().interrupt()
                return false
            }
        }
        return !isPortListening(port)
    }

    // ----------------------------------------------------------- foreground

    /**
     * Promote to a foreground service, or degrade safely.
     *
     * Android 14+ requires a foregroundServiceType. `connectedDevice` is the
     * semantically correct type for "control a device over a local connection";
     * specialUse/mediaPlayback are kept as fallbacks for ROMs and older
     * manifests. If *every* type is rejected we stop the service before the
     * 5 second deadline expires: that is the only way to avoid
     * RemoteServiceException, and unlike the old SDK>=35 branch it never lets
     * the system kill the app as a "crashed FGS".
     */
    private fun ensureForeground(startId: Int): Boolean {
        if (foregroundStarted) {
            updateNotification()
            return true
        }
        val notification = try {
            buildNotification()
        } catch (t: Throwable) {
            Log.e(TAG, "buildNotification failed", t)
            ServerState.append("[app] 构建通知失败：${t.javaClass.simpleName}: ${t.message}")
            ServerState.setState(ServiceState.ERROR, "无法构建前台服务通知：${t.message}")
            stopSelf(startId)
            return false
        }

        val candidates = ArrayList<Int>()
        if (Build.VERSION.SDK_INT >= 34) {
            candidates.add(ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE)
            candidates.add(ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
            candidates.add(ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PLAYBACK)
        }
        // -1 = two-argument form: the system applies the manifest-declared types.
        candidates.add(-1)

        var lastError: Throwable? = null
        for (type in candidates) {
            try {
                if (type < 0) {
                    startForeground(NOTIFICATION_ID, notification)
                } else {
                    startForeground(NOTIFICATION_ID, notification, type)
                }
                foregroundStarted = true
                val label = foregroundTypeLabel(type)
                ServerState.foregroundType = label
                ServerState.append("[app] 前台服务已启动（类型：$label）")
                return true
            } catch (t: Throwable) {
                lastError = t
                ServerState.append(
                    "[app] 前台服务类型 ${foregroundTypeLabel(type)} 被拒绝：" +
                        "${t.javaClass.simpleName}: ${t.message}"
                )
            }
        }

        ServerState.foregroundType = null
        ServerState.append("[app] 所有前台服务类型均被系统拒绝，已安全降级（停止服务，不崩溃）")
        if (lastError != null) Log.e(TAG, "startForeground rejected for all types", lastError)
        ServerState.setState(
            ServiceState.ERROR,
            "系统拒绝了前台服务：${lastError?.javaClass?.simpleName}: ${lastError?.message}"
        )
        try {
            stopForegroundCompat()
        } catch (_: Throwable) {
        }
        stopSelf(startId)
        return false
    }

    private fun foregroundTypeLabel(type: Int): String = when (type) {
        ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE -> "connectedDevice"
        ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE -> "specialUse"
        ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PLAYBACK -> "mediaPlayback"
        else -> "清单默认类型"
    }

    private fun createNotificationChannel() {
        val manager = getSystemService(NotificationManager::class.java) ?: return
        if (manager.getNotificationChannel(CHANNEL_ID) != null) return
        val channel = NotificationChannel(
            CHANNEL_ID,
            getString(R.string.notification_channel),
            NotificationManager.IMPORTANCE_LOW
        )
        channel.description = getString(R.string.notification_channel_desc)
        manager.createNotificationChannel(channel)
    }

    private fun buildNotification(): Notification {
        val state = ServerState.state
        val port = if (ServerState.activePort > 0) ServerState.activePort else Prefs(this).port
        val address = NetUtils.addressFor(port)
        val noAuth = ServerState.authEnabled ?: Prefs(this).pin.isEmpty()

        val title = getString(R.string.notification_title, StatusUi.label(this, state))
        val text = when {
            state == ServiceState.ERROR -> ServerState.detail ?: getString(R.string.state_error)
            state.isUp && noAuth -> getString(R.string.notification_running_noauth, address)
            state.isUp -> getString(R.string.notification_running, address)
            state == ServiceState.STARTING -> getString(R.string.notification_starting)
            state == ServiceState.RECOVERING -> ServerState.detail ?: getString(R.string.state_recovering)
            state == ServiceState.STOPPING -> getString(R.string.notification_stopping)
            else -> getString(R.string.notification_stopped)
        }

        val flags = PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        val openIntent = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            flags
        )
        val stopIntent = PendingIntent.getService(
            this,
            1,
            Intent(this, WebScreenService::class.java).setAction(ACTION_STOP),
            flags
        )
        val restartIntent = PendingIntent.getService(
            this,
            2,
            Intent(this, WebScreenService::class.java).setAction(ACTION_RESTART),
            flags
        )

        val builder = Notification.Builder(this, CHANNEL_ID)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(Notification.BigTextStyle().bigText(text))
            .setSmallIcon(R.drawable.ic_stat_webscreen)
            .setContentIntent(openIntent)
            .setOngoing(state != ServiceState.ERROR)
            .setOnlyAlertOnce(true)
            .addAction(
                Notification.Action.Builder(
                    null,
                    getString(R.string.action_stop_service),
                    stopIntent
                ).build()
            )
        if (state.isUp || state == ServiceState.ERROR) {
            builder.addAction(
                Notification.Action.Builder(
                    null,
                    getString(R.string.action_restart_service),
                    restartIntent
                ).build()
            )
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            builder.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE)
        }
        return builder.build()
    }

    private fun updateNotification() {
        if (!foregroundStarted) return
        try {
            startForeground(NOTIFICATION_ID, buildNotification())
        } catch (t: Throwable) {
            Log.w(TAG, "updateNotification failed: ${t.message}")
        }
    }

    private fun stopForegroundCompat() {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
                stopForeground(STOP_FOREGROUND_REMOVE)
            } else {
                @Suppress("DEPRECATION")
                stopForeground(true)
            }
        } catch (_: Throwable) {
        }
    }

    companion object {
        const val TAG = "WebScreen"

        const val ACTION_START = "com.webscreen.app.START"
        const val ACTION_STOP = "com.webscreen.app.STOP"
        const val ACTION_RESTART = "com.webscreen.app.RESTART"

        private const val EXTRA_FROM_FGS = "com.webscreen.app.EXTRA_FROM_FGS"

        private const val CHANNEL_ID = "webscreen"
        private const val NOTIFICATION_ID = 4711

        private const val START_GRACE_MS = 45_000L
        private const val HEALTH_POLL_INTERVAL_MS = 1_000L
        private const val STATUS_POLL_INTERVAL_MS = 5_000L
        private const val STABLE_UPTIME_SECONDS = 60.0
        private const val STABLE_AFTER_MS = 60_000L
        private const val RESTART_BASE_DELAY_MS = 2_000L
        private const val RESTART_MAX_DELAY_MS = 60_000L

        fun start(context: Context) = send(context, ACTION_START)

        fun stop(context: Context) = send(context, ACTION_STOP)

        fun restart(context: Context) = send(context, ACTION_RESTART)

        private fun send(context: Context, action: String) {
            val intent = Intent(context, WebScreenService::class.java).setAction(action)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                intent.putExtra(EXTRA_FROM_FGS, true)
                try {
                    context.startForegroundService(intent)
                    return
                } catch (t: Throwable) {
                    Log.w(TAG, "startForegroundService failed, falling back to startService", t)
                    intent.putExtra(EXTRA_FROM_FGS, false)
                }
            }
            try {
                context.startService(intent)
            } catch (t: Throwable) {
                Log.e(TAG, "cannot start WebScreenService", t)
                ServerState.append("[app] 无法启动服务：${t.javaClass.simpleName}: ${t.message}")
            }
        }
    }
}
