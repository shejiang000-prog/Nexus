package dev.nexus.localclient

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.Alignment
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.foundation.background
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

private fun browse(ctx:Context,url:String) {
    try { ctx.startActivity(Intent(Intent.ACTION_VIEW,Uri.parse(url))) }
    catch(_:android.content.ActivityNotFoundException){android.widget.Toast.makeText(ctx,"请先安装浏览器",android.widget.Toast.LENGTH_SHORT).show()}
}

/** The two ways Nexus comes back on its own: always-on VPN (reliable) and the boot receiver. */
@Composable
internal fun RecoverySettings(alwaysOn:Boolean,more:Boolean=false,openVpnSettings:()->Unit){
    val c=MaterialTheme.colorScheme
    val p=LocalContext.current.getSharedPreferences("local",0)
    var enabled by remember {mutableStateOf(p.getBoolean("boot-connect",false))}
    Column {
        ListRow("断线自动恢复",if(alwaysOn) "被系统关掉后会自动重连" else "被系统关掉后自动重连",GroupPlace.First,
            trailing={ if(alwaysOn) Text("已开启",color=c.primary,style=MaterialTheme.typography.labelLarge) else LinkLabel("去开启") },
            onClick=if(alwaysOn) null else openVpnSettings)
        ListRow("开机后自动连接","手机重启后自动连上",if(more) GroupPlace.Middle else GroupPlace.Last,
            trailing={ Switch(enabled,{enabled=it;p.edit().putBoolean("boot-connect",it).apply()},colors=switchColors()) })
    }
}

/** A trailing call to action on a list row: accent text with a chevron. */
@Composable
internal fun LinkLabel(text:String) {
    val c=MaterialTheme.colorScheme
    Row(verticalAlignment=Alignment.CenterVertically) {
        Text(text,color=c.primary,style=MaterialTheme.typography.labelLarge)
        GlyphIcon(Glyph.Chevron,Modifier.padding(start=Space.xxs),size=14.dp,tint=c.primary)
    }
}

@Composable
internal fun switchColors()=SwitchDefaults.colors(checkedTrackColor=signal,checkedThumbColor=palette.onSignal,
    uncheckedTrackColor=MaterialTheme.colorScheme.surfaceVariant,uncheckedThumbColor=MaterialTheme.colorScheme.onSurfaceVariant)

