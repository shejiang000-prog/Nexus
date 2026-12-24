package dev.nexus.localclient

import android.app.Instrumentation
import android.os.Bundle

/** Links copied from every sample node import again as the same nodes with the same settings. */
internal fun Instrumentation.shareLinksCheck(result: Bundle) {
    val ctx = targetContext
    val store = Subscriptions(ctx)
    val saved = ArrayList<String>()
    try {
        val first = store.import("Nexus-QA-share-a", FormatSamples.clash).also { saved += it.id }
        val rows = sourceRows(listOf(first)).filter { shareLink(it.node) != null }
        val links = shareLinks(first.nodes)
        check(links.size == rows.size && links.size >= 5 && links.all(::linkLine))
        val second = store.import("Nexus-QA-share-b", links.joinToString("\n")).also { saved += it.id }
        check(second.nodes.length() == links.size)
        rows.forEachIndexed { i, row ->
            val copy = second.nodes.getJSONObject(i)
            check(copy.getString("name") == row.node.getString("name")) { "name ${row.title}" }
            check(CompatEngine.outbound(copy).toString() == CompatEngine.outbound(row.node).toString()) { "settings ${row.title}" }
        }
        // Link nodes are copied as they came, and copying them all again changes nothing.
        check(shareLinks(second.nodes) == links)
        check(copyLink(ctx, links.first()))
        result.putString("share-links", "${links.size} of ${first.nodes.length()} sample nodes copied and imported back unchanged")
    } finally { saved.forEach(store::remove) }
}
