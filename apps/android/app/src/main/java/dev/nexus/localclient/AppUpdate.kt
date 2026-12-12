package dev.nexus.localclient

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInfo
import android.content.pm.PackageInstaller
import android.content.pm.PackageManager
import android.net.VpnService
import android.os.Build
import java.io.File
import java.net.URL
import java.security.MessageDigest
import javax.net.ssl.HttpsURLConnection
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

/**
 * In-app update: download the release APK over the same path as the update check, accept it only
 * if it is this package, the announced version and signed by the same certificate, then hand it
 * to the system installer. Android always shows its own confirmation for this.
 */
internal object AppUpdate {
    sealed interface State {
        data object Idle : State
        /** [quiet]: started on its own on Wi-Fi; the prompt waits until the package is ready. */
        data class Downloading(val percent: Int, val quiet: Boolean = false) : State
        /** A verified package of this version is waiting in the cache. */
        data class Ready(val version: String) : State
        data object Installing : State
        /** The system's confirmation screen, launched by the UI once Nexus is in front. */
        data class Confirm(val intent: Intent) : State
        data class Failed(val message: String) : State
    }

    val state = MutableStateFlow<State>(State.Idle)
    private val lock = Mutex()
    /** The user asked to install: a download already running installs when it is done. */
    @Volatile private var install = false
    private const val MAX_APK = 160L * 1024 * 1024
    private const val RECONNECT = "update-reconnect"

    internal fun assetName(version: String, abis: Array<String> = Build.SUPPORTED_ABIS) =
        "Nexus-$version-" + (if (abis.firstOrNull() == "arm64-v8a") "arm64" else "universal") + ".apk"

    internal fun assetUrl(release: ReleaseInfo, abis: Array<String> = Build.SUPPORTED_ABIS) =
        "$REPOSITORY/releases/download/${release.tag}/${assetName(release.version, abis)}"

    /** GitHub serves release assets from github.com, then redirects to its asset CDN. */
    internal fun allowedHost(host: String) = host == "github.com" || host.endsWith(".githubusercontent.com")

    /**
     * The 流光 panel keeps a verified copy of the latest universal APK and is much faster than
     * GitHub from China. A copy is used only if it is the announced version, so a mirror that
     * hasn't caught up (or a network that blocks it) falls through to GitHub.
     */
    internal val MIRRORS = listOf("https://liuguang.club/dl/nexus/android")

    /** The file name in a Content-Disposition header, e.g. `attachment; filename=Nexus-2.3.2-universal.apk`. */
    internal fun servedName(header: String?) =
        header?.substringAfter("filename=", "")?.substringBefore(';')?.trim()?.trim('"')?.takeIf { it.isNotEmpty() }

    /** Downloads and installs; a package already downloaded installs at once. */
    suspend fun start(ctx: Context, release: ReleaseInfo) {
        install = true
        (state.value as? State.Downloading)?.let { state.value = it.copy(quiet = false) }
        fetch(ctx, release)
    }

    /** Downloads in the background without asking; [start] then installs at once. */
    suspend fun prefetch(ctx: Context, release: ReleaseInfo) = fetch(ctx, release)

    private suspend fun fetch(ctx: Context, release: ReleaseInfo) = withContext(Dispatchers.IO) {
        // A running download sees [install] when it finishes.
        if (!lock.tryLock()) return@withContext
        try {
            val app = ctx.applicationContext
            val dir = File(app.cacheDir, "update")
            val apk = File(dir, "nexus-${release.version}.apk")
            if (!(apk.isFile && genuine(app, apk, release.version))) {
                dir.deleteRecursively(); dir.mkdirs()
                val quiet = !install
                fun progress(percent: Int) { state.value = State.Downloading(percent, quiet && !install) }
                progress(0)
                // A quiet download that fails says nothing: the prompt then offers the usual 「更新」.
                fun fail(message: String) { state.value = if (install) State.Failed(message) else State.Idle; install = false }
                try {
                    val copy = assetName(release.version, arrayOf())
                    val mirrored = MIRRORS.any { url -> runCatching { download(app, url, apk, copy, ::progress) }.isSuccess }
                    if (!mirrored) download(app, assetUrl(release), apk, progress = ::progress)
                } catch (_: Exception) {
                    fail(if (ReleaseUpdates.connected()) "下载没成功，再试一次" else "下载没成功，连接后再试")
                    return@withContext
                }
                if (!genuine(app, apk, release.version)) {
                    apk.delete()
                    fail("下载的安装包校验没通过，没有安装")
                    return@withContext
                }
            }
            state.value = State.Ready(release.version)
            if (!install) return@withContext
            install = false
            state.value = State.Installing
            // The process is replaced during the update; reconnect afterwards if it was connected.
            app.getSharedPreferences("local", 0).edit().putBoolean(RECONNECT, ReleaseUpdates.connected()).commit()
            try {
                install(app, apk)
            } catch (_: Exception) {
                state.value = State.Failed("安装没成功，再试一次")
            }
        } finally {
            lock.unlock()
        }
    }

