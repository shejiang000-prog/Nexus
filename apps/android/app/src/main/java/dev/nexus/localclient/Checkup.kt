package dev.nexus.localclient

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.os.SystemClock
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.*
import java.io.IOException
import java.net.InetSocketAddress
import java.net.URL
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import javax.net.ssl.HttpsURLConnection

/** What the checkup found. A null step did not run. */
internal data class CheckupResult(
    val network: Boolean = false, val skew: Long? = null, val dns: Boolean? = null, val reach: Boolean? = null,
    val handshake: Boolean? = null, val latency: Long? = null, val quic: Boolean = false, val udpBlocked: Boolean = false,
    val through: Boolean? = null, val otherVpn: Boolean = false, val unsupported: String? = null,
)

internal enum class Check { OK, WARN, FAIL, TESTING }
internal data class CheckLine(val state: Check, val title: String, val detail: String)

internal object Checkup {
    // Plain HTTP over a raw socket: a clock that is days off fails certificate checks, and only the Date header is read.
    private val clockSites = listOf("www.baidu.com", "www.qq.com", "www.msftconnecttest.com")
    private val udpTypes = setOf("hy2", "hysteria2", "hysteria", "tuic")

    /** Seconds this phone is ahead of the server that sent [headers], taken halfway through the round trip. */
    internal fun skew(headers: String, sentAt: Long, receivedAt: Long): Long? {
        val date = headers.lineSequence().firstOrNull { it.startsWith("date:", true) }?.substringAfter(':')?.trim() ?: return null
        val server = runCatching { ZonedDateTime.parse(date, DateTimeFormatter.RFC_1123_DATE_TIME).toEpochSecond() }.getOrNull() ?: return null
        return Math.round((sentAt + receivedAt) / 2000.0) - server
    }

    private fun clock(network: Network): Pair<Boolean, Long?> {
        var reached = false
        for (host in clockSites) {
            try {
                val address = network.getByName(host)
                network.socketFactory.createSocket().use { socket ->
                    socket.connect(InetSocketAddress(address, 80), 3000)
                    socket.soTimeout = 3000
                    val sent = System.currentTimeMillis()
                    socket.getOutputStream().write("HEAD / HTTP/1.1\r\nHost: $host\r\nConnection: close\r\n\r\n".toByteArray())
                    val bytes = socket.getInputStream().bounded(16384)
                    val received = System.currentTimeMillis()
                    reached = true
                    skew(bytes.toString(Charsets.ISO_8859_1).substringBefore("\r\n\r\n"), sent, received)?.let { return true to it }
                }
            } catch (_: IOException) {
            } catch (_: IllegalArgumentException) {}
        }
        return reached to null
    }

    /** The network to test, and whether it belongs to another app's VPN (the node test then cannot run). */
    private fun physical(context: Context, tunnel: TunnelState): Pair<Network, Boolean>? {
        val cm = context.getSystemService(ConnectivityManager::class.java)
        (tunnel.physical ?: NodeProbe.physical(cm))?.let { return it to false }
        return cm.activeNetwork?.takeIf { !tunnel.active }?.let { it to true }
    }

    /** The node's server name and port, read from the outbound a connection would use. */
    private fun endpoint(node: org.json.JSONObject): Pair<String, Int>? = runCatching {
        val out = CompatEngine.outbound(node)
        out.optJSONObject("shoesClient")?.let { client ->
            return@runCatching out.getString("bootstrap") to client.getString("address").substringAfterLast(':').toInt()
        }
        val settings = out.getJSONObject("settings")
        val server = settings.takeIf { it.has("address") } ?: settings.optJSONArray("vnext")?.optJSONObject(0)
            ?: settings.optJSONArray("servers")?.optJSONObject(0) ?: return@runCatching null
        server.getString("address").removeSurrounding("[", "]") to server.getInt("port")
    }.getOrNull()

    private suspend fun probe(context: Context, row: NodeRow): ProbeResult? {
        var found: ProbeResult? = null
        NodeProbe.run(context, listOf(row)) { _, value -> found = value }
        return found
    }

    private fun through(context: Context): Boolean? {
        val cm = context.getSystemService(ConnectivityManager::class.java)
        val network = cm.activeNetwork ?: return false
        // Only some apps are routed through Nexus, and Nexus is not one of them.
        if (cm.getNetworkCapabilities(network)?.hasTransport(NetworkCapabilities.TRANSPORT_VPN) != true) return null
        return try {
            val c = network.openConnection(URL("https://cp.cloudflare.com/generate_204")) as HttpsURLConnection
            try {
                c.instanceFollowRedirects = false; c.useCaches = false
                c.connectTimeout = 6000; c.readTimeout = 6000
                c.responseCode == 204
            } finally { c.disconnect() }
        } catch (_: IOException) { false }
    }

