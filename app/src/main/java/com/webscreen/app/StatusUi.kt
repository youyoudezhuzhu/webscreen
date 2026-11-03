package com.webscreen.app

import android.content.Context
import androidx.annotation.ColorRes

/** Maps the lifecycle state to user-facing text/colors. UI only, no logic. */
object StatusUi {

    fun label(context: Context, state: ServiceState): String = context.getString(when (state) {
        ServiceState.STOPPED -> R.string.state_stopped
        ServiceState.STARTING -> R.string.state_starting
        ServiceState.RUNNING -> R.string.state_running
        ServiceState.DEGRADED -> R.string.state_degraded
        ServiceState.RECOVERING -> R.string.state_recovering
        ServiceState.STOPPING -> R.string.state_stopping
        ServiceState.ERROR -> R.string.state_error
    })

    @ColorRes
    fun colorRes(state: ServiceState): Int = when (state) {
        ServiceState.RUNNING -> R.color.status_ok
        ServiceState.DEGRADED -> R.color.status_warn
        ServiceState.STARTING, ServiceState.RECOVERING, ServiceState.STOPPING -> R.color.status_busy
        ServiceState.ERROR -> R.color.status_error
        ServiceState.STOPPED -> R.color.status_idle
    }

    fun hint(context: Context, state: ServiceState, detail: String?): String {
        if (!detail.isNullOrBlank()) return detail
        return context.getString(when (state) {
            ServiceState.STOPPED -> R.string.hint_stopped
            ServiceState.STARTING -> R.string.hint_starting
            ServiceState.RUNNING -> R.string.hint_running
            ServiceState.DEGRADED -> R.string.hint_degraded
            ServiceState.RECOVERING -> R.string.hint_recovering
            ServiceState.STOPPING -> R.string.hint_stopping
            ServiceState.ERROR -> R.string.hint_error
        })
    }
}
