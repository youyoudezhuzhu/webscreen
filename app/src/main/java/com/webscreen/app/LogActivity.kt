package com.webscreen.app

import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.view.View
import android.widget.TextView
import androidx.appcompat.app.AppCompatActivity
import androidx.core.widget.NestedScrollView
import com.google.android.material.appbar.MaterialToolbar
import com.google.android.material.switchmaterial.SwitchMaterial

/**
 * Full-screen log page (separate from the home screen).
 *
 * Renders only when [ServerState.logGeneration] changes, so a log line that is
 * replaced without changing the line count still refreshes (a bug in the old
 * implementation compared only the line count).
 */
class LogActivity : AppCompatActivity() {

    private val handler = Handler(Looper.getMainLooper())
    private var lastGeneration = -1

    private lateinit var logView: TextView
    private lateinit var logScroll: NestedScrollView
    private lateinit var autoScrollSwitch: SwitchMaterial
    private lateinit var countText: TextView

    private val tick = object : Runnable {
        override fun run() {
            render()
            handler.postDelayed(this, TICK_INTERVAL_MS)
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_log)

        logView = findViewById(R.id.logView)
        logScroll = findViewById(R.id.logScroll)
        autoScrollSwitch = findViewById(R.id.autoScrollSwitch)
        countText = findViewById(R.id.logCount)

        (findViewById<MaterialToolbar>(R.id.toolbar)).apply {
            setNavigationOnClickListener { finish() }
            setOnMenuItemClickListener { item ->
                when (item.itemId) {
                    R.id.action_clear_log -> {
                        ServerState.clearLog()
                        ServerState.append("[app] 日志已清空")
                        render(force = true)
                        true
                    }
                    R.id.action_share_log -> {
                        Diagnostics.exportAndShare(this@LogActivity, getString(R.string.root_status_home))
                        true
                    }
                    else -> false
                }
            }
        }
        autoScrollSwitch.isChecked = true
    }

    override fun onResume() {
        super.onResume()
        handler.post(tick)
    }

    override fun onPause() {
        handler.removeCallbacks(tick)
        super.onPause()
    }

    private fun render(force: Boolean = false) {
        val generation = ServerState.logGeneration()
        if (!force && generation == lastGeneration) return
        lastGeneration = generation
        val lines = ServerState.snapshot()
        logView.text = if (lines.isEmpty()) {
            getString(R.string.logs_empty)
        } else {
            lines.joinToString("\n")
        }
        logView.setTextColor(
            if (lines.isEmpty()) {
                androidx.core.content.ContextCompat.getColor(this, R.color.on_surface_variant)
            } else {
                androidx.core.content.ContextCompat.getColor(this, R.color.code_text)
            }
        )
        countText.text = getString(R.string.log_lines, lines.size)
        if (autoScrollSwitch.isChecked) {
            logScroll.post { logScroll.fullScroll(View.FOCUS_DOWN) }
        }
    }

    companion object {
        private const val TICK_INTERVAL_MS = 500L
    }
}
