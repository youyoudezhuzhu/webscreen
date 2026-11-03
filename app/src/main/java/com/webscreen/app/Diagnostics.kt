package com.webscreen.app

import android.content.Context
import android.content.Intent
import android.os.Build
import android.widget.Toast
import java.io.File
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * Builds a self-contained diagnostics report (state + settings + recent log)
 * and writes it to the app's external files directory / shares it through a
 * standard ACTION_SEND chooser.
 *
 * This is the only "export" channel for an operator debugging a phone that is
 * not reachable over adb: the in-memory log ring buffer is otherwise lost when
 * the app process dies.
 */
object Diagnostics {

    private const val MAX_LOG_LINES = 600

    fun buildReport(
        context: Context,
        rootStatus: String,
        extra: Map<String, String> = emptyMap()
    ): String {
        val prefs = Prefs(context)
        val report = StringBuilder()
        val now = SimpleDateFormat("yyyy-MM-dd HH:mm:ss", Locale.US).format(Date())

        report.appendLine("WebScreen 诊断报告")
        report.appendLine("生成时间: $now")
        report.appendLine("App 版本: ${appVersion(context)}")
        report.appendLine("包名: ${context.packageName}")
        report.appendLine(
            "设备: ${Build.MANUFACTURER} ${Build.MODEL} / Android ${Build.VERSION.RELEASE} " +
                "(SDK ${Build.VERSION.SDK_INT}, ${Build.SUPPORTED_ABIS.joinToString("/")})"
        )
        report.appendLine()

        report.appendLine("== 服务生命周期状态（由 WebScreenService 维护）==")
        report.appendLine("state: ${ServerState.state}")
        report.appendLine("state_since: ${formatTime(ServerState.stateSince)}")
        report.appendLine("detail: ${ServerState.detail ?: "-"}")
        report.appendLine("last_error: ${ServerState.lastError ?: "-"}")
        report.appendLine("exit_code: ${ServerState.exitCode ?: "-"}")
        report.appendLine("healthz_state: ${ServerState.healthState ?: "-"}")
        report.appendLine("healthz_status: ${ServerState.healthStatus ?: "-"}")
        report.appendLine("go_version: ${ServerState.version ?: "-"}")
        report.appendLine("uptime_seconds: ${"%.1f".format(Locale.US, ServerState.uptimeSeconds)}")
        report.appendLine("active_port: ${ServerState.activePort}")
        report.appendLine("auto_restart_count: ${ServerState.autoRestartCount}")
        report.appendLine("foreground_service_type: ${ServerState.foregroundType ?: "-"}")
        report.appendLine("last_health_probe: ${formatTime(ServerState.lastHealthAt)}")
        report.appendLine("sessions_active: ${ServerState.sessionCount}")
        report.appendLine("devices_online: ${ServerState.onlineDevices}/${ServerState.totalDevices}")
        report.appendLine("web_auth_enabled: ${ServerState.authEnabled ?: "未知"}")
        report.appendLine("root: $rootStatus")
        report.appendLine()

        report.appendLine("== 本机配置 ==")
        report.appendLine("端口(prefs): ${prefs.port}")
        report.appendLine("认证方式: ${if (prefs.pin.isEmpty()) "无认证（启动时传 -no-auth，局域网内任何人可控制）" else "PIN 已启用"}")
        report.appendLine("开机自启: ${prefs.autoStart}")
        report.appendLine("访问地址: ${NetUtils.addressFor(prefs.port)}")
        report.appendLine("地址列表:")
        NetUtils.allAddresses().forEach { report.appendLine("  $it") }
        report.appendLine()
        if (ServerState.warnings.isNotEmpty()) {
            report.appendLine("== 服务端警告 ==")
            ServerState.warnings.forEach { report.appendLine("- $it") }
            report.appendLine()
        }
        if (extra.isNotEmpty()) {
            report.appendLine("== 附加信息 ==")
            extra.forEach { (key, value) -> report.appendLine("$key: $value") }
            report.appendLine()
        }

        report.appendLine("== 最近日志（最多 $MAX_LOG_LINES 行）==")
        val lines = ServerState.snapshot()
        val tail = if (lines.size > MAX_LOG_LINES) lines.subList(lines.size - MAX_LOG_LINES, lines.size) else lines
        if (tail.isEmpty()) {
            report.appendLine("（暂无输出）")
        } else {
            tail.forEach { report.appendLine(it) }
        }
        return report.toString()
    }

    /** Writes the report to external app storage and returns the file. */
    fun save(context: Context, text: String): File {
        val dir = context.getExternalFilesDir("diagnostics")
            ?: File(context.filesDir, "diagnostics")
        if (!dir.exists()) dir.mkdirs()
        val stamp = SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US).format(Date())
        val file = File(dir, "webscreen-diagnostics-$stamp.txt")
        file.writeText(text)
        return file
    }

    /** Saves and opens the system share sheet with the report as text. */
    fun exportAndShare(context: Context, rootStatus: String, extra: Map<String, String> = emptyMap()) {
        val text = buildReport(context, rootStatus, extra)
        val file = try {
            save(context, text)
        } catch (t: Throwable) {
            Toast.makeText(context, context.getString(R.string.export_failed, t.message ?: ""), Toast.LENGTH_LONG).show()
            return
        }
        Toast.makeText(context, context.getString(R.string.export_saved, file.absolutePath), Toast.LENGTH_LONG).show()
        val intent = Intent(Intent.ACTION_SEND)
            .setType("text/plain")
            .putExtra(Intent.EXTRA_SUBJECT, "WebScreen 诊断报告")
            .putExtra(Intent.EXTRA_TEXT, text)
        try {
            context.startActivity(Intent.createChooser(intent, context.getString(R.string.action_export)))
        } catch (t: Throwable) {
            // No share target: the file above is still available.
        }
    }

    private fun formatTime(epochMs: Long): String {
        if (epochMs <= 0L) return "-"
        return SimpleDateFormat("yyyy-MM-dd HH:mm:ss", Locale.US).format(Date(epochMs))
    }

    @Suppress("DEPRECATION")
    private fun appVersion(context: Context): String = try {
        context.packageManager.getPackageInfo(context.packageName, 0).versionName ?: "-"
    } catch (t: Throwable) {
        "-"
    }
}
