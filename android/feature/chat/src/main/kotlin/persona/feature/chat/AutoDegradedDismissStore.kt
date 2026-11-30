package persona.feature.chat

import android.content.Context
import persona.core.contracts.SessionKey

internal const val AUTO_DEGRADED_DISMISSED_KEPT = 200
internal const val AUTO_DEGRADED_DISMISSED_MAX = 300
internal const val AUTO_DEGRADED_DISMISSED_PREFS = "auto_degraded_dismissed"

/**
 * Which sessions had their Auto-mode degradation banner dismissed on this device: once dismissed for a [SessionKey],
 * switching chats, recreating the page, or restarting the app keeps the banner hidden.
 */
internal class AutoDegradedDismissStore(context: Context) {
    private val prefs = context.applicationContext.getSharedPreferences(AUTO_DEGRADED_DISMISSED_PREFS, Context.MODE_PRIVATE)

    fun isDismissed(session: SessionKey): Boolean = prefs.contains(session.path)

    fun dismiss(session: SessionKey, now: Long = System.currentTimeMillis()) {
        val stored = prefs.all.mapNotNull { (key, value) -> (value as? Long)?.let { key to it } }.toMap() + (session.path to now)
        val kept = keptAutoDegradedDismissals(stored)
        prefs.edit().apply {
            if (kept.size < stored.size) clear()
            kept.forEach { (key, value) -> putLong(key, value) }
        }.apply()
    }
}

/** Past [AUTO_DEGRADED_DISMISSED_MAX] sessions, keeps the [AUTO_DEGRADED_DISMISSED_KEPT] dismissed most recently. */
internal fun keptAutoDegradedDismissals(stored: Map<String, Long>): Map<String, Long> =
    if (stored.size <= AUTO_DEGRADED_DISMISSED_MAX) stored
    else stored.entries.sortedByDescending { it.value }
        .take(AUTO_DEGRADED_DISMISSED_KEPT)
        .associate { it.key to it.value }