    /** With [mirror] set, [url] is a mirror: no redirects, and it must serve that file name. */
    private fun download(ctx: Context, url: String, out: File, mirror: String? = null, progress: (Int) -> Unit) {
        val net = ReleaseUpdates.network(ctx)
        var target = URL(url)
        repeat(5) {
            check(target.protocol == "https" && (mirror != null || allowedHost(target.host)))
            val c = net.openConnection(target) as HttpsURLConnection
            try {
                c.connectTimeout = 10_000; c.readTimeout = 30_000; c.useCaches = false; c.instanceFollowRedirects = false
                c.setRequestProperty("User-Agent", "Nexus/" + BuildConfig.VERSION_NAME)
                when (c.responseCode) {
                    301, 302, 303, 307, 308 -> target = if (mirror != null) error("mirror redirect") else URL(target, c.getHeaderField("Location") ?: error("redirect"))
                    200 -> {
                        check(mirror == null || servedName(c.getHeaderField("Content-Disposition")) == mirror)
                        val total = c.contentLengthLong
                        check(total <= MAX_APK)
                        var done = 0L
                        var shown = -1
                        c.inputStream.use { input ->
                            out.outputStream().use { output ->
                                val buffer = ByteArray(64 * 1024)
                                while (true) {
                                    val n = input.read(buffer)
                                    if (n < 0) break
                                    done += n
                                    check(done <= MAX_APK)
                                    output.write(buffer, 0, n)
                                    val percent = if (total > 0) (done * 100 / total).toInt() else 0
                                    if (percent != shown) { shown = percent; progress(percent) }
                                }
                            }
                        }
                        check(total < 0 || done == total)
                        return
                    }
                    else -> error("http " + c.responseCode)
                }
            } finally {
                c.disconnect()
            }
        }
        error("too many redirects")
    }

    private fun genuine(ctx: Context, apk: File, version: String): Boolean = runCatching {
        val pm = ctx.packageManager
        @Suppress("DEPRECATION")
        val flags = if (Build.VERSION.SDK_INT >= 28) PackageManager.GET_SIGNING_CERTIFICATES else PackageManager.GET_SIGNATURES
        val archive = pm.getPackageArchiveInfo(apk.path, flags) ?: return false
        val mine = pm.getPackageInfo(ctx.packageName, flags)
        val signers = signers(mine)
        archive.packageName == ctx.packageName && archive.versionName == version &&
            signers.isNotEmpty() && signers(archive) == signers
    }.getOrDefault(false)

    private fun signers(info: PackageInfo): Set<String> {
        @Suppress("DEPRECATION")
        val certs = if (Build.VERSION.SDK_INT >= 28) info.signingInfo?.apkContentsSigners else info.signatures
        return certs.orEmpty().map { sig ->
            MessageDigest.getInstance("SHA-256").digest(sig.toByteArray()).joinToString("") { "%02x".format(it) }
        }.toSet()
    }

    private fun install(ctx: Context, apk: File) {
        val installer = ctx.packageManager.packageInstaller
        val params = PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL)
        params.setAppPackageName(ctx.packageName)
        val id = installer.createSession(params)
        try {
            installer.openSession(id).use { session ->
                session.openWrite("nexus.apk", 0, apk.length()).use { out ->
                    apk.inputStream().use { it.copyTo(out) }
                    session.fsync(out)
                }
                val status = Intent(ctx, UpdateReceiver::class.java)
                val pending = PendingIntent.getBroadcast(ctx, id, status, PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_MUTABLE)
                session.commit(pending.intentSender)
            }
        } catch (e: Exception) {
            runCatching { installer.abandonSession(id) }
            throw e
        }
    }

    internal fun finished(ctx: Context, status: Int, confirm: Intent?) {
        state.value = when (status) {
            PackageInstaller.STATUS_PENDING_USER_ACTION ->
                confirm?.let { State.Confirm(it.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) } ?: State.Failed("安装没成功，再试一次")
            PackageInstaller.STATUS_SUCCESS -> State.Idle
            PackageInstaller.STATUS_FAILURE_ABORTED -> State.Failed("已取消更新")
            else -> State.Failed("安装没成功，再试一次")
        }
        if (status != PackageInstaller.STATUS_PENDING_USER_ACTION && status != PackageInstaller.STATUS_SUCCESS)
            ctx.getSharedPreferences("local", 0).edit().remove(RECONNECT).apply()
    }

    /** After the new version replaced this one, bring back the connection that was up before. */
    internal fun replaced(ctx: Context) {
        File(ctx.cacheDir, "update").deleteRecursively()
        val p = ctx.getSharedPreferences("local", 0)
        val reconnect = p.getBoolean(RECONNECT, false)
        p.edit().remove(RECONNECT).apply()
        if (!reconnect || !p.contains(TunnelService.RESUME) || VpnService.prepare(ctx) != null) return
        runCatching { ctx.startForegroundService(Intent(ctx, TunnelService::class.java).setAction("resume-update")) }
    }
}

class UpdateReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            Intent.ACTION_MY_PACKAGE_REPLACED -> AppUpdate.replaced(context)
            null -> {
                @Suppress("DEPRECATION")
                val confirm = if (Build.VERSION.SDK_INT >= 33) intent.getParcelableExtra(Intent.EXTRA_INTENT, Intent::class.java)
                    else intent.getParcelableExtra(Intent.EXTRA_INTENT)
                AppUpdate.finished(context, intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE), confirm)
            }
        }
    }
}
