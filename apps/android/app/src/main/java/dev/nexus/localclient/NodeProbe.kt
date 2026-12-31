package dev.nexus.localclient

import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.ParcelFileDescriptor
import android.os.SystemClock
import com.shoesproxy.ShoesNative
import kotlinx.coroutines.*
import org.json.JSONArray
import org.json.JSONObject
import java.io.DataInputStream
import java.io.IOException
import java.net.*
import java.util.UUID
import java.util.concurrent.atomic.AtomicInteger
import javax.net.ssl.*

internal data class ProbeResult(val ms: Long, val reason: String, val detail: String, val at: Long = System.currentTimeMillis()) {
    val ok get() = reason.isEmpty()
    val label get() = if (ok) "真连 $ms ms" else "真连失败：$reason"
    fun recent(window: Long, now: Long = System.currentTimeMillis()) = now-at in 0 until window
}

internal data class ProbeSite(val host: String, val path: String, val expected: Int)

/** First response status, and the round trip of a repeat request on the same connection when it worked. */
private class Answer(val status: Int, val rtt: Long?)

private val detachedWork = CoroutineScope(SupervisorJob() + Dispatchers.IO)

/**
 * Runs a blocking native call without ever waiting for it after a timeout or cancellation, so a
 * test that is stopped lets go of the engine at once. The call reports what it opened; that is
 * closed when the caller leaves, or right away when it only opens after the caller has left.
 * Null means the time ran out.
 */
internal suspend fun <C : Any, T> detached(limit: Long, close: (C) -> Unit, call: (opened: (C) -> Unit) -> T): Result<T>? {
    val lock = Any()
    var held: C? = null
    var left = false
    val io = detachedWork.async { runCatching { call { value ->
        val late = synchronized(lock) { if (!left) held = value; left }
        if (late) { close(value); throw ConnectException() }
    } } }
    try { return withTimeoutOrNull(limit) { io.await() } }
    finally { synchronized(lock) { left = true; held }?.let(close) }
}

internal object NodeProbe {
    private const val REPEAT_MS = 3000L
    private val sites = listOf(ProbeSite("cp.cloudflare.com","/generate_204",204), ProbeSite("example.com","/",200))
    private val loopback = InetAddress.getByName("127.0.0.1")