    suspend fun run(context: Context, tunnel: TunnelState, row: NodeRow?, all: List<NodeRow>): CheckupResult = coroutineScope {
        val (network, otherVpn) = physical(context, tunnel) ?: return@coroutineScope CheckupResult()
        val clock = async(Dispatchers.IO) { clock(network) }
        val through = if (tunnel.vpn && !tunnel.waiting) async(Dispatchers.IO) { through(context) } else null
        var result = CheckupResult(otherVpn = otherVpn)
        if (row != null && !tunnel.active && !otherVpn) withContext(Dispatchers.IO) {
            val (host, port) = endpoint(row.node) ?: run {
                result = result.copy(unsupported = CompatEngine.problem(row.node) ?: "节点参数不完整")
                return@withContext
            }
            val quic = row.type.lowercase() in udpTypes
            result = result.copy(quic = quic)
            val address = runCatching { nodeAddress(network, host) }.getOrNull()
            if (nodeIP(host) == null) result = result.copy(dns = address != null)
            if (address == null) return@withContext
            if (!quic && port in 1..65535) {
                val reached = try {
                    network.socketFactory.createSocket().use { it.connect(InetSocketAddress(address, port), 3000) }; true
                } catch (_: IOException) { false }
                result = result.copy(reach = reached)
                if (!reached) return@withContext
            }
            val tested = runCatching { probe(context, row) }.getOrNull()
            result = result.copy(handshake = tested?.ok == true, latency = tested?.takeIf { it.ok }?.ms)
            if (quic && tested?.ok != true) {
                // A network that drops UDP fails every UDP node. One working TCP node of the same subscription shows that.
                val others = all.filter { it.source.id == row.source.id && it != row && it.type.lowercase() !in udpTypes }.take(3)
                var blocked = false
                if (others.isNotEmpty()) runCatching {
                    NodeProbe.run(context, others) { _, value -> if (value.ok) blocked = true }
                }
                result = result.copy(udpBlocked = blocked)
            }
        }
        val (reached, skew) = clock.await()
        result.copy(network = reached, skew = skew, through = through?.await())
    }

    private fun span(seconds: Long) = if (seconds < 120) "$seconds 秒" else "${Math.round(seconds / 60.0)} 分钟"

    /** Plain-language lines for [r]. [connected] means the VPN is up; [usage] belongs to the chosen subscription node. */
    internal fun lines(r: CheckupResult, node: String?, private: Boolean, usage: Usage?, connected: Boolean,
                       now: Long = System.currentTimeMillis() / 1000): List<CheckLine> = buildList {
        add(if (r.network) CheckLine(Check.OK, "本机网络", "能正常上网")
            else CheckLine(Check.FAIL, "本机网络", "手机上不了网。检查 Wi-Fi 或移动数据，连上后再试。"))
        r.skew?.let { skew ->
            val off = Math.abs(skew)
            add(if (off < 30) CheckLine(Check.OK, "系统时间", "时间准确")
                else CheckLine(if (off < 90) Check.WARN else Check.FAIL, "系统时间",
                    "手机时间" + (if (skew > 0) "快了 " else "慢了 ") + span(off) + "，很多节点会因此连不上。打开系统设置 → 日期和时间，开启「自动设置」。"))
        }
        if (usage != null) {
            add(when {
                usage.expires != null && usage.expires <= now -> CheckLine(Check.FAIL, "订阅", "订阅已经到期。续费后在订阅页更新一下。")
                usage.remaining == 0L -> CheckLine(Check.FAIL, "订阅", "流量用完了。续费或等流量重置后，在订阅页更新一下。")
                else -> CheckLine(Check.OK, "订阅", "正常")
            })
        }
        val title = "节点 · " + (node ?: "")
        when {
            node == null -> add(CheckLine(Check.WARN, "节点", "还没选节点。先添加订阅，或领取朋友的邀请。"))
            connected -> Unit
            r.otherVpn -> add(CheckLine(Check.WARN, title, "另一个 VPN（比如 v2rayNG）正在运行，没法单独检查节点。先关掉它再体检一次。"))
            r.unsupported != null -> add(CheckLine(Check.FAIL, title, "Nexus 用不了这个节点（${r.unsupported}），换一个节点试试。"))
            private -> add(CheckLine(Check.WARN, title, "私人节点要连上之后才能检查。"))
            r.dns == false -> add(CheckLine(Check.FAIL, title, "节点的域名解析不了。先更新订阅；还不行就换个网络（比如切到移动数据）试试。"))
            r.reach == false -> add(CheckLine(Check.FAIL, title, "连不上节点的服务器。这个节点可能挂了或 IP 被封了，换一个节点试试。"))
            r.handshake == false -> add(CheckLine(Check.FAIL, title, when {
                r.udpBlocked -> "现在的网络封了 UDP，Hysteria2 这类节点用不了。换一个 VLESS、Trojan 之类的节点就行。"
                r.quic -> "节点没有回应。可能节点挂了，或者这个网络限制了 UDP。换一个节点试试。"
                else -> "能连上服务器，但走不通。先更新订阅；还不行多半是这条线路被干扰了，换一个节点。"
            }))
            r.handshake == true -> add(CheckLine(if ((r.latency ?: 0) > 2000) Check.WARN else Check.OK, title,
                "真连成功 · ${r.latency} ms" + if ((r.latency ?: 0) > 2000) "，有点慢" else ""))
        }
        if (connected) add(when (r.through) {
            true -> CheckLine(Check.OK, "通过 Nexus 打开网页", "能正常打开")
            false -> CheckLine(Check.FAIL, "通过 Nexus 打开网页", "已经连上，但网页打不开。断开后重连一次，还不行就换个节点。")
            null -> CheckLine(Check.WARN, "通过 Nexus 打开网页", "现在只有选中的应用走 Nexus，没法在 Nexus 里检查。")
        })
    }

