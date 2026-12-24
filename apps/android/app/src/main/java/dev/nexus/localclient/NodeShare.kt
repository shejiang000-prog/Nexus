package dev.nexus.localclient

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.net.Uri
import org.json.JSONArray
import org.json.JSONObject

/** Clips Nexus puts out itself; coming back to the app must not offer to import them. */
internal val ownClipLabels = setOf("Nexus 发出的邀请", "Nexus 复制的链接")

// Structured (Clash, sing-box) entries that have a standard share link.
private val linkable = setOf("vless", "vmess", "trojan", "ss", "hy2", "hysteria2")

/** A node as the link other apps import, or null when its settings have no link form. */
internal fun shareLink(node: JSONObject): String? = when (val config = node.opt("config")) {
    is String -> config.trim().takeIf { "://" in it && it.lineSequence().count() == 1 }
    is JSONObject -> node.optString("type").takeIf { it in linkable }?.let { type ->
        runCatching { NodeFormats.link(config, type) }.getOrNull()?.let { it + "#" + Uri.encode(node.optString("name")) }
    }
    else -> null
}

/** Every real node's link, one per line; the entries panels use for notices are left out. */
internal fun shareLinks(nodes: JSONArray): List<String> = (0 until nodes.length()).map(nodes::getJSONObject)
    .filterNot { Usage.isInfo(it.optString("name")) }.mapNotNull(::shareLink)

/** False when the system refuses the clip, which has a size limit of about 1 MB. */
internal fun copyLink(context: Context, text: String): Boolean = runCatching {
    val clip = ClipData.newPlainText("Nexus 复制的链接", text)
    clip.description.extras = android.os.PersistableBundle().apply { putBoolean("android.content.extra.IS_SENSITIVE", true) }
    context.getSystemService(ClipboardManager::class.java).setPrimaryClip(clip)
}.isSuccess

/** The node with the lowest latency among the ones just tested; earlier in the list wins a tie. */
internal fun <T> lowestLatency(tested: List<T>, result: (T) -> ProbeResult?): T? =
    tested.filter { result(it)?.let { r -> r.ok && r.ms >= 0 } == true }.minByOrNull { result(it)!!.ms }
