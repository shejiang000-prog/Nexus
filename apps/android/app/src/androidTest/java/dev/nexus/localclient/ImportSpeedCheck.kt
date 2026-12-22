package dev.nexus.localclient

import android.app.Instrumentation
import android.os.Bundle
import android.os.SystemClock
import java.io.File

/**
 * Imports a subscription of V2 lines whose nodes are run by the caller. The fixture file lists the
 * invitations; one of its nodes never answers, so the import must be saved without it.
 */
internal fun Instrumentation.importSpeedCheck(result: Bundle) {
    val ctx = targetContext
    val lines = File(ctx.noBackupFilesDir, "import-lines.txt").readText().trim()
    val total = lines.lines().size
    val store = Subscriptions(ctx) { lines to "" }
    val label = "Nexus-QA-speed"
    fun ready(s: Subscription) = (0 until s.nodes.length()).count { s.nodes.getJSONObject(it).has("v2") }
    var saved: Subscription? = null
    try {
        val began = SystemClock.elapsedRealtime()
        saved = store.import(label, "https://panel.invalid/sub")
        val took = SystemClock.elapsedRealtime() - began
        result.putString("import", "$took ms, ${ready(saved)} of $total lines ready")
        check(saved.nodes.length() == total)
        // A second import of the same lines finds the same devices.
        val again = SystemClock.elapsedRealtime()
        saved = store.import(label, "https://panel.invalid/sub", saved)
        result.putString("update", "${SystemClock.elapsedRealtime() - again} ms, ${ready(saved)} of $total lines ready")
        // Slow lines are filled in after saving, without moving the subscription's update time.
        val updated = saved.updated
        val end = SystemClock.elapsedRealtime() + 15000
        while (SystemClock.elapsedRealtime() < end && ready(store.get(saved.id)) < total) SystemClock.sleep(200)
        val last = store.get(saved.id)
        result.putString("late", "${ready(last)} of $total lines ready")
        check(last.updated == updated && last.nodes.length() == total)
    } finally {
        saved?.let { s ->
            val last = store.get(s.id)
            store.remove(s.id)
            for (i in 0 until last.nodes.length()) last.nodes.getJSONObject(i).optString("v2").takeIf { it.isNotEmpty() }?.let { V2Devices.remove(ctx, it) }
        }
    }
}
