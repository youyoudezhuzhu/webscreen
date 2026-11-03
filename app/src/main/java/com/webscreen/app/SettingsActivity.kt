package com.webscreen.app

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.view.View
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import com.google.android.material.appbar.MaterialToolbar
import com.google.android.material.button.MaterialButton
import com.google.android.material.card.MaterialCardView
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.google.android.material.switchmaterial.SwitchMaterial
import com.google.android.material.textfield.TextInputEditText
import com.google.android.material.textfield.TextInputLayout

/**
 * Settings page: port, PIN, auto start, notification permission and the
 * diagnostics export. Kept separate from the home screen so the status page
 * stays a status page (the old single ScrollView mixed everything together).
 */
class SettingsActivity : AppCompatActivity() {

    private lateinit var prefs: Prefs

    private lateinit var portLayout: TextInputLayout
    private lateinit var portInput: TextInputEditText
    private lateinit var pinLayout: TextInputLayout
    private lateinit var pinInput: TextInputEditText
    private lateinit var autoStartSwitch: SwitchMaterial
    private lateinit var authWarnCard: MaterialCardView
    private lateinit var authWarnText: TextView
    private lateinit var notificationStatus: TextView
    private lateinit var requestNotificationButton: MaterialButton
    private lateinit var foregroundInfo: TextView
    private lateinit var aboutText: TextView

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_settings)
        prefs = Prefs(this)

        (findViewById<MaterialToolbar>(R.id.toolbar)).apply {
            setNavigationOnClickListener { finish() }
        }

        portLayout = findViewById(R.id.portLayout)
        portInput = findViewById(R.id.portInput)
        pinLayout = findViewById(R.id.pinLayout)
        pinInput = findViewById(R.id.pinInput)
        autoStartSwitch = findViewById(R.id.autoStartSwitch)
        authWarnCard = findViewById(R.id.authWarnCard)
        authWarnText = findViewById(R.id.authWarnText)
        notificationStatus = findViewById(R.id.notificationStatus)
        requestNotificationButton = findViewById(R.id.requestNotificationButton)
        foregroundInfo = findViewById(R.id.foregroundInfo)
        aboutText = findViewById(R.id.aboutText)

        portInput.setText(prefs.port.toString())
        pinInput.setText(prefs.pin)
        autoStartSwitch.isChecked = prefs.autoStart

        findViewById<MaterialButton>(R.id.saveButton).setOnClickListener { saveSettings() }
        findViewById<MaterialButton>(R.id.exportButton).setOnClickListener {
            Diagnostics.exportAndShare(this, rootStatus = getString(R.string.root_status_home))
        }
        requestNotificationButton.setOnClickListener { requestNotificationPermission() }
    }

    override fun onResume() {
        super.onResume()
        renderAuthWarning()
        renderNotificationState()
        renderForegroundInfo()
        renderAbout()
    }

    // ------------------------------------------------------------------- save

    private fun saveSettings() {
        val port = portInput.text?.toString()?.trim()?.toIntOrNull()
        if (port == null || !Prefs.isValidPort(port)) {
            portLayout.error = getString(R.string.port_invalid, Prefs.MIN_PORT, Prefs.MAX_PORT)
            return
        }
        portLayout.error = null

        val pin = pinInput.text?.toString()?.trim().orEmpty()
        if (pin.isNotEmpty() && !Prefs.isValidPin(pin)) {
            pinLayout.error = getString(R.string.pin_invalid)
            return
        }
        pinLayout.error = null

        val portChanged = prefs.port != port
        val pinChanged = prefs.pin != pin
        prefs.port = port
        prefs.pin = pin
        prefs.autoStart = autoStartSwitch.isChecked

        renderAuthWarning()
        toast(getString(R.string.settings_saved))

        if ((portChanged || pinChanged) && ServerState.state.isUp) {
            MaterialAlertDialogBuilder(this)
                .setTitle(R.string.settings_restart_title)
                .setMessage(R.string.settings_restart_message)
                .setPositiveButton(R.string.settings_restart_now) { _, _ ->
                    ServerState.append("[app] 设置已更改，重启 webscreen 以生效")
                    WebScreenService.restart(this)
                }
                .setNegativeButton(R.string.settings_later, null)
                .show()
        }
    }

    // ----------------------------------------------------------------- render

    private fun renderAuthWarning() {
        val noAuth = prefs.pin.isEmpty()
        authWarnCard.visibility = if (noAuth) View.VISIBLE else View.GONE
        pinLayout.helperText = if (noAuth) {
            getString(R.string.settings_pin_helper_empty)
        } else {
            getString(R.string.settings_pin_helper_set)
        }
        if (noAuth) authWarnText.text = getString(R.string.warning_no_auth)
    }

    private fun renderNotificationState() {
        if (hasNotificationPermission()) {
            notificationStatus.text = getString(R.string.settings_notification_granted)
            requestNotificationButton.visibility = View.GONE
        } else {
            notificationStatus.text = getString(R.string.settings_notification_missing)
            requestNotificationButton.visibility = View.VISIBLE
        }
    }

    private fun renderForegroundInfo() {
        val type = ServerState.foregroundType
        foregroundInfo.text = if (ServerState.state.isUp && type != null) {
            getString(R.string.settings_foreground_type, type)
        } else {
            getString(R.string.settings_foreground_none)
        }
    }

    @Suppress("DEPRECATION")
    private fun renderAbout() {
        val version = try {
            packageManager.getPackageInfo(packageName, 0).versionName ?: "-"
        } catch (t: Throwable) {
            "-"
        }
        val goVersion = ServerState.version ?: "-"
        aboutText.text = getString(
            R.string.settings_about_body,
            version,
            goVersion,
            ServerState.deviceSummary()
        )
    }

    // --------------------------------------------------------- notifications

    private fun hasNotificationPermission(): Boolean {
        if (Build.VERSION.SDK_INT < 33) return true
        return checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) ==
            PackageManager.PERMISSION_GRANTED
    }

    private fun requestNotificationPermission() {
        if (Build.VERSION.SDK_INT < 33) return
        requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQUEST_NOTIFICATIONS)
    }

    override fun onRequestPermissionsResult(
        requestCode: Int,
        permissions: Array<out String>,
        grantResults: IntArray
    ) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        renderNotificationState()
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
        private const val REQUEST_NOTIFICATIONS = 2
    }
}
