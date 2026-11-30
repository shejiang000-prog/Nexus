package dev.nexus.localclient

import androidx.compose.foundation.border

import androidx.compose.ui.draw.clip

import androidx.compose.ui.draw.shadow

import androidx.compose.ui.graphics.Brush

import androidx.compose.ui.graphics.Color

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.clickable
import androidx.compose.foundation.background
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.ui.unit.sp
import androidx.compose.runtime.remember
import androidx.compose.runtime.getValue
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.ui.Alignment
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import java.text.SimpleDateFormat
import java.util.Locale
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import java.util.Date

private fun amount(value: Long?) = value?.let(::bytes) ?: "未提供"
internal fun Usage.traffic() = if (used == null && total == null && remaining == null) "流量未提供"
    else "已用 ${amount(used)} / 总量 ${amount(total)} · 剩余 ${amount(remaining)}"

internal data class HomeCatalog(val sources: List<Subscription>, val rows: List<NodeRow>,
                                val problems: Map<String,String>, val results: Map<String,ProbeResult>, val best: NodeRow?)

/** What a subscription needs the user to know on the connect page, or null when all is well. */
internal fun subscriptionAlert(source: Subscription, store: Subscriptions, now: Long): String? {
    val usage = source.allowance
    val remaining = usage.remaining
    val fraction = usage.total?.takeIf { it > 0 }?.let { total -> remaining?.toDouble()?.div(total) }
    val left = usage.expires?.let { it * 1000 - now }
    return when {
        left != null && left <= 0 -> "${source.label} 已到期"
        remaining != null && (remaining < (1L shl 30) || fraction != null && fraction < 0.1) -> "${source.label} 只剩 ${bytes(remaining)} 流量"
        left != null && left < 7L * 86400000 -> "${source.label} ${(left + 86399999) / 86400000} 天后到期"
        store.appearance.getString("error/" + source.id, null) != null -> "${source.label} 更新失败，节点可能不是最新的"
        else -> null
    }
}

/** The connect page's card for the subscription in use. */
@Composable
internal fun SubscriptionCards(sources: List<Subscription>, store: Subscriptions, now: Long, open: () -> Unit) {
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Space.sm)) {
        for (source in sources) SubscriptionCard(source, store, now, open, hero = true)
    }
}

/**
 * One subscription: what is left, until when, and whether updates work. In the 订阅 list it also
 * shows whether it is the one in use and a menu; on the connect page it is a dark card.
 */