@Composable
internal fun ReleaseStartup(){
    val ctx=LocalContext.current
    val prefs=remember {ctx.getSharedPreferences("local",0)}
    var restricted by remember {mutableStateOf(prefs.getBoolean("boot-restricted",false))}
    var consent by remember {mutableStateOf(prefs.getBoolean("boot-needs-consent",false))}
    var dismissed by androidx.compose.runtime.saveable.rememberSaveable {mutableStateOf("")}
    val latest by ReleaseUpdates.available.collectAsState()
    val update by AppUpdate.state.collectAsState()
    val scope=rememberCoroutineScope()
    LaunchedEffect(Unit){ReleaseUpdates.check(ctx)}
    // On Wi-Fi a new version downloads quietly first; on mobile data it waits for 「更新」.
    LaunchedEffect(latest?.tag){ latest?.let { release ->
        val cm=ctx.getSystemService(android.net.ConnectivityManager::class.java)
        if(!cm.isActiveNetworkMetered) AppUpdate.prefetch(ctx,release)
    } }
    val tunnel by TunnelService.state.collectAsState()
    LaunchedEffect(tunnel.connectedAt){ if(ReleaseUpdates.connected()) ReleaseUpdates.check(ctx,afterConnect=true) }
    if(consent){
        val close={consent=false;prefs.edit().remove("boot-needs-consent").apply();Unit}
        AlertDialog(onDismissRequest=close,title={Text("开机连接需要授权")},text={Text("请在连接页点按圆环，重新允许 Nexus 使用 VPN。")},
            confirmButton={PrimaryAction(close){Text("知道了")}})
    }else if(restricted){
        val close={restricted=false;prefs.edit().remove("boot-restricted").apply();Unit}
        AlertDialog(onDismissRequest=close,title={Text("系统限制了开机连接")},text={Text("请在连接页手动连接，或在系统 VPN 设置中开启始终连接。")},confirmButton={PrimaryAction(close){Text("知道了")}})
    }else latest?.takeIf {it.tag!=dismissed && (update as? AppUpdate.State.Downloading)?.quiet!=true}?.let {release->
        // The dialog stays up while downloading so the tap visibly does something.
        val downloading=update as? AppUpdate.State.Downloading
        val ready=(update as? AppUpdate.State.Ready)?.version==release.version
        AlertDialog(onDismissRequest={dismissed=release.tag},title={Text(if(ready) "新版本 "+release.version+" 已下载好" else "有新版本 "+release.version)},
            text={
                if(downloading!=null) Column(verticalArrangement=Arrangement.spacedBy(12.dp)) {
                    Text(updateLabel(downloading).orEmpty())
                    LinearProgressIndicator({downloading.percent/100f},Modifier.fillMaxWidth())
                } else Text((update as? AppUpdate.State.Failed)?.message ?: release.summary.ifEmpty {"可在 GitHub 查看此版本。"})
            },
            confirmButton={ if(downloading==null) PrimaryAction({scope.launch {AppUpdate.start(ctx,release)}}){Text(if(ready) "立即安装" else "更新")} },
            dismissButton={SecondaryAction({dismissed=release.tag}){Text(if(downloading!=null)"后台下载" else "稍后")}})
    }
    // The installer's confirmation needs Nexus in front; this composable lives as long as the activity.
    LaunchedEffect(update){
        if(update is AppUpdate.State.Installing || update is AppUpdate.State.Confirm) latest?.let {dismissed=it.tag}
        (update as? AppUpdate.State.Failed)?.let { android.widget.Toast.makeText(ctx,it.message,android.widget.Toast.LENGTH_SHORT).show() }
        val step=update as? AppUpdate.State.Confirm ?: return@LaunchedEffect
        AppUpdate.state.value=AppUpdate.State.Installing
        try { ctx.startActivity(step.intent) }
        catch(_:Exception){ AppUpdate.state.value=AppUpdate.State.Failed("安装没成功，再试一次") }
    }
}

internal fun updateLabel(state:AppUpdate.State)=when(state) {
    is AppUpdate.State.Downloading->(if(state.quiet) "正在后台下载 " else "正在下载 ")+state.percent+"%"
    is AppUpdate.State.Ready->"已下载好，点一下安装"
    AppUpdate.State.Installing,is AppUpdate.State.Confirm->"正在安装…"
    is AppUpdate.State.Failed->state.message
    AppUpdate.State.Idle->null
}

@Composable
internal fun UpdateSettings(){
    val ctx=LocalContext.current
    val c=MaterialTheme.colorScheme
    val prefs=remember {ctx.getSharedPreferences("release-check",0)}
    var auto by remember {mutableStateOf(prefs.getBoolean("automatic",true))}
    var checked by remember {mutableStateOf(false)}
    var failed by remember {mutableStateOf(false)}
    var busy by remember {mutableStateOf(false)}
    val scope=rememberCoroutineScope()
    val latest by ReleaseUpdates.available.collectAsState()
    Column {
        ListRow("自动检查更新","有新版本时提醒你",GroupPlace.First,
            trailing={ Switch(auto,{auto=it;prefs.edit().putBoolean("automatic",it).apply()},colors=switchColors()) })
        val release=latest
        val update by AppUpdate.state.collectAsState()
        val working=(update as? AppUpdate.State.Downloading)?.quiet==false || update is AppUpdate.State.Installing || update is AppUpdate.State.Confirm
        if(release!=null) ListRow("有新版本 "+release.version,
            updateLabel(update) ?: release.summary.lines().firstOrNull { it.isNotBlank() }.orEmpty().take(80),GroupPlace.Last,
            enabled=!working,trailing={ if(!working) LinkLabel(if(update is AppUpdate.State.Ready) "安装" else "更新") }) { scope.launch {AppUpdate.start(ctx,release)} }
        else ListRow("检查更新",when { busy->"正在检查…"; checked->"当前 "+BuildConfig.VERSION_NAME+" 已是最新"
            failed->if(ReleaseUpdates.connected()) "暂时检查不了更新" else "连接后再检查更新"; else->"当前版本 "+BuildConfig.VERSION_NAME },
            GroupPlace.Last,enabled=!busy) { busy=true;scope.launch {try{checked=ReleaseUpdates.check(ctx,true);failed=!checked}finally{busy=false}} }
    }
}

