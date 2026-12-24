package dev.nexus.localclient

import android.content.Intent
import android.net.VpnService
import android.app.Activity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.*
import androidx.compose.animation.*
import androidx.compose.animation.core.Spring
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.animation.core.animateFloat
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.foundation.horizontalScroll
import androidx.compose.ui.unit.sp
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.clickable
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.detectDragGesturesAfterLongPress
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.contentDescription
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.Job
import android.net.ConnectivityManager
import android.net.Network
import java.text.DateFormat
import java.util.Date
import org.json.JSONObject

internal data class NodeRow(val source: Subscription, val index: Int, val node: JSONObject) {
    val type get() = node.getString("type")
    /** What the list shows for the protocol; a panel's V2 line reads as its dedicated line. */
    val typeLabel get() = if (type == V2_LINE) "Nexus 专线" else type.uppercase()
    val region by lazy {
        val data = node.optJSONObject("config")
        data?.optString("country")?.takeIf { it.isNotBlank() }?.take(32)
            ?: regionFromName(node.getString("name"))
            ?: Regex("[\\x{1F1E6}-\\x{1F1FF}]{2}").find(node.getString("name"))?.value ?: "未提供"
    }
    /** Name without leading flag emoji; the region badge already shows where the node is. */
    val title by lazy { displayName(node.getString("name")) }
    val favorite by lazy { nodeKey(source.id,node) }
}

// Providers often put a misleading flag on Taiwan, Hong Kong and Macau nodes, so the written
// place name wins over the flag emoji.
private val placeCodes = listOf(
    "台湾" to "TW", "臺灣" to "TW", "香港" to "HK", "澳门" to "MO", "日本" to "JP", "东京" to "JP", "大阪" to "JP",
    "韩国" to "KR", "首尔" to "KR", "新加坡" to "SG", "狮城" to "SG", "美国" to "US", "洛杉矶" to "US", "纽约" to "US",
    "硅谷" to "US", "西雅图" to "US", "英国" to "GB", "伦敦" to "GB", "德国" to "DE", "法兰克福" to "DE", "法国" to "FR",
    "荷兰" to "NL", "加拿大" to "CA", "澳大利亚" to "AU", "澳洲" to "AU", "俄罗斯" to "RU", "印度" to "IN", "土耳其" to "TR",
    "马来西亚" to "MY", "泰国" to "TH", "越南" to "VN", "菲律宾" to "PH", "印尼" to "ID", "印度尼西亚" to "ID",
    "巴西" to "BR", "阿根廷" to "AR", "意大利" to "IT", "西班牙" to "ES", "瑞士" to "CH", "瑞典" to "SE", "爱尔兰" to "IE",
    "以色列" to "IL", "阿联酋" to "AE", "迪拜" to "AE", "南非" to "ZA", "墨西哥" to "MX", "新西兰" to "NZ", "回国" to "CN", "中国" to "CN")
internal fun regionFromName(name: String): String? = placeCodes.firstOrNull { name.contains(it.first) }?.second
internal fun displayName(name: String): String =
    name.replace(Regex("^(?:[\\x{1F1E6}-\\x{1F1FF}]{2}|\\x{1F3F4}[\\x{E0061}-\\x{E007F}]+|[\\s|·_-])+"), "").ifBlank { name }

/** Binary units, as panels count them: 1288490188800 bytes is 1200 GB on the provider's page. */
internal fun bytes(n: Long): String = when {
    n >= 100L shl 30 -> String.format(java.util.Locale.ROOT, "%.0f GB", n / 1073741824.0)
    n >= 1L shl 30 -> String.format(java.util.Locale.ROOT, "%.1f GB", n / 1073741824.0)
    else -> String.format(java.util.Locale.ROOT, "%.0f MB", n / 1048576.0)
}

internal fun rankedNodes(context: android.content.Context, rows: List<NodeRow>, problems: Map<String,String>? = null,
                         initialChoice: Boolean = false): List<NodeRow> {
    val store = Subscriptions(context)
    val quality = NodeQuality(context, TunnelService.state.value.physical ?: NodeProbe.physical(context.getSystemService(ConnectivityManager::class.java)))
    // Only the initial choice may include a V2 device. Switching to its app
    // allowlist requires a new TUN, so keep it out of live Xray alternates.
    return rows.filter { row ->
        row.type in CompatEngine.types || (initialChoice && row.type == V2_LINE &&
            row.node.optString("v2").let { key -> key.startsWith("v2s:") && runCatching { V2Devices.get(context,key) }.getOrNull() != null })
    }.filter { store.appearance.getBoolean("auto/"+it.source.id,true) &&
        it.source.hasAllowance() && quality.lastProbe(it.favorite)?.let { p -> !p.ok && p.recent(3600000) } != true && (if(problems==null) CompatEngine.problem(it.node)==null else it.favorite !in problems) }.sortedWith(compareByDescending<NodeRow> { store.appearance.getBoolean("pin/"+it.source.id,false) }
            .thenByDescending { quality.score(it.favorite) })
}