@Composable
internal fun SubscriptionCard(source: Subscription, store: Subscriptions, now: Long, onClick: () -> Unit,
                              selected: Boolean? = null, menu: (@Composable () -> Unit)? = null, hero: Boolean = false) {
    val theme = MaterialTheme.colorScheme
    val p = palette
    val ink = if (hero) Color.White else theme.onSurface
    val soft = if (hero) Color.White.copy(alpha = .70f) else theme.onSurfaceVariant
    val warn = if (hero) Color(0xFFFFB4A6) else theme.error
    val usage = source.allowance
    val fraction = usage.total?.takeIf { it > 0 }?.let { total -> usage.remaining?.toDouble()?.div(total) }
    val low = usage.remaining != null && (usage.remaining < (1L shl 30) || fraction != null && fraction < 0.1)
    val left = usage.expires?.let { it * 1000 - now }
    val soon = left != null && left < 7L * 86400000
    val failed = store.appearance.getString("error/" + source.id, null) != null
    val edge by androidx.compose.animation.animateColorAsState(
        if (selected == true) p.signal else Color.Transparent, motionTween(Motion.standard), label = "订阅选中边框")
    val interaction = remember { androidx.compose.foundation.interaction.MutableInteractionSource() }
    Box(Modifier.fillMaxWidth().pressScale(interaction, .97f)
        .shadow(if (hero) 16.dp else 8.dp, Shapes.card, ambientColor = p.shadow, spotColor = if (hero) Color(0xFF16253F).copy(alpha = .5f) else p.shadow)
        .background(if (hero) Brush.linearGradient(listOf(Color(0xFF16253F), Color(0xFF2A4C82))) else androidx.compose.ui.graphics.SolidColor(theme.surface), Shapes.card)
        .border(1.5.dp, edge, Shapes.card)
        .clip(Shapes.card)
        .clickable(interaction, androidx.compose.foundation.LocalIndication.current, role = Role.Button, onClick = onClick)) {
        // A faint ring in the corner keeps the dark card from looking flat.
        if (hero) androidx.compose.foundation.Canvas(Modifier.matchParentSize()) {
            drawCircle(Color.White.copy(alpha = .06f), size.height * .9f, androidx.compose.ui.geometry.Offset(size.width * .92f, size.height * .05f))
            drawCircle(Color.White.copy(alpha = .05f), size.height * .55f, androidx.compose.ui.geometry.Offset(size.width * .98f, size.height * .95f))
        }
        Column(Modifier.fillMaxWidth()
            .padding(start = Space.lg, end = if (menu != null) Space.xs else Space.lg, top = Space.md, bottom = Space.md),
            verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
                if (selected != null) SelectionDot(selected)
                Column(Modifier.weight(1f)) {
                    Text(source.label, style = MaterialTheme.typography.titleSmall.copy(fontSize = if (selected != null) 16.sp else 15.sp),
                        color = if (selected != null) ink else soft, maxLines = 1)
                    if (selected != null) Text("${source.nodeCount()} 个节点", color = soft, style = MaterialTheme.typography.detail)
                }
                if (left != null) Surface(shape = CircleShape, color = if (hero) Color.White.copy(alpha = .14f) else if (soon) p.dangerSoft else theme.surfaceVariant) {
                    Text(if (left <= 0) "已到期" else "${(left + 86399999) / 86400000} 天后到期",
                        Modifier.padding(horizontal = 10.dp, vertical = 3.dp), style = MaterialTheme.typography.labelMedium,
                        color = if (soon) warn else soft)
                }
                menu?.invoke()
            }
            Column(Modifier.padding(end = if (menu != null) Space.md else 0.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                if (usage.remaining != null) Row(verticalAlignment = Alignment.Bottom, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    Text(bytes(usage.remaining), style = numberStyle.copy(fontSize = if (hero) 30.sp else 26.sp, lineHeight = 34.sp),
                        fontWeight = FontWeight.SemiBold, color = if (low) warn else ink)
                    Text(if (usage.total != null) "剩余 / 共 " + bytes(usage.total) else "剩余", Modifier.padding(bottom = 5.dp),
                        color = soft, style = MaterialTheme.typography.detail)
                } else Text(if (left == null) "机场没有提供流量和到期信息" else "机场没有提供流量信息",
                    color = soft, style = MaterialTheme.typography.bodyMedium)
                if (fraction != null) {
                    val shown by animateFloatAsState(fraction.toFloat().coerceIn(0.02f, 1f), motionTween(Motion.emphasized), label = "余量")
                    Box(Modifier.fillMaxWidth().height(6.dp).background(if (hero) Color.White.copy(alpha = .18f) else theme.surfaceVariant, CircleShape)) {
                        Box(Modifier.fillMaxWidth(shown).fillMaxHeight().background(
                            if (low) Brush.linearGradient(listOf(warn, warn)) else Brush.linearGradient(listOf(Color(0xFF5B8CFF), p.signalDeep)), CircleShape))
                    }
                }
                if (usage.expires != null) Text("到期时间 " + SimpleDateFormat("yyyy-MM-dd", Locale.ROOT).format(Date(usage.expires * 1000)),
                    color = if (soon) warn else soft, style = MaterialTheme.typography.detail)
                if (failed) Text("更新失败，节点可能不是最新的", color = warn, style = MaterialTheme.typography.detail)
            }
        }
    }
}

/** Real nodes only; providers also list traffic and expiry as fake nodes. */
internal fun Subscription.nodeCount() = (0 until nodes.length()).count { !Usage.isInfo(nodes.getJSONObject(it).optString("name")) }