private fun licenseTitle(path:String):Pair<String,String> {
    val parts=path.removePrefix("licenses/").split('/')
    val file=parts.last().substringBeforeLast('.')
    val owner=parts.first()
    val generic=file.equals("LICENSE",true) || file.equals("SOURCES",true)
    val title=if(parts.size==1 || !generic) file else owner
    return title to (if(parts.size==1 || title==owner) "许可证全文" else owner)
}

@Composable
internal fun AboutScreen(onFeedback:()->Unit={}){
    val ctx=LocalContext.current
    val c=MaterialTheme.colorScheme
    var document by androidx.compose.runtime.saveable.rememberSaveable {mutableStateOf("")}
    var logs by remember {mutableStateOf(false)}
    var report by remember {mutableStateOf("")}
    val assets=ctx.assets
    val licenses by produceState(emptyList<String>()){
        value=withContext(Dispatchers.IO){
            fun files(path:String):List<String> {
                val children=assets.list(path).orEmpty()
                return if(children.isEmpty())listOf(path) else children.flatMap{files("$path/$it")}
            }
            files("licenses").sorted()
        }
    }
    androidx.activity.compose.BackHandler(document.isNotEmpty()||logs){ if(report.isNotEmpty()) report="" else {document="";logs=false} }
    val lines by produceState(emptyList<String>(),document){
        value=if(document.isEmpty()||document=="licenses") emptyList() else withContext(Dispatchers.IO){
            assets.open(document).bufferedReader().readLines()
        }
    }
    val built=remember { runCatching { java.text.SimpleDateFormat("yyyy-MM-dd HH:mm",java.util.Locale.ROOT)
        .format(java.util.Date(java.time.Instant.parse(BuildConfig.BUILT_AT).toEpochMilli())) }.getOrDefault(BuildConfig.BUILT_AT) }
    val crashes=remember(logs) { CrashReports.files(ctx) }
    LazyColumn(Modifier.fillMaxSize().padding(horizontal=20.dp),contentPadding=PaddingValues(vertical=16.dp)){
        if(logs){
            item{Text("本机崩溃记录",style=MaterialTheme.typography.headlineMedium)}
            item{Text("只含 App 内部的类名和方法名，不含链接、地址或密钥。",Modifier.padding(top=6.dp,bottom=10.dp),color=c.onSurfaceVariant,fontSize=14.sp)}
            if(crashes.isEmpty())item{Text("尚无崩溃记录",color=c.onSurfaceVariant)}
            if(report.isBlank()) items(crashes.size){i->
                val file=crashes[i]
                ListRow(java.text.DateFormat.getDateTimeInstance().format(java.util.Date(file.lastModified())),"",groupPlace(i,crashes.lastIndex,false,false)){report=file.readText()}
            } else {
                item{Surface(shape=signalCard,color=c.surface){Text(report,Modifier.padding(14.dp),fontSize=12.sp,lineHeight=16.sp,fontFamily=FontFamily.Monospace)}}
                item{Spacer(Modifier.height(12.dp));PrimaryAction({
                    ctx.getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText("Nexus 崩溃堆栈",report))
                },Modifier.fillMaxWidth()){Text("复制这份堆栈")}}
            }
        }else if(document=="licenses"){
            item{Text("开源许可",style=MaterialTheme.typography.headlineMedium)}
            item{Text("Nexus 使用的第三方组件及其许可证全文。",Modifier.padding(top=6.dp,bottom=10.dp),color=c.onSurfaceVariant,fontSize=14.sp)}
            items(licenses.size){i->
                val (title,owner)=licenseTitle(licenses[i])
                ListRow(title,owner,groupPlace(i,licenses.lastIndex,false,false)){document=licenses[i]}
            }
        }else if(document.isNotEmpty()){
            if(document!="PRIVACY.md") item{Text(licenseTitle(document).first,Modifier.padding(bottom=12.dp),style=MaterialTheme.typography.headlineMedium)}
            item{
                if(document.endsWith(".md")) SimpleDocument(lines)
                else Text(lines.joinToString("\n"),fontSize=13.sp,lineHeight=19.sp,fontFamily=FontFamily.Monospace)
            }
        }else{
            item{
                Column(Modifier.fillMaxWidth().padding(top=12.dp,bottom=4.dp),horizontalAlignment=Alignment.CenterHorizontally,verticalArrangement=Arrangement.spacedBy(6.dp)){
                    Box(Modifier.size(72.dp).background(signal,RoundedCornerShape(22.dp)),contentAlignment=Alignment.Center){ Mark(Modifier.size(34.dp),palette.onSignal) }
                    Text("Nexus",style=MaterialTheme.typography.headlineMedium.copy(fontFamily=numberFont))
                    Text("版本 "+BuildConfig.VERSION_NAME+" · 构建于 "+built,color=c.onSurfaceVariant,fontSize=14.sp)
                    Text("以 GPL-3.0 开源发布",color=c.onSurfaceVariant,fontSize=14.sp)
                }
            }
            item{SectionLabel("说明")}
            item{ListRow("GitHub 源码","github.com/shejiang000-prog/Nexus",GroupPlace.First){browse(ctx,REPOSITORY)}}
            item{ListRow("隐私说明","不收集数据，只在你提交反馈时发送",GroupPlace.Middle){document="PRIVACY.md"}}
            item{ListRow("开源许可","${licenses.size} 份第三方许可证",GroupPlace.Last){document="licenses"}}
            item{SectionLabel("遇到问题")}
            item{ListRow("本机崩溃记录",if(crashes.isEmpty()) "暂无" else "最近 ${crashes.size} 次",GroupPlace.First){logs=true}}
            item{ListRow("反馈问题","遇到问题或有建议，直接告诉我们",GroupPlace.Last){onFeedback()}}
        }
    }
}