internal fun fastestNode(context: android.content.Context, rows: List<NodeRow>, problems: Map<String,String>? = null): NodeRow? {
    val eligible=rankedNodes(context,rows,problems,initialChoice=true)
    val physical=TunnelService.state.value.physical ?: NodeProbe.physical(context.getSystemService(ConnectivityManager::class.java))
    val quality=NodeQuality(context,physical)
    return eligible.mapNotNull { row ->
        val probe = quality.lastProbe(row.favorite) ?: return@mapNotNull null
        recommendationCost(probe,quality.score(row.favorite))?.let { row to it }
    }.minByOrNull { it.second }?.first ?: eligible.firstOrNull()
}

internal fun subscriptionRequest(context: android.content.Context, row: NodeRow, allRows: List<NodeRow>,
                                dns: String, smart: Boolean): Intent {
    val request = Intent(context,TunnelService::class.java).setAction("subscription")
        .putExtra("source",row.source.id).putExtra("updated",row.source.updated).putExtra("index",row.index).putExtra("dns",dns)
        .putExtra("node-key",row.favorite)
    if (smart) {
        val candidates = rankedNodes(context,allRows).filter { it.favorite != row.favorite }.take(7)
        val refs = org.json.JSONArray()
        candidates.forEach { refs.put(JSONObject().put("source",it.source.id).put("updated",it.source.updated).put("index",it.index)) }
        request.putExtra("alternates",refs.toString())
    }
    return request
}

internal fun sourceRows(sources: List<Subscription>) = sources.flatMap { source ->
    (0 until source.nodes.length()).map { NodeRow(source,it,source.nodes.getJSONObject(it)) }
}

internal fun nodeProblems(rows: List<NodeRow>) = rows.mapNotNull { row ->
    CompatEngine.problem(row.node)?.let { row.favorite to it }
}.toMap()

@Composable
internal fun rememberDefaultPhysical(connectivity: ConnectivityManager): Network? {
    var physical by remember { mutableStateOf(NodeProbe.physical(connectivity)) }
    DisposableEffect(connectivity) {
        val callback = object : ConnectivityManager.NetworkCallback() {
            override fun onCapabilitiesChanged(network: Network, caps: android.net.NetworkCapabilities) { physical = NodeProbe.physical(connectivity) }
            override fun onLost(network: Network) { physical = NodeProbe.physical(connectivity) }
        }
        connectivity.registerDefaultNetworkCallback(callback)
        onDispose { connectivity.unregisterNetworkCallback(callback) }
    }
    return physical
}