    fun physical(cm: ConnectivityManager) = cm.activeNetwork?.takeIf {
        cm.getNetworkCapabilities(it)?.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) == true
    }

    // Run on one IO thread while holding the native engines' lock. Cancellation of the parent
    // also cancels the workers, closes their sockets, and releases both engines before unlocking.
    suspend fun run(context: Context, rows: List<NodeRow>, targets: List<ProbeSite> = sites,
                    factory: SSLSocketFactory = SSLSocketFactory.getDefault() as SSLSocketFactory,
                    ready: (List<Int>) -> Unit = {}, onResult: (NodeRow, ProbeResult) -> Unit): Int = withContext(Dispatchers.IO) {
        val cm = context.getSystemService(ConnectivityManager::class.java)
        val network = checkNotNull(physical(cm))
        val quality = NodeQuality(context, network)
        check(!TunnelService.state.value.active)
        // A background test that was just stopped can hold the engine for a few more seconds.
        // No suspension after the lock is taken: it must be released on this thread.
        val deadline = SystemClock.elapsedRealtime() + 20_000
        while (!CompatEngine.engineLock.tryLock()) {
            check(SystemClock.elapsedRealtime() < deadline) { "测试引擎正忙" }
            delay(100)
        }
        try {
            val job = currentCoroutineContext().job
            runBlocking(job) {
                val batch = this
                val monitor = launch {
                    while (isActive) {
                        if (TunnelService.state.value.active || physical(cm) != network) batch.cancel("网络已切换")
                        delay(150)
                    }
                }
                try {
                    // A panel's V2 line is measured over its own V2 connection.
                    val v2 = rows.filter { it.type == V2_LINE }.mapNotNull { row -> V2Devices.get(context, row.node.optString("v2"))?.let { row to it } }
                    val worker = async(Dispatchers.IO) {
                        batch(rows, network, targets, factory, ready, v2) { row, value ->
                            quality.record(row.favorite,value.ok,value.ms,value)
                            onResult(row,value)
                        }
                    }
                    worker.await()
                } finally { monitor.cancel() }
            }
        } finally { CompatEngine.engineLock.unlock() }
    }

    private suspend fun batch(rows: List<NodeRow>, network: android.net.Network, targets: List<ProbeSite>, factory: SSLSocketFactory,
                              ready: (List<Int>) -> Unit, v2: List<Pair<NodeRow,V2Node>>, result: (NodeRow,ProbeResult) -> Unit): Int {
        val ins = JSONArray()
        val outs = JSONArray()
        val rules = JSONArray()
        val shoes = JSONArray()
        val ports = linkedMapOf<Int,NodeRow>()
        val token = UUID.randomUUID().toString()
        for (row in rows) {
            currentCoroutineContext().ensureActive()
            if (CompatEngine.problem(row.node) != null || row.node.optString("type") == V2_LINE) continue
            val out = try {
                CompatEngine.resolved(CompatEngine.outbound(row.node),network)
            } catch (_: UnknownHostException) {
                result(row, ProbeResult(-1,"节点拒绝","物理网络无法解析节点域名"))
                continue
            }
            val port = (1..32).firstNotNullOfOrNull {
                ServerSocket(0,1,loopback).use { it.localPort }.takeUnless(ports::containsKey)
            } ?: error("本地监听端口不足")
            if (out.has("shoesClient")) {
                val client = try { ShoesEngine.resolvedClient(out,network) } catch (_: UnknownHostException) {
                    result(row, ProbeResult(-1,"节点拒绝","物理网络无法解析节点域名"))
                    continue
                }
                val rule = JSONObject().put("masks",JSONArray(targets.map { it.host + ":443" }.distinct())).put("action","allow").put("client_chain",client)
                shoes.put(JSONObject().put("address","127.0.0.1:$port").put("protocol",JSONObject()
                    .put("type","mixed").put("username","probe").put("password",token)).put("rules",JSONArray().put(rule)))
            } else {
                val accounts = JSONArray().put(JSONObject().put("user","probe").put("pass",token))
                ins.put(JSONObject().put("listen","127.0.0.1").put("port",port).put("tag","in$port").put("protocol","socks")
                    .put("settings",JSONObject().put("auth","password").put("accounts",accounts)))
                outs.put(out.put("tag","out$port"))
                rules.put(JSONObject().put("type","field").put("inboundTag",JSONArray().put("in$port")).put("outboundTag","out$port"))
            }
            ports[port] = row
        }
        currentCoroutineContext().ensureActive()
        val bind: (Int) -> Boolean = { fd -> runCatching {
            ParcelFileDescriptor.fromFd(fd).use { network.bindSocket(it.fileDescriptor) }; true
        }.getOrDefault(false) }
        var xray = false
        var handle = 0L
        var pair: Array<ParcelFileDescriptor>? = null
        try {
            if (ins.length() > 0) {
                CompatEngine.probeSockets(bind)
                val config = JSONObject().put("log",JSONObject().put("loglevel","none")).put("inbounds",ins)
                    .put("outbounds",outs).put("routing",JSONObject().put("rules",rules))
                xray = true
                CompatEngine.invoke("runXray",JSONObject().put("xrayJson",config.toString()))
            }
            if (shoes.length() > 0) {
                pair = ParcelFileDescriptor.createSocketPair()
                shoes.put(JSONObject().put("device_fd",pair[0].fd))
                check(ShoesNative.init("off") == 0)
                handle = ShoesNative.start(shoes.toString()) { fd -> bind(fd) }
                check(handle > 0)
                delay(300)
                check(ShoesNative.isRunning())
            }
            val entries = ports.entries.toList()
            ready(ports.keys.toList())
            val index = AtomicInteger()
            val active = AtomicInteger()
            val peak = AtomicInteger()
            coroutineScope {
                for ((row, node) in v2) launch {
                    peak.accumulateAndGet(active.incrementAndGet(), ::maxOf)
                    try {
                        val value = probeV2(node, network)
                        ensureActive()
                        result(row, value)
                    } finally { active.decrementAndGet() }
                }
                repeat(minOf(8, entries.size)) {
                    launch {
                        while (isActive) {
                            val entry = entries.getOrNull(index.getAndIncrement()) ?: break
                            peak.accumulateAndGet(active.incrementAndGet(), ::maxOf)
                            try {
                                val value = probe(entry.key,token,targets,factory)
                                ensureActive()
                                result(entry.value,value)
                            } finally { active.decrementAndGet() }
                        }
                    }
                }
            }
            return peak.get()
        } finally {
            try { if (handle > 0) ShoesNative.stop(handle) } finally {
                pair?.forEach { it.close() }
                try { if (xray) CompatEngine.invoke("stopXray") } finally { CompatEngine.probeSockets(null) }
            }
        }
    }

    /**
     * A V2 line: the same measure as the other nodes, over a V2 connection bound to the
     * physical network. Two requests on one stream; the second round trip is the latency.
     */
    private suspend fun probeV2(node: V2Node, network: android.net.Network): ProbeResult =
        detached<mobile.Client, ProbeResult>(8000 + REPEAT_MS, { it.stop() }) { v2Request(node, network, it) }?.getOrElse { e ->
            val reason = when (if (e is Exception) runCatching { mobile.Mobile.errorCode(e) }.getOrDefault(0) else 0) {
                2 -> "握手失败"
                else -> if (e is SocketTimeoutException) "超时" else "节点拒绝"
            }
            ProbeResult(-1, reason, "$V2_PROBE_SITE · $reason")
        } ?: ProbeResult(-1, "超时", "$V2_PROBE_SITE · 超时")

    private const val V2_PROBE_SITE = "cp.cloudflare.com"

    /** Like [probe]: a site that refuses the node's IP (Cloudflare answers some with 403) falls back to the next. */
    private fun v2Request(node: V2Node, network: android.net.Network, opened: (mobile.Client) -> Unit): ProbeResult {
        val client = mobile.Mobile.startPinned(node.authority, node.endpoint, "auto", node.ca, node.deviceIdBytes, null, node.signer(),
            mobile.Protector { fd -> runCatching { ParcelFileDescriptor.fromFd(fd).use { network.bindSocket(it.fileDescriptor) }; true }.getOrDefault(false) },
            mobile.Resolver { host -> network.getAllByName(host).joinToString(",") { it.hostAddress!! } }, null, node.pin)
        opened(client)
        val details = mutableListOf<String>()
        for (site in sites) {
            val stream = client.dialTCP("${site.host}:80", null)
            try {
                val request = "HEAD ${site.path} HTTP/1.1\r\nHost: ${site.host}\r\nUser-Agent: Nexus\r\n\r\n".toByteArray()
                fun status(): Int {
                    val head = StringBuilder()
                    while (!head.contains("\r\n\r\n")) {
                        val chunk = stream.read(16384)
                        if (chunk.isEmpty() || head.length > 65536) throw ConnectException()
                        head.append(String(chunk, Charsets.ISO_8859_1))
                    }
                    return head.toString().substringAfter(' ').take(3).toIntOrNull() ?: throw ConnectException()
                }
                val start = SystemClock.elapsedRealtime()
                stream.write(request)
                val first = status()
                if (first != site.expected) { details += "${site.host} · HTTP $first"; continue }
                val total = SystemClock.elapsedRealtime() - start
                val again = SystemClock.elapsedRealtime()
                stream.write(request)
                val rtt = if (status() == site.expected) SystemClock.elapsedRealtime() - again else total
                details += "${site.host} · HTTP $first · $rtt ms（首次连接 $total ms）"
                return ProbeResult(rtt, "", details.joinToString("\n"))
            } finally { runCatching { stream.close() } }
        }
        details += "测试地址不可达"
        return ProbeResult(-1, "测试地址不可达", details.joinToString("\n"))
    }

    private suspend fun probe(port: Int, token: String, targets: List<ProbeSite>, factory: SSLSocketFactory): ProbeResult {
        val details = mutableListOf<String>()
        var reason = "测试地址不可达"
        for (site in targets) {
            val start = SystemClock.elapsedRealtime()
            try {
                val answer = coroutineScope {
                    Socket().use { socket ->
                        // A blocking TLS or SOCKS read is cancelled by closing its transport.
                        val io = async(Dispatchers.IO) { runCatching { request(socket,port,token,site,factory) } }
                        // The repeat request has its own short limit (see request), so it never fails a working node.
                        withTimeoutOrNull(8000 + REPEAT_MS) { io.await().getOrThrow() } ?: throw SocketTimeoutException()
                    }
                }
                val total = SystemClock.elapsedRealtime()-start
                // Like Shadowrocket and Clash: the node's latency is the repeat request's round
                // trip; connecting and handshakes are the first request's cost.
                val ms = answer.rtt ?: total
                details += "${site.host} · HTTP ${answer.status} · $ms ms" + if (answer.rtt != null) "（首次连接 $total ms）" else ""
                if (answer.status == site.expected) return ProbeResult(ms,"",details.joinToString("\n"))
                reason = "测试地址不可达"
            } catch (e: IOException) {
                reason = when (e) {
                    is SocketTimeoutException -> "超时"
                    is SSLException -> "握手失败"
                    else -> "节点拒绝"
                }
                details += "${site.host} · $reason"
            }
        }
        return ProbeResult(-1,reason,details.joinToString("\n"))
    }

    // SOCKS5 with per-batch credentials. Send the destination name to the node for remote DNS.
    private fun request(socket: Socket, port: Int, token: String, site: ProbeSite, factory: SSLSocketFactory): Answer {
        socket.connect(InetSocketAddress(loopback,port),8000)
        socket.soTimeout = 8000
        val input = DataInputStream(socket.getInputStream())
        val output = socket.getOutputStream()
        fun expect(value: Int) { if (input.read() != value) throw ConnectException() }
        output.write(byteArrayOf(5,1,2))
        expect(5); expect(2)
        val user = "probe".toByteArray()
        val pass = token.toByteArray()
        output.write(byteArrayOf(1,user.size.toByte()) + user + byteArrayOf(pass.size.toByte()) + pass)
        expect(1); expect(0)
        val host = site.host.toByteArray()
        output.write(byteArrayOf(5,1,0,3,host.size.toByte()) + host + byteArrayOf(1,0xbb.toByte()))
        expect(5); expect(0); expect(0)
        val length = when (input.read()) { 1 -> 4; 3 -> input.readUnsignedByte(); 4 -> 16; else -> throw ConnectException() }
        input.readFully(ByteArray(length+2))
        (factory.createSocket(socket,site.host,443,true) as SSLSocket).use { tls ->
            tls.sslParameters = tls.sslParameters.apply { endpointIdentificationAlgorithm = "HTTPS" }
            tls.startHandshake()
            val out = tls.outputStream
            val response = tls.inputStream.buffered()
            fun get(close: Boolean) = out.write(("GET ${site.path} HTTP/1.1\r\nHost: ${site.host}\r\nConnection: " +
                (if (close) "close" else "keep-alive") + "\r\n\r\n").toByteArray())
            get(false)
            val (status, reusable) = readResponse(response)
            if (status != site.expected || !reusable) return Answer(status, null)
            val start = SystemClock.elapsedRealtime()
            val again = runCatching { tls.soTimeout = REPEAT_MS.toInt(); get(true); readResponse(response).first }.getOrNull()
            return Answer(status, if (again == site.expected) SystemClock.elapsedRealtime() - start else null)
        }
    }

    /** Reads one response; true when its body was consumed and the connection can carry another request. */
    private fun readResponse(input: java.io.InputStream): Pair<Int, Boolean> {
        val headers = java.io.ByteArrayOutputStream()
        var tail = 0
        while (headers.size() < 32768) {
            val b = input.read()
            if (b < 0) break
            headers.write(b)
            tail = (tail shl 8) or b
            if (tail != 0x0d0a0d0a) continue
            val lines = headers.toString("ISO-8859-1").split("\r\n")
            val status = lines.first().split(' ').getOrNull(1)?.toIntOrNull() ?: -1
            fun header(name: String) = lines.drop(1).firstOrNull { it.startsWith("$name:", true) }?.substringAfter(':')?.trim()
            if (status == 204 || status == 304) return status to true
            val length = header("content-length")?.toLongOrNull()
            if (length == null || header("transfer-encoding") != null || length > 1048576) return status to false
            var left = length
            while (left > 0) {
                val skipped = input.skip(left)
                if (skipped > 0) left -= skipped else if (input.read() < 0) return status to false else left--
            }
            return status to true
        }
        throw IOException("响应头无效")
    }
}