/** Typed feedback, sent to the inbox only when the user presses 发送. */
@Composable
internal fun FeedbackScreen(draft:String="",draftUsed:()->Unit={}){
    val c=MaterialTheme.colorScheme
    var message by remember {mutableStateOf(draft.take(Feedback.MAX_BODY))}
    LaunchedEffect(Unit){draftUsed()}
    var contact by remember {mutableStateOf("")}
    var sending by remember {mutableStateOf(false)}
    var sendStatus by remember {mutableStateOf("会一起发送 App 版本和系统版本")}
    val scope=rememberCoroutineScope()
    LazyColumn(Modifier.fillMaxSize().padding(horizontal=20.dp),contentPadding=PaddingValues(vertical=16.dp)){
            item{OutlinedTextField(message,{message=it.take(Feedback.MAX_BODY)},Modifier.fillMaxWidth(),minLines=6,shape=Shapes.card,
                placeholder={Text("遇到了什么问题，或者希望加什么功能")})}
            item{OutlinedTextField(contact,{contact=it.take(Feedback.MAX_CONTACT)},Modifier.fillMaxWidth().padding(top=10.dp),singleLine=true,shape=Shapes.control,
                placeholder={Text("联系方式（选填，方便我们回复你）")})}
            item{Text(sendStatus,Modifier.padding(vertical=10.dp),color=c.onSurfaceVariant,fontSize=13.sp)}
            item{PrimaryAction({
                sending=true;sendStatus="正在发送…"
                scope.launch{
                    val result=withContext(Dispatchers.IO){Feedback.send(message,contact)}
                    sending=false
                    sendStatus=when(result){
                        Feedback.Result.SENT->{message="";"收到了，谢谢你的反馈！"}
                        Feedback.Result.BUSY->"发得有点频繁，过一会儿再试。"
                        Feedback.Result.FAILED->"没发出去，检查一下网络再试。"
                    }
                }
            },Modifier.fillMaxWidth(),enabled=!sending&&message.isNotBlank()){Text("发送")}}
    }
}