@Composable
internal fun SubscriptionScreen(bypass: Boolean, automatic:Boolean=false, onAutomatic:(Boolean,List<NodeRow>)->Unit={_,_->}, addInitially: Boolean = false, manageSource: String? = null, onManageOpened: () -> Unit = {}, onInvite: () -> Unit, onV2Link:(String)->Boolean={false}, onSelected: (NodeRow) -> Unit = {}, onImported: () -> Unit = {}, onPick: (NodeRow,List<NodeRow>) -> Unit = { _,_ -> }, onFastest: (NodeRow,List<NodeRow>) -> Unit = onPick, onServer: (() -> Unit)? = null, picker: String? = null, home: @Composable (List<NodeRow>) -> Unit) {
    val context = LocalContext.current
    val store = remember { Subscriptions(context) }
    val scope = rememberCoroutineScope()
    val scroll = androidx.compose.foundation.lazy.rememberLazyListState()
    var sources by remember { mutableStateOf(emptyList<Subscription>()) }
    var showSources by remember { mutableStateOf(manageSource!=null) }
    var tools by remember { mutableStateOf(false) }
    var selected by remember { mutableStateOf<String?>(picker) }
    var search by remember { mutableStateOf("") }
    var menu by remember { mutableStateOf(false) }
    var adding by remember { mutableStateOf(addInitially) }
    var manualInput by remember(adding) { mutableStateOf(false) }
    var deleting by remember { mutableStateOf<Subscription?>(null) }
    var input by remember { mutableStateOf("") }
    var label by remember { mutableStateOf("") }
    var exporting by remember { mutableStateOf<Subscription?>(null) }
    var exportConsent by remember { mutableStateOf(false) }
    var editSource by remember { mutableStateOf<Subscription?>(null) }
    var busy by remember { mutableStateOf(false) }
    var message by remember { mutableStateOf("") }
    var errorMessage by remember { mutableStateOf("") }
    val prefs = remember { context.getSharedPreferences("node-favorites",0) }
    var favorites by remember { mutableStateOf(prefs.getStringSet("items",emptySet()).orEmpty().toSet()) }
    var favoritesOnly by remember { mutableStateOf(false) }
    var protocol by remember { mutableStateOf("") }
    var region by remember { mutableStateOf("") }
    var sort by remember { mutableStateOf("默认") }
    var filterMenu by remember { mutableStateOf("") }
    var detail by remember { mutableStateOf<NodeRow?>(null) }
    var probeJob by remember { mutableStateOf<Job?>(null) }
    var tested by remember { mutableIntStateOf(0) }
    // Nodes in the running batch that have not reported yet; their rows show "测试中".
    var probing by remember { mutableStateOf(emptySet<String>()) }
    var measuring by remember { mutableStateOf(false) }
    val local = remember { context.getSharedPreferences("local",0) }
    var total by remember { mutableIntStateOf(0) }
    var chosen by remember { mutableStateOf<NodeRow?>(null) }
    var dns by remember { mutableStateOf("1.1.1.1") }
    var smart by remember { mutableStateOf(false) }
    val allRows = remember(sources) { sourceRows(sources) }
    // Reasons a node cannot be used, keyed by NodeRow.favorite. Conversion runs off the main thread.
    var problems by remember(allRows) { mutableStateOf<Map<String,String>?>(null) }
    LaunchedEffect(allRows) {
        problems = withContext(Dispatchers.Default) {
            nodeProblems(allRows)
        }
    }
    val tunnel by TunnelService.state.collectAsState()
    val connectivity = context.getSystemService(android.net.ConnectivityManager::class.java)
    val physical=rememberDefaultPhysical(connectivity)
    val quality = remember(tunnel.physical,physical) { NodeQuality(context, tunnel.physical ?: physical) }
    // Stored results load once per list and network, off the main thread; a running batch adds only
    // the node that just finished, so large subscriptions do not reread every node per result.
    val stored by produceState(emptyMap<String,ProbeResult>(),allRows,quality) {
        value = withContext(Dispatchers.IO) { allRows.mapNotNull { row ->
            quality.lastProbe(row.favorite)?.let { row.favorite to it }
        }.toMap() }
    }
    var live by remember(quality) { mutableStateOf(emptyMap<String,ProbeResult>()) }
    val metrics = remember(stored,live) { if (live.isEmpty()) stored else stored + live }
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(Unit) { while (true) { now = System.currentTimeMillis(); kotlinx.coroutines.delay(60000) } }
    var speedResult by remember(tunnel.connectedAt) { mutableStateOf("") }
    fun connect(row: NodeRow) {
        prefs.edit().putLong("recent/"+row.favorite,System.currentTimeMillis()).apply()
        val request = subscriptionRequest(context,row,allRows,dns,smart)
        onSelected(row)
        context.startForegroundService(request)
        chosen = null
        scope.launch { scroll.scrollToItem(0) }
    }
    val consent = rememberLauncherForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
        if (result.resultCode == Activity.RESULT_OK) chosen?.let(::connect) else { message = "VPN 授权已取消"; chosen = null }
    }
    fun update(action: () -> Unit) {
        if (busy) return
        busy = true
        errorMessage = ""
        scope.launch {
            try {
                sources = withContext(Dispatchers.IO) { action(); store.all() }
                message = ""; errorMessage = ""
            } catch (_: Exception) { message = ""; errorMessage = "操作失败，请检查订阅格式、文件大小或 HTTPS 地址。" }
            finally { busy = false }
        }
    }
    var updating by remember { mutableStateOf<String?>(null) }
    fun refreshSource(id: String) {
        if (busy) return
        busy = true; updating = id; message = ""; errorMessage = ""
        scope.launch {
            try {
                val ok = withContext(Dispatchers.IO) { runCatching { SubscriptionRefresh.refresh(store, store.get(id), force = true) }.getOrDefault(false) }
                sources = withContext(Dispatchers.IO) { store.all() }
                val label = sources.firstOrNull { it.id == id }?.label.orEmpty()
                val reason = store.appearance.getString("error/" + id, null)
                if (ok) message = "$label 已更新" else if (reason != null) errorMessage = "更新失败：$reason"
            } finally { busy = false; updating = null }
        }
    }
    val revision by SubscriptionRefresh.revision.collectAsState()
    LaunchedEffect(revision) { sources = withContext(Dispatchers.IO) { store.all() } }
    LaunchedEffect(manageSource) { if (manageSource != null) onManageOpened() }
    val open = rememberLauncherForActivityResult(ActivityResultContracts.OpenMultipleDocuments()) { uris ->
        if (uris.isNotEmpty()) {
            adding = false
            busy = true
            scope.launch {
                val count = withContext(Dispatchers.IO) {
                    uris.take(32).count { uri -> runCatching {
                        val fileName = context.contentResolver.query(uri,arrayOf(android.provider.OpenableColumns.DISPLAY_NAME),null,null,null)
                            ?.use { if (it.moveToFirst()) it.getString(0) else null }
                        val name = if (uris.size==1 && label.isNotBlank()) label else fileName?.take(64) ?: "本地文件"
                        store.import(name,store.readFile(uri))
                    }.isSuccess }
                }
                sources = withContext(Dispatchers.IO) { store.all() }
                val summary = "已导入 $count / ${uris.size} 个文件"
                message = if (count==uris.size) summary else ""
                errorMessage = if (count==uris.size) "" else summary
                busy = false
            }
        }
    }
    fun importAndTest(value: String) {
        adding=false
        // Several lines are a list of nodes, even when the first one is a V2 line.
        if ('\n' !in value.trim() && onV2Link(value.trim())) {input=""; return}
        if (busy) return
        val name=label.trim().ifEmpty { "机场订阅" }
        update {
            val source=store.import(name,value)
            val prefs=context.getSharedPreferences("local",0)
            val current=prefs.getString("simple-node",null)
            if (current == null || current == "auto") {
                val rows=sourceRows(listOf(source))
                val bad=nodeProblems(rows)
                rows.firstOrNull { it.favorite !in bad }?.let { prefs.edit().putString("simple-node",it.favorite).apply() }
            }
            SubscriptionRefresh.testImported(context,source.id)
            android.os.Handler(android.os.Looper.getMainLooper()).post(onImported)
        }
        message="正在添加订阅，马上就好…"
        input=""
    }
    val scan = rememberLauncherForActivityResult(com.journeyapps.barcodescanner.ScanContract()) {
        it.contents?.let { value ->
            if (onV2Link(value)) adding=false else importAndTest(value)
        }
    }
    val export = rememberLauncherForActivityResult(ActivityResultContracts.CreateDocument("application/json")) { uri ->
        val source = exporting
        exporting = null
        if (uri != null && source != null) update {
            val data = JSONObject().put("format","nexus-nodes/1").put("nodes",source.nodes).toString().toByteArray()
            require(data.size <= 524288)
            requireNotNull(context.contentResolver.openOutputStream(uri,"wt")).use { it.write(data) }
        }
    }
    val visible = remember(allRows, selected, search, favoritesOnly, favorites,protocol,region,sort,metrics) {
        val rows = allRows.filter { row ->
            (selected == null || row.source.id == selected) && !Usage.isInfo(row.node.optString("name")) && (!favoritesOnly || row.favorite in favorites) &&
                (protocol.isEmpty() || protocol==row.type) && (region.isEmpty() || region==row.region) &&
                (row.node.getString("name").contains(search,true) || row.node.getString("type").contains(search,true))
        }
        when (sort) {
            "真连延迟" -> rows.sortedBy { metrics[it.favorite]?.takeIf { r -> r.ok }?.ms ?: Long.MAX_VALUE }
            "最近选择" -> rows.sortedByDescending { prefs.getLong("recent/"+it.favorite,0) }
            "收藏优先" -> rows.sortedByDescending { it.favorite in favorites }
            "网络质量" -> rows.sortedByDescending { quality.score(it.favorite) }
            else -> rows
        }
    }
    val eligible = remember(visible,problems) { problems?.let { map -> visible.filter { it.favorite !in map } }.orEmpty() }
    fun measure(batch: List<NodeRow> = eligible, pickFastest: Boolean = false) {
        if (busy || tunnel.active || physical == null || batch.isEmpty()) return
        // The user's test wins over the automatic background one.
        SubscriptionRefresh.stopTests(context)
        busy = true
        tested = 0
        total = batch.size
        message = ""
        errorMessage = ""
        val results = java.util.concurrent.ConcurrentHashMap<String,ProbeResult>()
        probing = batch.mapTo(HashSet()) { it.favorite }
        probeJob = scope.launch {
            try {
                NodeProbe.run(context,batch) { row,value ->
                    results[row.favorite] = value
                    scope.launch(Dispatchers.Main.immediate) { tested++; live = live + (row.favorite to value); probing = probing - row.favorite }
                }
                // Connected meanwhile (from the tile, say): picking now would switch the live connection.
                if (pickFastest && !TunnelService.state.value.active) {
                    val best = lowestLatency(batch) { results[it.favorite] }
                    if (best == null) errorMessage = "节点都没测通，没有更换节点"
                    else { onFastest(best, allRows); message = "已选延迟最低的：${best.title} · ${results[best.favorite]?.ms} ms" }
                }
            } catch (e: kotlinx.coroutines.CancellationException) { message = "测试已停止"; throw e }
            catch (e: Exception) {
                android.util.Log.w("NodeProbe", "test failed", e)
                errorMessage = "测速没能完成，请检查网络后重试"
            }
            finally { busy = false; probeJob = null; probing = emptySet() }
        }
    }
    val theme = MaterialTheme.colorScheme
    val motion = LocalMotion.current
    // One read per composition instead of one per row.
    val chosenNode = local.getString("simple-node",null)
    val activeSource = allRows.firstOrNull { it.favorite == chosenNode }?.source?.id
    fun pickSource(source: Subscription) {
        if (busy) return
        val usable = allRows.filter { it.source.id == source.id && problems?.containsKey(it.favorite) != true }
        val remembered = local.getString("node-of/" + source.id, null)
        val row = usable.firstOrNull { it.favorite == remembered } ?: usable.firstOrNull()
        if (row == null) { errorMessage = "这个订阅里没有能用的节点"; return }
        onPick(row, allRows)
    }
    LazyColumn(Modifier.fillMaxSize().padding(horizontal = Space.page),
        state = scroll, contentPadding = PaddingValues(top = Space.xs, bottom = Space.lg)) {
        item { Column(Modifier.fillMaxWidth().padding(bottom = Space.sm), verticalArrangement = Arrangement.spacedBy(Space.sm)) {
            if (picker == null) Row(Modifier.fillMaxWidth(), verticalAlignment = androidx.compose.ui.Alignment.CenterVertically) {
                Text(if(sources.isEmpty()) "暂无订阅" else "${sources.size} 个订阅 · 点一下切换",Modifier.weight(1f),
                    color=theme.onSurfaceVariant,style=MaterialTheme.typography.bodyMedium)
                CompactAction(enabled = !busy, onClick = { input = ""; label = ""; adding = true }) { Text("添加订阅") }
            } else Row(Modifier.fillMaxWidth(), verticalAlignment = androidx.compose.ui.Alignment.Bottom, horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
                Text(sources.firstOrNull { it.id == picker }?.label ?: "节点", style = MaterialTheme.typography.headlineMedium, maxLines = 1,
                    modifier = Modifier.weight(1f, fill = false))
                Text("${visible.size} 个节点", Modifier.padding(bottom = 4.dp), color = theme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
            }
            // A running batch shows how far it has got; other work shows an indeterminate bar.
            AnimatedVisibility(busy,enter=fadeIn(motionTween(Motion.standard))+expandVertically(motionTween(Motion.standard)),
                exit=fadeOut(motionTween(Motion.standard))+shrinkVertically(motionTween(Motion.standard))) {
                if (probeJob != null && total > 0) {
                    val fraction by animateFloatAsState(tested.toFloat()/total,motionTween(Motion.standard),label="测试进度")
                    LinearProgressIndicator({ fraction },Modifier.fillMaxWidth().height(6.dp),color=signal,trackColor=theme.surfaceVariant,
                        strokeCap=StrokeCap.Round,gapSize=0.dp,drawStopIndicator={})
                } else LinearProgressIndicator(Modifier.fillMaxWidth().height(6.dp),color=signal,trackColor=theme.surfaceVariant,
                    strokeCap=StrokeCap.Round,gapSize=0.dp)
            }
            if (message.isNotEmpty()) Text(message, color = theme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
            if (errorMessage.isNotEmpty()) Text(errorMessage, color = theme.error, style = MaterialTheme.typography.bodyMedium)
            val current = tunnel
            if (picker != null) current.node?.let { node ->
                SecondaryAction(enabled = !busy, onClick = {
                    busy = true
                    measuring = true
                    scope.launch {
                        try {
                            speedResult = withContext(Dispatchers.IO) {
                                val vpn = requireNotNull(connectivity.activeNetwork)
                                require(connectivity.getNetworkCapabilities(vpn)?.hasTransport(android.net.NetworkCapabilities.TRANSPORT_VPN) == true)
                                quality.measure(vpn,node) { TunnelService.state.value.connectedAt == current.connectedAt }
                            }
                        } catch (_: Exception) { speedResult = "测速中断，请检查连接后重试" }
                        finally { busy = false; measuring = false }
                    }
                }) {
                    if (measuring) { CircularProgressIndicator(Modifier.size(16.dp), strokeWidth = 2.dp, color = theme.onSurfaceVariant); Spacer(Modifier.width(Space.sm)) }
                    Text(if (measuring) "正在测量…" else "测当前速度")
                }
                AnimatedContent(speedResult,transitionSpec={ fadeThrough(motion) },label="测速结果") { text ->
                    if (text.isNotEmpty()) Text(text,style=numberStyle.copy(fontSize=15.sp)) else Spacer(Modifier.fillMaxWidth())
                }
            }
            if (sources.isEmpty() && !busy) {
                Spacer(Modifier.height(Space.md))
                Text("添加机场订阅后，在这里选用哪一家。",color=theme.onSurfaceVariant)
            }
        }}
        if(picker != null && sources.isNotEmpty() && !tunnel.active) item { Column(Modifier.fillMaxWidth().padding(bottom = Space.sm), verticalArrangement = Arrangement.spacedBy(Space.sm)) {
            Row(Modifier.fillMaxWidth(), verticalAlignment = androidx.compose.ui.Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
                Text(if (probeJob != null) "已测 $tested / $total" else "测一下就知道哪个快", Modifier.weight(1f),
                    color = theme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
                if (probeJob != null) CompactAction(onClick = { probeJob?.cancel() }, filled = false, icon = null) { Text("停止") }
                else {
                    val ready = physical != null && !busy && eligible.isNotEmpty()
                    CompactAction(enabled = ready, onClick = { measure() }, filled = false, icon = null) { Text("测速") }
                    CompactAction(enabled = ready, onClick = { measure(pickFastest = true) }, filled = false, icon = Glyph.Bolt) { Text("选最快") }
                }
            }
            if (allRows.size > 20) OutlinedTextField(search, { search = it.take(96) }, Modifier.fillMaxWidth(), label = { Text("搜索节点") }, singleLine = true,
                shape = Shapes.control,
                colors = OutlinedTextFieldDefaults.colors(unfocusedBorderColor = theme.outlineVariant, unfocusedContainerColor = theme.background, focusedContainerColor = theme.background))
        }}
        if (picker != null) itemsIndexed(visible,key={_,row->row.favorite}) { index,row ->
            val type=row.type
            val problem=problems?.get(row.favorite)
            val metric=metrics[row.favorite]
            val usable=(type in CompatEngine.types || type==V2_LINE) && problems!=null && problem==null
            val info=listOfNotNull(problem?.let { if(it=="信息") it else "无法使用：$it" },
                SplitRouting.SHOES.takeIf {bypass && type in ShoesEngine.types && usable}).joinToString(" · ")
            val grouped=sort=="默认"
            val starts=grouped && (index==0 || visible[index-1].source.id!=row.source.id)
            val ends=grouped && (index==visible.lastIndex || visible[index+1].source.id!=row.source.id)
            // Sorting, filtering and refreshes move rows to their new place instead of jumping.
            Box(Modifier.animateItem(fadeInSpec=motionTween(Motion.standard),placementSpec=motionSpring(Spring.StiffnessMediumLow,1f),
                fadeOutSpec=motionTween(Motion.quick))) { ListEntrance(index) { Column {
                SignalNode(row.region,row.title,if(grouped) row.typeLabel else row.typeLabel+" · "+row.source.label,
                    metric?.takeIf {it.ok}?.ms,chosenNode==row.favorite,info,{detail=row},
                    if(!busy && usable) ({
                        onPick(row,allRows)
                    }) else null,
                    groupPlace(index,visible.lastIndex,starts,ends),testing=row.favorite in probing,failed=metric?.ok==false)
            } } }
        }
        if (picker == null) items(sources, key = { it.id }) { source ->
            Box(Modifier.padding(bottom = Space.sm).animateItem(fadeInSpec=motionTween(Motion.standard),placementSpec=motionSpring(Spring.StiffnessMediumLow,1f),
                fadeOutSpec=motionTween(Motion.quick))) {
                SubscriptionCard(source, store, now, { pickSource(source) }, selected = source.id == activeSource, menu = {
                    SourceMenu(source.label, busy, updating == source.id,
                        refresh = if (source.url.isNotEmpty()) ({ refreshSource(source.id) }) else null,
                        copySource = if (source.url.isNotEmpty()) ({
                            errorMessage = ""; message = ""
                            if (copyLink(context, source.url)) message = "已复制订阅链接，别发给不信任的人" else errorMessage = "复制失败，请再试一次"
                        }) else null,
                        copyNodes = {
                            errorMessage = ""; message = ""
                            val links = shareLinks(source.nodes)
                            val skipped = allRows.count { it.source.id == source.id && !Usage.isInfo(it.node.optString("name")) } - links.size
                            if (links.isEmpty()) errorMessage = "这些节点没有链接格式，请用「导出文件」"
                            else if (!copyLink(context, links.joinToString("\n"))) errorMessage = "节点太多，复制不下，请用「导出文件」"
                            else message = "已复制 ${links.size} 个节点的链接" + if (skipped > 0) "，另有 $skipped 个没有链接格式" else ""
                        },
                        export = { exporting = source; exportConsent = true }, remove = { deleting = source })
                })
            }
        }
        if (picker == null) item { Column(Modifier.fillMaxWidth().padding(top = Space.sm), verticalArrangement = Arrangement.spacedBy(Space.sm)) { home(allRows) } }
    }
    detail?.let { row -> AlertDialog(onDismissRequest = { detail = null },
        title = { Row(verticalAlignment = androidx.compose.ui.Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
            RegionBadge(row.region)
            Column { Text(row.title, style = MaterialTheme.typography.titleLarge, fontWeight = androidx.compose.ui.text.font.FontWeight.Bold)
                Text(row.typeLabel + " · " + row.source.label, color = MaterialTheme.colorScheme.onSurfaceVariant, fontSize = 14.sp) }
        } },
        text = { Column(Modifier.verticalScroll(rememberScrollState()),verticalArrangement=Arrangement.spacedBy(10.dp)) {
            val theme = MaterialTheme.colorScheme
            val metric = metrics[row.favorite]
            @Composable fun fact(label: String, value: String, color: androidx.compose.ui.graphics.Color = theme.onSurface) =
                Row { Text(label, Modifier.width(76.dp), color = theme.onSurfaceVariant, fontSize = 14.sp); Text(value, color = color, fontSize = 15.sp) }
            fact("地区", row.region)
            fact("真连测试", metric?.label ?: "尚未测试", if (metric == null) theme.onSurfaceVariant else if (metric.ok) theme.primary else signalAmber)
            if (metric != null) {
                fact("测试时间", DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT).format(Date(metric.at)))
                if (metric.detail.isNotBlank()) Text(metric.detail, color = theme.onSurfaceVariant, fontSize = 13.sp, lineHeight = 18.sp)
            }
            problems?.get(row.favorite)?.let { Text("无法使用：$it", color = theme.error, fontSize = 14.sp) }
            shareLink(row.node)?.let { link ->
                var copied by remember(row.favorite) { mutableStateOf("复制链接") }
                CompactAction(onClick = { copied = if (copyLink(context, link)) "已复制" else "复制失败" }, filled = false, icon = null) { Text(copied) }
            }
        } },
        confirmButton = {
            if(problems!=null && problems?.get(row.favorite)==null) PrimaryAction({
                detail=null
                onPick(row,allRows)
            }) { Text("设为当前节点") }
        },dismissButton={SecondaryAction({detail=null}) {Text("关闭")}}) }
    if (adding) AddNodeSheet(manualInput, errorMessage, input, label,
        onInput = { input = it.take(524288) }, onLabel = { label = it.take(64) },
        paste = {
            val clipboard=context.getSystemService(android.content.ClipboardManager::class.java)
            val clip=clipboard.primaryClip?.takeIf { it.itemCount==1 }?.getItemAt(0)?.text?.toString()?.trim()
            if(clip!=null && '\n' !in clip && onV2Link(clip)) { adding=false;input="" }
            else if(clip!=null && (clip.startsWith("https://") && clip.length<=8192 || clip.lineSequence().all(::linkLine))) importAndTest(clip)
            else errorMessage="剪贴板里没有订阅链接，可以先复制，或者手动输入"
        },
        scan = { scan.launch(com.journeyapps.barcodescanner.ScanOptions().setDesiredBarcodeFormats("QR_CODE").setOrientationLocked(false).setBeepEnabled(false).setPrompt("扫描节点或邀请二维码")) },
        file = { open.launch(arrayOf("*/*")) },
        manual = { manualInput = true; errorMessage = "" },
        submit = { importAndTest(input) },
        invite = { adding=false;onInvite() },
        server = onServer?.let { go -> { adding = false; input = ""; errorMessage = ""; go() } },
        close = { adding = false; input = ""; errorMessage = "" })
    if (exportConsent) AlertDialog(onDismissRequest = { exportConsent = false; exporting = null },
        title = { Text("导出节点连接凭据？") },text = { Text("所选文件将包含明文节点凭据。请保存到受信任的位置。") },
        confirmButton = { PrimaryAction(onClick = { exportConsent = false; export.launch("nexus-nodes.json") }) { Text("选择保存位置") } },
        dismissButton = { SecondaryAction(onClick = { exportConsent = false; exporting = null }) { Text("取消") } })
    deleting?.let { source -> AlertDialog(onDismissRequest = { deleting = null }, title = { Text("删除“${source.label}”？") },
        text = { Text("将移除这个来源及其节点。") }, confirmButton = { PrimaryAction(onClick = {
            update { store.remove(source.id) }; if (selected == source.id) selected = null; deleting = null
        }) { Text("删除") } }, dismissButton = { SecondaryAction(onClick = { deleting = null }) { Text("取消") } }) }
}

/** A subscription's update button, which spins while it runs, and its ⋯ menu: copy, export, delete. */
@Composable
private fun SourceMenu(label: String, busy: Boolean, updating: Boolean, refresh: (() -> Unit)?, copySource: (() -> Unit)?, copyNodes: () -> Unit,
                       export: () -> Unit, remove: () -> Unit) {
    val theme = MaterialTheme.colorScheme
    var menu by remember { mutableStateOf(false) }
    if (refresh != null) {
        val spin = androidx.compose.animation.core.rememberInfiniteTransition(label = "更新订阅")
        val turn by spin.animateFloat(0f, 360f, androidx.compose.animation.core.infiniteRepeatable(
            androidx.compose.animation.core.tween(900, easing = androidx.compose.animation.core.LinearEasing)), label = "旋转")
        IconButton(refresh, enabled = !busy, modifier = Modifier.semantics { contentDescription = "更新$label" }) {
            GlyphIcon(Glyph.Refresh, Modifier.graphicsLayer { rotationZ = if (updating) turn else 0f }, size = 20.dp,
                tint = if (updating) palette.signal else theme.onSurfaceVariant)
        }
    }
    Box {
        IconButton({ menu = true }, enabled = !busy, modifier = Modifier.semantics { contentDescription = "管理$label" }) {
            Text("⋯", style = MaterialTheme.typography.titleLarge, color = theme.onSurfaceVariant)
        }
        DropdownMenu(expanded = menu, onDismissRequest = { menu = false }, shape = Shapes.control) {
            if (copySource != null) DropdownMenuItem(text = { Text("复制订阅链接") }, onClick = { menu = false; copySource() })
            DropdownMenuItem(text = { Text("复制节点链接") }, onClick = { menu = false; copyNodes() })
            DropdownMenuItem(text = { Text("导出文件") }, onClick = { menu = false; export() })
            DropdownMenuItem(text = { Text("删除", color = theme.error) }, onClick = { menu = false; remove() })
        }
    }
}

/** The connect page's node list for the subscription in use. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun NodePickerSheet(source: String, bypass: Boolean, close: () -> Unit, onFastest: (NodeRow, List<NodeRow>) -> Unit, onPick: (NodeRow, List<NodeRow>) -> Unit) {
    ModalBottomSheet(onDismissRequest = close, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
        shape = Shapes.sheet, containerColor = MaterialTheme.colorScheme.background) {
        Box(Modifier.fillMaxHeight(.86f)) {
            SubscriptionScreen(bypass, onInvite = {}, picker = source, onPick = onPick, onFastest = onFastest) { }
        }
    }
}

/** 添加节点: a short list of ways in, like the welcome page; manual entry opens in place. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun AddNodeSheet(typing: Boolean, error: String, input: String, label: String,
                         onInput: (String) -> Unit, onLabel: (String) -> Unit,
                         paste: () -> Unit, scan: () -> Unit, file: () -> Unit, manual: () -> Unit,
                         submit: () -> Unit, invite: () -> Unit, server: (() -> Unit)?, close: () -> Unit) {
    val theme = MaterialTheme.colorScheme
    ModalBottomSheet(onDismissRequest = close, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
        shape = Shapes.sheet, containerColor = theme.background) {
        Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).imePadding()
            .padding(start = Space.xl, end = Space.xl, bottom = Space.lg), verticalArrangement = Arrangement.spacedBy(Space.sm)) {
            Text("添加订阅", style = MaterialTheme.typography.headlineMedium)
            Text("机场订阅、节点链接、二维码都可以", color = theme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
            Spacer(Modifier.height(Space.xs))
            if (error.isNotBlank()) Notice(error, true)
            AddChoice(Glyph.Paste, "粘贴链接", "已经复制了订阅链接，点这里", true, paste)
            AddChoice(Glyph.Scan, "扫二维码", "用相机扫订阅或节点二维码", false, scan)
            AddChoice(Glyph.File, "从文件导入", "选配置文件或二维码截图", false, file)
            if (!typing) AddChoice(Glyph.Edit, "手动输入", "把链接粘贴进输入框", false, manual)
            else NexusCard { Column(Modifier.padding(Space.lg), verticalArrangement = Arrangement.spacedBy(Space.sm)) {
                OutlinedTextField(input, onInput, Modifier.fillMaxWidth(), singleLine = true, shape = Shapes.control,
                    visualTransformation = PasswordVisualTransformation(), label = { Text("订阅或节点链接") })
                OutlinedTextField(label, onLabel, Modifier.fillMaxWidth(), singleLine = true, shape = Shapes.control,
                    label = { Text("起个名字（可选）") })
                PrimaryAction(submit, Modifier.fillMaxWidth(), enabled = input.isNotBlank()) { Text("导入") }
            } }
            if (server != null) AddChoice(Glyph.Server, "用自己的服务器搭", "有一台海外 VPS，填 IP 和密码就行", false, server)
            TextButton(invite, Modifier.align(androidx.compose.ui.Alignment.CenterHorizontally)) {
                Text("收到了设备邀请？", color = theme.onSurfaceVariant)
            }
        }
    }
}

@Composable
private fun AddChoice(glyph: Glyph, title: String, detail: String, lead: Boolean, click: () -> Unit) {
    val theme = MaterialTheme.colorScheme
    NexusCard(onClick = click) {
        Row(Modifier.fillMaxWidth().padding(Space.md), verticalAlignment = androidx.compose.ui.Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Space.md)) {
            Box(Modifier.size(44.dp).background(if (lead) palette.signal else palette.signalSoft, androidx.compose.foundation.shape.CircleShape),
                contentAlignment = androidx.compose.ui.Alignment.Center) {
                GlyphIcon(glyph, size = 20.dp, tint = if (lead) palette.onSignal else theme.primary)
            }
            Column(Modifier.weight(1f)) {
                Text(title, style = MaterialTheme.typography.titleSmall.copy(fontSize = 16.sp))
                Text(detail, color = theme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
            }
            GlyphIcon(Glyph.Chevron, size = 18.dp, tint = theme.outline)
        }
    }
}