    internal fun report(lines: List<CheckLine>) = "【一键体检】\n" + lines.joinToString("\n") {
        (when (it.state) { Check.OK -> "✓"; Check.WARN -> "!"; else -> "✗" }) + " " + it.title + "：" + it.detail
    }
}

@Composable
internal fun CheckupScreen(tunnel: TunnelState, row: NodeRow?, all: List<NodeRow>, privateNode: String?, report: (String) -> Unit) {
    val context = LocalContext.current
    val c = MaterialTheme.colorScheme
    val scope = rememberCoroutineScope()
    val node = privateNode ?: row?.title
    val connected = tunnel.vpn && !tunnel.waiting
    var lines by remember { mutableStateOf(emptyList<CheckLine>()) }
    var running by remember { mutableStateOf(false) }
    fun start() {
        if (running) return
        running = true
        lines = buildList {
            add(CheckLine(Check.TESTING, "本机网络", "检查中…"))
            add(CheckLine(Check.TESTING, "系统时间", "检查中…"))
            if (node != null && !connected && privateNode == null) add(CheckLine(Check.TESTING, "节点 · $node", "检查中…"))
            if (connected) add(CheckLine(Check.TESTING, "通过 Nexus 打开网页", "检查中…"))
        }
        scope.launch {
            val result = runCatching { Checkup.run(context, tunnel, row.takeIf { privateNode == null }, all) }.getOrElse { CheckupResult() }
            lines = Checkup.lines(result, node, privateNode != null, row?.source?.allowance?.takeIf { privateNode == null }, connected)
            running = false
        }
    }
    LaunchedEffect(Unit) { start() }
    Column(Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(horizontal = Space.page, vertical = Space.sm),
        verticalArrangement = Arrangement.spacedBy(Space.sm)) {
        Text(if (node != null) "检查这台手机和「$node」" else "检查这台手机的网络", color = c.onSurfaceVariant, fontSize = 13.sp)
        Column {
            lines.forEachIndexed { i, line ->
                val place = when { lines.size == 1 -> GroupPlace.Single; i == 0 -> GroupPlace.First; i == lines.lastIndex -> GroupPlace.Last; else -> GroupPlace.Middle }
                ListRow(line.title, line.detail, place, trailing = { CheckMark(line.state) })
            }
        }
        if (!running && lines.isNotEmpty()) {
            val problems = lines.count { it.state != Check.OK }
            Text(if (problems > 0) "发现 $problems 个问题，按上面的提示处理。" else "全部正常。如果还有网站打不开，可以把结果发给我们。",
                fontWeight = FontWeight.SemiBold, fontSize = 14.sp)
            Row(horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
                SecondaryAction({ report(Checkup.report(lines)) }, Modifier.weight(1f)) { Text("把结果发给我们") }
                PrimaryAction(::start, Modifier.weight(1f)) { Text("再检查一次") }
            }
        }
        if (running) LinearProgressIndicator(Modifier.fillMaxWidth())
    }
}

@Composable
private fun CheckMark(state: Check) {
    if (state == Check.TESTING) { CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp); return }
    val (color, mark) = when (state) {
        Check.OK -> Color(0xFF1F9D6B) to "✓"
        Check.WARN -> Color(0xFFD99A00) to "!"
        else -> MaterialTheme.colorScheme.error to "×"
    }
    Box(Modifier.size(20.dp).background(color, CircleShape), contentAlignment = Alignment.Center) {
        Text(mark, color = Color.White, fontSize = 12.sp, fontWeight = FontWeight.Bold)
    }
}
