const $ = id => document.getElementById(id);
const tauri = window.__TAURI__;
const invoke = tauri?.core.invoke;
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;

// Frameless window controls.
const appWindow = tauri?.window?.getCurrentWindow?.();
$("win-min").addEventListener("click", () => appWindow?.minimize());
$("win-close").addEventListener("click", () => appWindow?.close());

// A sliding pill sits under the active choice of a segmented control.
function placePill(pill, target) {
  if (!target) return;
  pill.style.width = target.offsetWidth + "px";
  pill.style.transform = `translateX(${target.offsetLeft}px)`;
}

const pages = [...document.querySelectorAll("main section")];
const tabOrder = ["home", "nodes", "settings"];
let shownTab = null;
function navigate(focus) {
  const page = pages.find(section => "#" + section.id === location.hash) || pages[0];
  // Tabs slide in from the side they sit on; sub-pages rise as before.
  const tab = tabOrder.indexOf(page.id), from = tabOrder.indexOf(shownTab);
  document.querySelector("main").dataset.dir = tab < 0 || from < 0 || tab === from ? "" : tab > from ? "next" : "prev";
  shownTab = page.id;
  for (const section of pages) section.hidden = section !== page;
  let current = null;
  for (const link of document.querySelectorAll("nav a")) {
    if (link.hash === "#" + (page.dataset.nav || page.id)) { link.setAttribute("aria-current", "page"); current = link; }
    else link.removeAttribute("aria-current");
  }
  placePill(document.querySelector(".nav-pill"), current);
  if (focus) page.querySelector("h1").focus({preventScroll:true});
  document.querySelector("main").scrollTop = 0;
}
window.addEventListener("hashchange", () => { navigate(true); if (location.hash === "#servers") openServers(); });

const messages = {
  invite_invalid: "这条邀请链接不完整，请重新复制一遍。",
  invite_rejected: "这条邀请已经用过、过期或被收回了，找分享的人再要一条吧。",
  node_unreachable: "连不上节点。可能是网络不通，或者节点的 IP 被墙了。",
  local_port: "本机端口被占满了，重启电脑后再试试。",
  key_missing: "这台电脑的密钥丢了。请在设置里退出私人节点，再用新邀请加入。",
  no_identity: "还没有私人节点，先粘贴一条邀请链接。",
  missing: "程序文件不完整，请重新安装 Nexus。",
  routing: "分流规则加载失败，请重新安装 Nexus。",
  app_node: "「分软件节点」里选的节点已经不在订阅里了，去设置里重新选一个。",
  subscription_account: "节点没有放行这台电脑，可能套餐到期或流量用完了。续费后更新一下订阅再试。",
  busy: "先断开连接，再退出私人节点。",
  switch_slow: "旧连接没能及时断开，过几秒再点一次节点。",
  identity_changed: "节点信息刚变过，请再确认一次。",
  identity_busy: "还有连接在用这个节点，先断开再退出。",
  "proxy-busy": "另一个 Nexus 窗口正在管系统代理。",
  "proxy-changed": "系统代理被别的软件改了，已保留它的设置。",
  "proxy-error": "系统代理没设置成功。重新打开 Nexus 会自动恢复原来的设置。",
  subscription_download: "订阅下载失败，检查一下链接和网络再试。",
  subscription_format: "这个链接认不出来，或者订阅内容太大。",
  subscription_storage: "订阅没能保存，检查一下磁盘空间。",
  subscription_changed: "订阅刚更新过，请重新选一下节点。",
  tun_admin: "没拿到管理员授权。在弹出的提示里点「是」，或者在设置里关掉「接管全部流量」。",
  tun_driver: "虚拟网卡驱动加载失败，请重新安装 Nexus。",
  tun_conflict: "别的 VPN 或加速器正在接管网络，先把它关掉。",
  tun_network: "没找到能直接上网的网卡（拨号上网、4G/5G 网卡和虚拟交换机暂不支持），先关掉「接管全部流量」用系统代理。",
  tun_busy: "另一个 Nexus 正在接管全部流量，先把它断开。",
  tun_session: "全部流量的通道断了，检查网络后重新连接。",
  tun_recovery: "上次的网络设置没能恢复，再连接一次会重新尝试。",
  tun_version: "程序版本不一致，请重新安装 Nexus。",
  tun_recovering: "正在恢复上次的网络设置，稍等一下再连。",
  update_busy: "正在更新，稍等一下。",
  feedback_busy: "发得有点频繁，过一会儿再试。",
  feedback_failed: "没发出去，检查一下网络再试。",
  update_check: "暂时检查不了更新",
  update_download: "更新下载失败，检查网络后再试",
  update_signature: "更新包校验没通过，已取消安装",
  update_cleanup: "先断开连接、关掉其他 Nexus 窗口，再更新",
  update_install: "安装程序没能启动，再试一次",
  probe_unsupported: "这个版本还不支持测速。",
  probe_busy: "正在测速，稍等。",
  probe_failed: "测速没完成，再试一次。",
  checkup_busy: "正在体检，稍等。",
  checkup_failed: "体检没做完，再试一次。",
  generic: "出了点问题，再试一次。",
  invalid_endpoint: "IP 格式不对。端口不是 22 的话，写成 IP:端口。",
  host_key_changed: "这台服务器的身份和之前不一样，为了安全已经停下。如果你刚重装过系统，先找服务商确认一下。",
  ssh_timeout: "连不上服务器。检查一下 IP 对不对，也可能是这个 IP 被墙了。",
  ssh_refused: "服务器拒绝连接，检查一下 SSH 端口。",
  ssh_auth: "root 密码不对。",
  ssh_failed: "和服务器的连接出了问题，再试一次。",
  not_installed: "这台服务器还没搭过节点。",
  unsupported_arch: "这台服务器的 CPU 类型不支持，换一台 x86 或 ARM 的 Linux 服务器。",
  node_download: "服务器下载节点程序失败，看看它能不能访问 GitHub。",
  node_checksum: "下载的节点程序没通过校验，已经停止安装。",
  install_port_occupied: "服务器上需要的端口被别的程序占了（通常是 443），先停掉它再试。",
  install_failed: "安装没成功，再试一次。",
  server_not_found: "找不到这台服务器的记录，重新添加一次。",
  ledger_failed: "服务器没有正常回应，再试一次。",
  owner_storage: "这台电脑上的服务器记录读不出来了。",
  owner_busy: "另一个 Nexus 窗口正在操作服务器，稍等一下。",
  enrollment_failed: "节点已经装好，但这台电脑没加入成功。再点一次「开始搭建」会接着完成。",
  cancelled: "已取消。",
  owner_failed: "没成功，再试一次。"
};
const protocolName = protocol => ({hysteria:"Hysteria2", vless:"VLESS", vmess:"VMess", trojan:"Trojan", shadowsocks:"Shadowsocks", "nexus-v2":"Nexus 专线"})[protocol] || String(protocol).toUpperCase();
const modeInputs = [...document.querySelectorAll('input[name="mode"]')];
const mode = {
  get value() { return modeInputs.find(input => input.checked)?.value; },
  set value(next) { for (const input of modeInputs) input.checked = input.value === next; },
  set disabled(off) { for (const input of modeInputs) input.disabled = off; },
};
const placeModePill = () => placePill(document.querySelector(".seg-pill"), modeInputs.find(input => input.checked)?.parentElement);
const proxy = $("proxy");
const lan = $("lan");
lan.checked = localStorage.getItem("lanShare") === "on";
const tun = $("tun");
const toggle = $("toggle");
const invite = $("invite");
const hero = $("hero");
proxy.checked = localStorage.getItem("systemProxy") !== "off";
mode.value = localStorage.getItem("routingMode") === "global" ? "global" : "split";
let source = localStorage.getItem("connectionSource") === "subscription" ? "subscription" : "v2";
let snapshot = ["stopped", 0, 0, false, "", false, ""];
let busy = false;
let revision = 0;
let identity = "";
let identityToken = "";
let identityRead = false;
let removingToken = "";
let localError = "";
let previous = null;
let chosenSub = localStorage.getItem("chosenSubscription") || "";
let chosenNode = localStorage.getItem("chosenNode") || "";
let catalog = [];
let subBusy = false;
let loaded = false;
let deletingId = "";
let lastLink = "idle";
const latency = new Map();
const connected = state => state === "h2" || state === "h3" || state === "subscription";
const running = state => connected(state) || state === "connecting" || state === "stopping";
const setText = (element, text) => { if (element.textContent !== text) element.textContent = text; };
function restart(element, className, duration) {
  if (reduceMotion) return;
  element.classList.remove(className);
  void element.offsetWidth;
  element.classList.add(className);
  setTimeout(() => element.classList.remove(className), duration);
}

let since = 0;
function clock() {
  const seconds = Math.floor((Date.now() - since) / 1000);
  return [seconds / 3600, seconds / 60 % 60, seconds % 60].map(n => String(Math.floor(n)).padStart(2, "0")).join(":");
}
setInterval(() => { if (since) setText($("clock"), clock()); }, 1000);

function render() {
  const [state, socks, http, enabled, notice, sessionTun] = snapshot;
  const ready = connected(state);
  const active = running(state);
  const status = ready ? "已连接" : ({stopped:"未连接", connecting:"连接中…", stopping:"断开中…"})[state] || "连接失败";
  if ($("status").textContent !== status) { $("status").textContent = status; restart($("status"), "swap", 400); }
  const error = localError || messages[state] || messages[notice] || "";
  setText($("feedback"), error);
  $("feedback").hidden = !error;
  const link = ready ? "on" : active ? "busy" : (state !== "stopped" || localError) ? "failed" : "idle";
  if (link !== lastLink) {
    if (link === "on") restart(hero, "burst", 1600);
    if (link === "failed") restart(hero, "shake", 500);
    lastLink = link;
  }
  hero.dataset.link = link;
  $("feedback-check").hidden = link !== "failed";
  setText($("toggle-label"), active ? "断开" : "连接");
  setText($("lane"), ready ? ({h3:"主线路", h2:"备用线路"}[state] || "") : "");
  if (ready && !since) since = Date.now();
  if (!ready) since = 0;
  setText($("clock"), ready ? clock() : active ? "" : "点一下开始连接");
  $("traffic").hidden = !ready || !trafficSupported;

  if (!active) autoPick();
  const fromSubscription = source === "subscription";
  const selected = catalog.find(sub => sub.id === chosenSub);
  const node = selected?.nodes.find(item => item[0] === chosenNode);
  setText($("current-name"), fromSubscription ? (node ? node[1] : "选一个节点") : identity || !identityRead || active ? "私人节点" : "还没有节点");
  const plan = fromSubscription && node ? allowance(selected) : null;
  $("current-from").classList.toggle("warn", !!plan?.warn);
  setText($("current-from"), fromSubscription ? (node ? [selected.name, ...(plan?.parts || [])].join(" · ") : loaded ? "点这里挑一个" : "")
    : identity || (active ? "正在加入…" : identityRead ? "点这里添加订阅，或粘贴朋友的邀请" : ""));
  showLatency($("current-latency"), fromSubscription ? latency.get(chosenSub + ":" + chosenNode) : latency.get("v2"));
  $("enrollment").hidden = !identityRead || !!identity;
  $("pick-v2").hidden = !identity;
  document.querySelector('[data-probe="v2"]').hidden = !identity;
  $("join").disabled = active || busy || !invoke;
  setText($("v2-name"), "私人节点 · " + identity);

  if (active) {
    proxy.checked = enabled;
    tun.checked = sessionTun;
  }
  setText($("ports"), ready ? "SOCKS5 127.0.0.1:" + socks + "　HTTP 127.0.0.1:" + http : "连接后显示");
  const shared = snapshot[6] || "";
  setText($("lan-hint"), !ready ? (lan.checked ? "连接后显示其他设备要填的地址" : "让同一 Wi-Fi 的手机、电脑也用这台电脑的网络")
    : lan.checked !== (shared !== "") ? "重新连接后生效"
    : !lan.checked ? "让同一 Wi-Fi 的手机、电脑也用这台电脑的网络"
    : shared === "unavailable" ? "端口被其他软件占用，没能共享"
    : "其他设备的代理填 " + (shared.startsWith(":") ? "本机 IP" + shared : shared));
  tun.disabled = active || busy || !invoke;
  toggle.disabled = busy || state === "stopping" || !invoke || (!active && fromSubscription && (!node || subBusy));
  proxy.disabled = busy || state === "stopping" || !invoke;
  mode.disabled = active || busy;
  $("remove").hidden = !identity;
  $("remove").disabled = active || busy;
  nodeControls();
  appControls();
}

// Live traffic: the core reports cumulative bytes; the page derives rates.
let trafficSupported = true;
const history = [];
let lastSample = null;
const shown = {down:0, up:0};
function formatRate(bytesPerSecond) {
  const units = ["B/s", "KB/s", "MB/s", "GB/s"];
  let value = bytesPerSecond, index = 0;
  while (value >= 1024 && index < units.length - 1) { value /= 1024; index++; }
  return [value < 10 && index ? value.toFixed(1) : String(Math.round(value)), units[index]];
}
function drawSpark() {
  const points = history.slice(-40);
  const peak = Math.max(16 * 1024, ...points.map(p => Math.max(p.down, p.up)));
  // The newest sample sits at the right edge, so the line scrolls in from the right.
  const x = i => (300 - (points.length - 1 - i) * 300 / 39).toFixed(1);
  const path = key => points.map((p, i) => `${i ? "L" : "M"}${x(i)},${(42 - 38 * p[key] / peak).toFixed(1)}`).join("");
  const down = points.length > 1 ? path("down") : "";
  $("spark-down").setAttribute("d", down);
  $("spark-up").setAttribute("d", points.length > 1 ? path("up") : "");
  $("spark-down-fill").setAttribute("d", down ? down + `L300,44L${x(0)},44Z` : "");
}
function tweenRates(target) {
  const from = {...shown}, start = performance.now();
  const step = now => {
    const t = reduceMotion ? 1 : Math.min(1, (now - start) / 600);
    for (const key of ["down", "up"]) {
      shown[key] = from[key] + (target[key] - from[key]) * (1 - (1 - t) ** 3);
      const [value, unit] = formatRate(shown[key]);
      setText($("rate-" + key), value);
      setText($("unit-" + key), unit);
    }
    if (t < 1) requestAnimationFrame(step);
  };
  requestAnimationFrame(step);
}
async function sampleTraffic() {
  if (!trafficSupported || !invoke || !connected(snapshot[0]) || document.hidden) {
    if (!connected(snapshot[0])) { history.length = 0; lastSample = null; }
    return;
  }
  try {
    const [up, down] = await invoke("traffic_stats");
    const now = performance.now();
    if (lastSample) {
      const seconds = Math.max(.25, (now - lastSample.time) / 1000);
      const rate = {down:Math.max(0, (down - lastSample.down) / seconds), up:Math.max(0, (up - lastSample.up) / seconds)};
      history.push(rate);
      if (history.length > 40) history.shift();
      drawSpark();
      tweenRates(rate);
    }
    lastSample = {time:now, up, down};
  } catch (err) {
    // A poll can race a disconnect; only a missing command disables the panel.
    history.length = 0;
    lastSample = null;
    if (err !== "not_connected") { trafficSupported = false; render(); }
  }
}
setInterval(sampleTraffic, 1000);

// Decorative motion rests while another window has the focus.
const rest = () => document.documentElement.classList.toggle("resting", !document.hasFocus());
addEventListener("focus", rest);
addEventListener("blur", rest);
rest();

// Node latency.
function showLatency(element, value) {
  if (value === undefined) { element.hidden = true; return; }
  element.hidden = false;
  const tone = value === "testing" ? "testing" : value === null ? "fail" : value < 150 ? "good" : value < 300 ? "fair" : "slow";
  const text = value === "testing" ? "···" : value === null ? "超时" : value + " ms";
  if (element.textContent !== text || !element.classList.contains(tone)) {
    element.className = "latency " + tone;
    element.textContent = text;
  }
}
async function probe(button, target) {
  if (!invoke || button.classList.contains("spinning") || button.closest(".sub")?.querySelector(".probe.spinning, .fastest.spinning")) return false;
  const status = button.closest(".sub")?.querySelector(".sub-note") || $("sub-feedback");
  status.textContent = "";
  status.classList.remove("error");
  const keys = target.v2 ? ["v2"] : catalog.find(sub => sub.id === target.subscriptionId)?.nodes.map(node => target.subscriptionId + ":" + node[0]) || [];
  for (const key of keys) latency.set(key, "testing");
  button.classList.add("spinning");
  render();
  try {
    const results = await invoke("probe_nodes", target);
    for (const key of keys) latency.delete(key);
    for (const [id, ms] of results) latency.set(target.v2 ? "v2" : target.subscriptionId + ":" + id, ms);
    return true;
  } catch (err) {
    for (const key of keys) latency.delete(key);
    status.textContent = messages[err] || messages.probe_unsupported;
    status.classList.add("error");
    return false;
  } finally {
    button.classList.remove("spinning");
    render();
  }
}
// Tests a subscription and picks the node with the lowest latency; while connected this
// switches to it, like a click on the node. Only ever runs on the user's click.
async function pickFastest(button, subId) {
  const status = button.closest(".sub").querySelector(".sub-note");
  const say = (text, error) => { status.textContent = text; status.classList.toggle("error", error); };
  if (!await probe(button, {subscriptionId:subId})) return;
  const time = node => latency.get(subId + ":" + node[0]);
  const tested = (catalog.find(sub => sub.id === subId)?.nodes || []).filter(node => typeof time(node) === "number");
  if (!tested.length) { say("节点都没测通，没有更换节点", true); return; }
  const best = tested.reduce((a, b) => time(b) < time(a) ? b : a);
  const live = connected(snapshot[0]);
  if (busy || subBusy || (running(snapshot[0]) && !live)) { say("刚才正在连接或更新，没有更换节点，再点一次试试", true); return; }
  if (live && !(source === "subscription" && chosenSub === subId && chosenNode === best[0])) switchTo(subId, best[0]);
  else if (!live) { pick(subId, best[0]); localError = ""; render(); }
  say("已选延迟最低的：" + best[1] + " · " + time(best) + " ms", false);
}
async function copyLink(button, subId) {
  const label = button.querySelector(".copy-label");
  try {
    await invoke("subscriptions", {action:"copy_subscription", id:subId});
    label.textContent = "已复制";
  } catch { label.textContent = "没复制成功，再点一次"; }
  setTimeout(() => { label.textContent = "复制订阅链接"; }, 1800);
}
document.querySelector('[data-probe="v2"]').addEventListener("click", event => probe(event.currentTarget, {v2:true}));

async function readIdentity() {
  try {
    [identity, identityToken] = await invoke("device_identity", {remove:false});
    setText($("identity"), identity ? "已加入私人节点 " + identity : "还没加入私人节点");
  } catch {
    identity = "";
    identityToken = "";
    setText($("identity"), "无法读取");
  }
  identityRead = true;
}

async function update() {
  const version = revision;
  const next = await invoke("core_status");
  if (version !== revision) return;
  snapshot = next;
  if (previous !== next[0]) {
    previous = next[0];
    // GitHub is often unreachable without the connection; retry a failed check once it is up.
    if (connected(next[0]) && retryUpdate) { retryUpdate = false; setTimeout(() => softwareUpdate(true), 1500); }
    if (next[0] !== "connecting" && next[0] !== "stopping") await readIdentity();
  }
  if (version === revision) render();
}

async function act(action) {
  if (busy) return;
  busy = true;
  revision++;
  localError = "";
  render();
  try { await action(); }
  catch (err) { localError = messages[err] || messages.generic; }
  try { await update(); }
  catch { localError = "Nexus 后台没有响应，请重新打开 Nexus。"; }
  busy = false;
  render();
}

$("connection-form").addEventListener("submit", event => {
  event.preventDefault();
  if (toggle.disabled) return;
  act(async () => {
    if (running(snapshot[0])) await invoke("stop_core");
    else await startCore();
  });
});
async function startCore() {
  const selection = source === "subscription"
    ? {source:"subscription", subscriptionId:chosenSub, nodeId:chosenNode}
    : {source:"v2", invite:invite.value.trim()};
  const rules = appRules();
  await invoke("start_core", {...selection, mode:mode.value, proxy:proxy.checked, tun:tun.checked, lan:lan.checked, rules});
  appRulesInUse = JSON.stringify(rules);
  if (selection.source === "v2") invite.value = "";
}
// Picking another subscription node while connected reconnects through it, keeping
// the mode, proxy, TUN and LAN settings: stop, wait for the old core to exit, start.
function switchTo(subId, nodeId) {
  act(async () => {
    pick(subId, nodeId);
    await invoke("stop_core");
    for (const end = Date.now() + 30000; Date.now() < end; await sleep(150)) {
      snapshot = await invoke("core_status");
      if (!running(snapshot[0])) break;
    }
    if (running(snapshot[0])) throw "switch_slow";
    await startCore();
  });
}
lan.addEventListener("change", () => { localStorage.setItem("lanShare", lan.checked ? "on" : "off"); render(); });
proxy.addEventListener("change", () => {
  const enabled = proxy.checked;
  act(async () => {
    await invoke("set_proxy", {enabled});
    proxy.checked = enabled;
    localStorage.setItem("systemProxy", enabled ? "on" : "off");
  });
});
for (const input of modeInputs) input.addEventListener("change", () => { localStorage.setItem("routingMode", mode.value); placeModePill(); });
$("remove").addEventListener("click", () => {
  removingToken = identityToken;
  $("confirm").returnValue = "";
  $("confirm").showModal();
});
$("confirm").addEventListener("close", () => {
  if ($("confirm").returnValue !== "remove") return;
  act(async () => {
    try { await invoke("device_identity", {remove:true, expected:removingToken}); }
    finally { await readIdentity(); }
  });
});

async function refresh() {
  if (!busy && !document.hidden) {
    try { await update(); }
    catch { localError = "Nexus 后台没有响应，请重新打开 Nexus。"; render(); }
  }
  setTimeout(refresh, 750);
}

function pick(subId, nodeId) {
  source = subId ? "subscription" : "v2";
  localStorage.setItem("connectionSource", source);
  if (subId) {
    chosenSub = subId;
    chosenNode = nodeId;
    localStorage.setItem("chosenSubscription", chosenSub);
    localStorage.setItem("chosenNode", chosenNode);
  }
}
// Never leave the home card empty while a usable node exists.
function autoPick() {
  if (!loaded || !identityRead) return;
  const usable = catalog.filter(sub => sub.nodes.length);
  if (source === "subscription") {
    const sub = catalog.find(row => row.id === chosenSub);
    if (sub?.nodes.some(node => node[0] === chosenNode)) return;
    const next = sub?.nodes.length ? sub : usable[0];
    if (next) pick(next.id, next.nodes[0][0]);
    else if (identity) pick("", "");
  } else if (!identity && !invite.value.trim() && usable.length) {
    pick(usable[0].id, usable[0].nodes[0][0]);
  }
}
function choose(subId, nodeId) {
  for (const note of document.querySelectorAll(".sub-note")) note.textContent = ""; // may name another node
  const same = source === "subscription" && subId === chosenSub && nodeId === chosenNode;
  if (subId && connected(snapshot[0]) && !same) {
    switchTo(subId, nodeId);
    setTimeout(() => { location.hash = "home"; }, reduceMotion ? 0 : 260);
    return;
  }
  pick(subId, nodeId);
  localError = "";
  render();
  setTimeout(() => { location.hash = "home"; }, reduceMotion ? 0 : 260);
}
$("pick-v2").addEventListener("click", () => choose("", ""));
$("enrollment").addEventListener("submit", event => {
  event.preventDefault();
  if ($("join").disabled || !invite.value.trim()) return;
  pick("", "");
  location.hash = "home";
  $("connection-form").requestSubmit();
});

function nodeControls() {
  const active = running(snapshot[0]);
  $("pick-v2").setAttribute("aria-checked", String(source === "v2"));
  $("pick-v2").disabled = active || busy;
  showLatency($("pick-v2").querySelector(".latency"), latency.get("v2"));
  for (const group of $("sub-groups").children) {
    const sub = catalog.find(row => row.id === group.dataset.id);
    const inUse = active && source === "subscription" && sub?.id === chosenSub;
    // Updating runs in its own core process, so it never touches a running connection.
    group.querySelector(".refresh").hidden = !sub?.refreshable;
    group.querySelector(".refresh").disabled = subBusy;
    group.querySelector(".copy-link").hidden = !sub?.refreshable;
    group.querySelector(".fastest").hidden = !(sub?.nodes.length > 1);
    group.querySelector(".fastest").disabled = subBusy || busy || (active && !connected(snapshot[0]));
    group.querySelector(".delete").disabled = subBusy || inUse;
    for (const node of group.querySelectorAll(".node")) {
      node.setAttribute("aria-checked", String(source === "subscription" && sub?.id === chosenSub && node.dataset.id === chosenNode));
      // While connected a click switches nodes; only the moments in between are locked.
      node.disabled = subBusy || busy || (active && !connected(snapshot[0]));
      showLatency(node.querySelector(".latency"), latency.get(sub?.id + ":" + node.dataset.id));
    }
  }
  $("subscription-url").disabled = subBusy;
  $("add-sub").disabled = subBusy || !invoke;
  setText($("selected-hint"), connected(snapshot[0]) ? "点别的节点会直接换过去" : "");
}

/** What is left on a subscription and until when, for the connect page. */
function allowance(sub) {
  const parts = [];
  let warn = false;
  if (sub.remaining !== null && sub.remaining >= 0) { parts.push("剩余 " + formatBytes(sub.remaining)); warn ||= sub.remaining < 1024 ** 3; }
  const left = sub.expire > 0 ? sub.expire * 1000 - Date.now() : null;
  if (left !== null) { parts.push(left <= 0 ? "已到期" : Math.ceil(left / 864e5) + " 天后到期"); warn ||= left < 7 * 864e5; }
  return {parts, warn};
}
function formatBytes(bytes) {
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  let amount = bytes, index = 0;
  while (amount >= 1024 && index < units.length - 1) { amount /= 1024; index++; }
  return amount.toLocaleString("zh-CN", {maximumFractionDigits:1}) + " " + units[index];
}

// Subscriptions start folded; the ones the user opened stay open.
const openSubs = new Set((() => { try { return JSON.parse(localStorage.getItem("openSubscriptions")) || []; } catch { return []; } })());
function setOpen(group, open) {
  group.classList.toggle("open", open);
  group.querySelector(".sub-toggle").setAttribute("aria-expanded", String(open));
  group.querySelector(".sub-body").inert = !open;
  if (open) openSubs.add(group.dataset.id); else openSubs.delete(group.dataset.id);
  localStorage.setItem("openSubscriptions", JSON.stringify([...openSubs]));
}
function showChip(element, text, warn) {
  element.hidden = !text;
  element.textContent = text;
  element.classList.toggle("warn", warn);
}

function showGroups() {
  const groupTemplate = $("group-template").content.firstElementChild;
  const nodeTemplate = $("node-template").content.firstElementChild;
  let index = 0;
  const groups = catalog.map(sub => {
    const group = groupTemplate.cloneNode(true);
    group.dataset.id = sub.id;
    group.querySelector(".group-name").textContent = sub.name;
    group.querySelector(".sub-count").textContent = sub.nodes.length + " 个节点";
    const hasQuota = sub.remaining !== null && sub.remaining >= 0;
    showChip(group.querySelector(".quota"), hasQuota ? "剩余流量 " + formatBytes(sub.remaining) : "", hasQuota && sub.remaining < 1024 ** 3);
    const end = new Date(sub.expire * 1000);
    const days = Math.ceil((end - Date.now()) / 864e5);
    const expiry = !(sub.expire > 0) || Number.isNaN(end.valueOf()) ? ""
      : days <= 0 ? "已到期" : end.toLocaleDateString("zh-CN") + " 到期" + (days <= 30 ? "（还剩 " + days + " 天）" : "");
    showChip(group.querySelector(".expiry"), expiry, days < 7);
    group.querySelector(".group-nodes").setAttribute("aria-label", sub.name);
    group.querySelector(".sub-toggle").addEventListener("click", () => setOpen(group, !group.classList.contains("open")));
    setOpen(group, openSubs.has(sub.id));
    group.querySelector(".probe").addEventListener("click", event => { setOpen(group, true); probe(event.currentTarget, {subscriptionId:sub.id}); });
    group.querySelector(".fastest").addEventListener("click", event => pickFastest(event.currentTarget, sub.id));
    group.querySelector(".copy-link").addEventListener("click", event => copyLink(event.currentTarget, sub.id));
    group.querySelector(".refresh").addEventListener("click", () => manage("update_subscription", {id:sub.id}));
    group.querySelector(".delete").addEventListener("click", () => {
      deletingId = sub.id;
      $("delete-hint").textContent = "「" + sub.name + "」和里面的 " + sub.nodes.length + " 个节点都会从这台电脑删掉。";
      $("confirm-sub").returnValue = "";
      $("confirm-sub").showModal();
    });
    for (const [id, name, protocol] of sub.nodes) {
      const item = nodeTemplate.cloneNode(true);
      item.dataset.id = id;
      item.title = name;
      item.style.setProperty("--i", String(Math.min(index++, 14)));
      item.querySelector(".node-name").textContent = name;
      item.querySelector(".badge").textContent = protocolName(protocol);
      item.addEventListener("click", () => choose(sub.id, id));
      group.querySelector(".group-nodes").append(item);
    }
    return group;
  });
  $("sub-groups").replaceChildren(...groups);
  for (const id of [...openSubs]) if (!catalog.some(sub => sub.id === id)) openSubs.delete(id);
  nodeControls();
  showApps();
}

// Per-app nodes: a program (and, for the presets, its websites) leaves through its own
// subscription node. Saved as {"claude": "sub:node", "app:Telegram.exe": "", ...}.
const appPresets = [
  {id:"claude", name:"Claude", hint:"含 Claude Code 和网页版", apps:["claude.exe"],
    domains:["anthropic.com", "claude.ai", "claude.com", "clau.de", "claudeusercontent.com"]},
  {id:"openai", name:"ChatGPT / Codex", hint:"含命令行和网页版", apps:["ChatGPT.exe", "codex.exe"],
    domains:["openai.com", "chatgpt.com", "oaistatic.com", "oaiusercontent.com"]},
  {id:"gemini", name:"Gemini", hint:"网页版和 API", apps:[],
    domains:["gemini.google.com", "aistudio.google.com", "generativelanguage.googleapis.com"]},
];
const appNodes = (() => { try { return JSON.parse(localStorage.getItem("appNodes")) || {}; } catch { return {}; } })();
let appRulesInUse = null;
const saveAppNodes = () => localStorage.setItem("appNodes", JSON.stringify(appNodes));
function assignedNode(key) {
  const [subId, nodeId] = (appNodes[key] || "").split(":");
  const sub = catalog.find(row => row.id === subId);
  const node = sub?.nodes.find(item => item[0] === nodeId);
  return node ? {subId, nodeId, name:node[1]} : null;
}
function appEntries() {
  const custom = Object.keys(appNodes).filter(key => key.startsWith("app:"))
    .map(key => ({id:key, name:key.slice(4).replace(/\.exe$/i, ""), hint:key.slice(4), apps:[key.slice(4)], domains:[], custom:true}));
  return [...appPresets, ...custom];
}
function appRules() {
  return appEntries().flatMap(entry => {
    const node = assignedNode(entry.id);
    return node ? [{apps:entry.apps, domains:entry.domains, subscriptionId:node.subId, nodeId:node.nodeId}] : [];
  });
}
function showApps() {
  const template = $("app-template").content.firstElementChild;
  const rows = appEntries().map(entry => {
    const row = template.cloneNode(true);
    const node = assignedNode(entry.id);
    row.querySelector("b").textContent = entry.name;
    const lost = appNodes[entry.id] && !node && loaded;
    row.querySelector("small").textContent = lost ? "选的节点已不在订阅里" : entry.hint;
    row.querySelector("small").classList.toggle("warn", !!lost);
    const select = row.querySelector("select");
    select.setAttribute("aria-label", entry.name + " 走哪个节点");
    select.append(new Option("跟首页一样", ""));
    for (const sub of catalog) {
      if (!sub.nodes.length) continue;
      const group = document.createElement("optgroup");
      group.label = sub.name;
      for (const [id, name] of sub.nodes) group.append(new Option(name, sub.id + ":" + id));
      select.append(group);
    }
    select.value = node ? node.subId + ":" + node.nodeId : "";
    select.addEventListener("change", () => {
      appNodes[entry.id] = select.value;
      saveAppNodes();
      row.querySelector("small").textContent = entry.hint;
      row.querySelector("small").classList.remove("warn");
      appControls();
    });
    const remove = row.querySelector(".delete");
    remove.hidden = !entry.custom;
    remove.addEventListener("click", () => { delete appNodes[entry.id]; saveAppNodes(); showApps(); });
    return row;
  });
  $("app-list").replaceChildren(...rows);
  appControls();
}
function appControls() {
  const named = appEntries().filter(entry => assignedNode(entry.id)).map(entry => entry.name);
  setText($("apps-summary"), named.length ? named.join("、") + " 走指定的节点" : "给 Claude、Codex 等单独选节点");
  const changed = appRulesInUse !== null && connected(snapshot[0]) && JSON.stringify(appRules()) !== appRulesInUse;
  setText($("apps-hint"), loaded && !catalog.some(sub => sub.nodes.length) ? "先在「订阅」里添加机场订阅，才能给软件选节点。"
    : changed ? "断开再连一次就生效" : "");
}
$("add-app").addEventListener("click", () => $("app-file").click());
$("app-file").addEventListener("change", () => {
  const name = $("app-file").files[0]?.name || "";
  $("app-file").value = "";
  if (!/^[^\\/:*?"<>|]{1,60}\.exe$/i.test(name) || name.toLowerCase() === "nexus.exe") return;
  const key = "app:" + name;
  if (!(key in appNodes)) { appNodes[key] = ""; saveAppNodes(); }
  showApps();
  [...$("app-list").children].at(appEntries().findIndex(entry => entry.id === key))?.querySelector("select").focus();
});

/** Says "已更新" for a moment on the card that was just updated (the cards were rebuilt). */
function updated(id) {
  const button = document.querySelector(`#sub-groups [data-id="${CSS.escape(id)}"] .refresh`);
  if (!button) return;
  const label = button.querySelector(".refresh-label");
  button.classList.add("done");
  label.textContent = "已更新";
  setTimeout(() => { button.classList.remove("done"); label.textContent = "更新"; }, 2500);
}

/**
 * Shows a new catalog. An update can rebuild a subscription's node IDs (new password, new
 * address); a chosen node, here and in 分软件节点, follows its name to the new entry.
 */
function applyCatalog(rows) {
  const before = catalog;
  catalog = rows.map(([id,name,refreshable,remaining,expire,nodes]) => ({id,name,refreshable,remaining,expire,nodes}));
  const follow = (subId, nodeId) => {
    const sub = catalog.find(row => row.id === subId);
    if (!sub || sub.nodes.some(node => node[0] === nodeId)) return null;
    const name = before.find(row => row.id === subId)?.nodes.find(node => node[0] === nodeId)?.[1];
    const same = sub.nodes.filter(node => node[1] === name);
    return same.length === 1 ? same[0][0] : null;
  };
  const moved = follow(chosenSub, chosenNode);
  if (moved) { chosenNode = moved; localStorage.setItem("chosenNode", moved); }
  for (const [key, value] of Object.entries(appNodes)) {
    const [subId, nodeId] = value.split(":");
    const next = value && follow(subId, nodeId);
    if (next) appNodes[key] = subId + ":" + next;
  }
  saveAppNodes();
  for (const id of Object.keys(subUpdated)) if (!catalog.some(sub => sub.id === id)) delete subUpdated[id];
  loaded = true;
  showGroups();
}

// Subscriptions with a link update themselves every hour, quietly, connected or not (the
// update runs in its own core process). A failure is retried after 15 minutes.
const SUB_EVERY = 60 * 60e3, SUB_RETRY = 15 * 60e3;
const subUpdated = (() => { try { return JSON.parse(localStorage.getItem("subUpdated")) || {}; } catch { return {}; } })();
const subTried = {};
const saveSubUpdated = () => localStorage.setItem("subUpdated", JSON.stringify(subUpdated));
async function autoUpdateSubscriptions() {
  if (!loaded || subBusy || busy || !invoke) return;
  const now = Date.now();
  const due = catalog.find(sub => sub.refreshable && now - (subUpdated[sub.id] || 0) >= SUB_EVERY && now - (subTried[sub.id] || 0) >= SUB_RETRY);
  if (!due) return;
  subTried[due.id] = now;
  subBusy = true;
  try {
    applyCatalog(await invoke("subscriptions", {action:"update_subscription", id:due.id}));
    subUpdated[due.id] = Date.now();
    saveSubUpdated();
  } catch {}
  finally { subBusy = false; render(); }
  autoUpdateSubscriptions();
}
setInterval(autoUpdateSubscriptions, 5 * 60e3);

async function manage(action, fields = {}) {
  if (subBusy) return;
  const status = $("sub-feedback");
  subBusy = true;
  status.classList.remove("error");
  status.textContent = {import_subscription:"正在添加…",remove_subscription:"正在删除…"}[action] || "";
  const refreshButton = action !== "update_subscription" ? null : document.querySelector(`#sub-groups [data-id="${CSS.escape(fields.id)}"] .refresh`);
  refreshButton?.classList.add("spinning");
  if (refreshButton) refreshButton.querySelector(".refresh-label").textContent = "更新中";
  render();
  try {
    applyCatalog(await invoke("subscriptions", {action, ...fields}));
    if (action === "update_subscription") subUpdated[fields.id] = Date.now();
    // A subscription just added counts as fresh.
    if (action === "import_subscription") for (const sub of catalog) subUpdated[sub.id] ??= Date.now();
    saveSubUpdated();
    if (action === "import_subscription") {
      $("subscription-url").value = "";
      $("import-form").hidden = true;
      $("show-import").hidden = false;
    }
    const done = {import_subscription:"添加好了",remove_subscription:"已删除"}[action] || "";
    if (action === "update_subscription") updated(fields.id);
    status.textContent = done;
    if (done) setTimeout(() => { if (status.textContent === done) status.textContent = ""; }, 2500);
  } catch (err) {
    status.textContent = messages[err] || "没成功，再试一次。";
    status.classList.add("error");
    loaded = true;
  } finally {
    refreshButton?.classList.remove("spinning");
    if (refreshButton?.isConnected) refreshButton.querySelector(".refresh-label").textContent = "更新";
    subBusy = false;
    render();
  }
}

$("show-import").addEventListener("click", () => {
  $("import-form").hidden = false;
  $("show-import").hidden = true;
  $("subscription-url").focus();
});
$("import-form").addEventListener("submit", event => {
  event.preventDefault();
  if (!$("add-sub").disabled) manage("import_subscription", {url:$("subscription-url").value.trim()});
});
// One-click import: a website opened nexus://install-config?url=…&name=…
let importUrl = "";
async function checkImport() {
  const found = await invoke("pending_import").catch(() => null);
  if (!found) return;
  const [url, name] = found;
  importUrl = url;
  $("confirm-import-title").textContent = name ? `添加「${name}」的订阅？` : "添加这个订阅？";
  $("import-hint").textContent = `来自 ${new URL(url).host}。添加后会自动测试全部节点。`;
  location.hash = "nodes"; // the dialog lives on the nodes page, where the new subscription appears
  navigate(false);
  $("confirm-import").returnValue = "";
  if (!$("confirm-import").open) $("confirm-import").showModal();
}
$("confirm-import").addEventListener("close", () => {
  if ($("confirm-import").returnValue === "add") manage("import_subscription", {url:importUrl});
});
tauri?.event?.listen("nexus-import", checkImport);

$("confirm-sub").addEventListener("close", () => {
  if ($("confirm-sub").returnValue === "delete") manage("remove_subscription", {id:deletingId});
});

const updateAction = $("update-action");
const updateFeedback = $("update-feedback");
let availableVersion = "";
let updateNotes = "";
let updateReady = false;
let updatePrompted = "";
let retryUpdate = false;
// A found update downloads quietly; once it is verified and ready, one prompt says
// what is new and installs it on one click.
async function prefetchUpdate(version) {
  try { await invoke("download_update"); } catch {
    // Not downloaded now: the 「安装」 button downloads and installs as before.
    if (version === availableVersion) updateFeedback.textContent = "有新版本 " + version + "，安装时会先断开连接";
    return;
  }
  if (version !== availableVersion) return;
  updateReady = true;
  updateFeedback.textContent = "新版本 " + version + " 已下载好，安装时会先断开连接";
  if (updatePrompted === version) return;
  updatePrompted = version;
  $("confirm-update-title").textContent = "新版本 " + version + " 已准备好";
  const notes = updateNotes.replace(/^- /gm, "• ").trim();
  $("update-notes").textContent = (notes ? notes + "\n\n" : "") + "安装时会先断开连接。";
  if (!document.querySelector("dialog[open]")) $("confirm-update").showModal();
}
$("confirm-update").addEventListener("close", () => {
  if ($("confirm-update").returnValue === "install") softwareUpdate(false);
});
async function softwareUpdate(automatic) {
  if (!invoke) return;
  updateAction.disabled = true;
  try {
    if (availableVersion) {
      updateFeedback.textContent = updateReady ? "正在安装…" : "正在下载更新…";
      await invoke("install_update");
    } else {
      if (!automatic) updateFeedback.textContent = "正在检查…";
      const found = await invoke("check_update");
      availableVersion = found?.version || "";
      updateNotes = found?.notes || "";
      updateReady = false;
      if (availableVersion) {
        updateAction.textContent = "安装";
        updateAction.classList.add("primary");
        updateFeedback.textContent = "有新版本 " + availableVersion + "，正在后台下载";
        prefetchUpdate(availableVersion);
      } else updateFeedback.textContent = "已是最新版本";
    }
  } catch (err) {
    updateFeedback.textContent = messages[err] || messages.update_check;
    if (err === "update_check" && !connected(snapshot[0])) {
      updateFeedback.textContent = "连接后再检查更新";
      retryUpdate = true;
    }
    if (err === "update_signature" || err === "update_check") {
      availableVersion = "";
      updateReady = false;
      updateAction.textContent = "检查更新";
      updateAction.classList.remove("primary");
    }
  } finally {
    updateAction.disabled = false;
  }
}
updateAction.addEventListener("click", () => softwareUpdate(false));
$("support").addEventListener("click", event => { event.preventDefault(); invoke?.("open_repository").catch(() => {}); });

// My servers: deploy a node with a root password, then manage who may use it.
let servers = [];
let serverId = "";
let ownerBusy = false;
let ownerOperation = 0;
let formKind = "deploy";
let devices = [];
let deviceTarget = null;
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const serverLabel = label => label.endsWith(":22") ? label.slice(0, -3) : label;
const chipValue = name => { const v = document.querySelector(`input[name="${name}"]:checked`)?.value; return v ? Number(v) : null; };

async function owner(fields, onPhase) {
  ownerBusy = true;
  serverControls();
  try {
    const id = await invoke("owner_start", fields);
    ownerOperation = id;
    for (;;) {
      await sleep(400);
      const {phase, error} = await invoke("owner_status", {operationId:id});
      onPhase?.(phase);
      if (phase === "done") return await invoke("owner_result", {operationId:id});
      if (phase === "failed" || phase === "cancelled") throw error || "owner_failed";
    }
  } finally {
    ownerOperation = 0;
    ownerBusy = false;
    serverControls();
  }
}

function serverFeedback(text, error) {
  const status = $("server-feedback");
  status.textContent = text;
  status.classList.toggle("error", !!error);
}
const ownerMessage = (err, managing) => err === "ssh_auth" && managing
  ? "服务器不认这台电脑的管理权了。点「添加服务器」，用 root 密码重新接管一次。"
  : messages[err] || messages.owner_failed;

function showServerView(view) {
  $("server-home").hidden = view !== "home";
  $("server-progress").hidden = view !== "progress";
  $("server-detail").hidden = view !== "detail";
  const server = servers.find(row => row.serverId === serverId);
  setText($("servers-title"), view === "detail" && server ? serverLabel(server.label) : "我的服务器");
  document.querySelector("main").scrollTop = 0;
}

function serverControls() {
  $("server-start").disabled = ownerBusy || !invoke;
  $("show-server-form").disabled = ownerBusy;
  $("make-invite").disabled = ownerBusy;
  $("devices-refresh").disabled = ownerBusy;
  for (const button of document.querySelectorAll("#server-list .server, #device-list .btn")) button.disabled = ownerBusy;
  $("servers-back").disabled = ownerBusy && !$("server-progress").hidden;
}

function setFormKind(kind) {
  formKind = kind;
  setText($("server-start"), kind === "bind" ? "接管" : "开始搭建");
}
function closeServerForm() {
  $("server-form").hidden = true;
  $("show-server-form").hidden = false;
  $("server-password").value = "";
  setFormKind("deploy");
}

function showServers() {
  const template = $("server-template").content.firstElementChild;
  const rows = servers.map((server, i) => {
    const row = template.cloneNode(true);
    row.querySelector("b").textContent = serverLabel(server.label);
    row.style.setProperty("--i", String(i));
    row.addEventListener("click", () => openServer(server.serverId));
    return row;
  });
  $("server-list").replaceChildren(...rows);
  $("server-list").hidden = !servers.length;
  $("server-empty").hidden = !!servers.length;
  setText($("servers-summary"), servers.length ? servers.length + " 台服务器 · 管理设备、邀请朋友" : "有一台 VPS 就行，点一下自动装好");
  setText($("to-servers").querySelector("b"), servers.length ? "我的服务器" : "用自己的服务器搭节点");
  serverControls();
}

async function loadServers() {
  if (!invoke || ownerBusy) return;
  try { servers = await owner({op:"list"}); }
  catch (err) { serverFeedback(ownerMessage(err), true); }
  showServers();
}

function openServers() {
  if (ownerBusy) return;
  serverFeedback("");
  showServerView("home");
  loadServers();
}

$("servers-back").addEventListener("click", () => {
  if (!$("server-home").hidden) location.hash = "nodes";
  else { serverFeedback(""); showServerView("home"); loadServers(); }
});
$("show-server-form").addEventListener("click", () => {
  $("server-form").hidden = false;
  $("show-server-form").hidden = true;
  serverFeedback("");
  $("server-address").focus();
});
$("server-form-cancel").addEventListener("click", () => { closeServerForm(); serverFeedback(""); showServers(); });

function progress(kind, phase) {
  const order = kind === "bind" ? ["connect", "enroll"] : ["connect", "install", "enroll"];
  // Deploy authorizes before installing and checks again after; "binding" keeps the current step.
  const at = {queued:"connect", connecting:"connect", binding: kind === "bind" ? "enroll" : null, installing:"install", enrolling:"enroll", done:"end"}[phase];
  if (at) {
    const index = at === "end" ? order.length : order.indexOf(at);
    for (const li of $("server-progress").querySelectorAll(".steps li")) {
      const i = order.indexOf(li.dataset.step);
      li.hidden = i < 0;
      li.className = i < index ? "done" : i === index ? "active" : "";
    }
  }
  setText($("progress-hint"), phase === "installing" ? "安装大约要 2 到 5 分钟，别关掉窗口" : "");
}

function startProgress(kind) {
  setText($("progress-title"), kind === "bind" ? "正在接管…" : "正在搭建…");
  setText($("server-progress").querySelector('[data-step="enroll"]'), kind === "bind" ? "接管管理权" : "让这台电脑加入");
  $("progress-cancel").hidden = false;
  $("progress-cancel").disabled = false;
  $("progress-invite").hidden = true;
  $("progress-connect").hidden = true;
  progress(kind, "queued");
  showServerView("progress");
}

async function addServer(kind, address, password) {
  serverFeedback("");
  startProgress(kind);
  try {
    const {pin} = await owner({op:"discover", address});
    const result = await owner({op:kind, address, pin, password}, phase => progress(kind, phase));
    password = "";
    serverId = result.serverId;
    $("server-address").value = "";
    closeServerForm();
    progress(kind, "done");
    $("progress-cancel").hidden = true;
    $("progress-invite").hidden = false;
    if (kind === "deploy") {
      setText($("progress-title"), "搭好了！这台电脑已经加入");
      source = "v2";
      localStorage.setItem("connectionSource", source);
      await readIdentity();
      render();
      $("progress-connect").hidden = false;
    } else setText($("progress-title"), "接管好了");
    servers = await owner({op:"list"}).catch(() => servers);
    showServers();
  } catch (err) {
    password = "";
    showServerView("home");
    if (err === "already_installed" && kind === "deploy") {
      $("confirm-bind").returnValue = "";
      $("confirm-bind").showModal();
      return;
    }
    serverFeedback(ownerMessage(err), err !== "cancelled");
  }
}

$("server-form").addEventListener("submit", event => {
  event.preventDefault();
  if ($("server-start").disabled) return;
  if (formKind === "deploy" && running(snapshot[0])) { serverFeedback("先在「连接」页断开，再开始搭建。", true); return; }
  const password = $("server-password").value;
  $("server-password").value = "";
  addServer(formKind, $("server-address").value.trim(), password);
});
$("confirm-bind").addEventListener("close", () => {
  if ($("confirm-bind").returnValue !== "bind") { closeServerForm(); showServers(); return; }
  // The password was cleared on purpose; ask once more rather than keep it in memory.
  setFormKind("bind");
  serverFeedback("再输一次 root 密码就能接管。");
  $("server-password").focus();
});
$("progress-cancel").addEventListener("click", async () => {
  if (!ownerOperation) return;
  $("progress-cancel").disabled = true;
  setText($("progress-title"), "正在取消…");
  try { await invoke("owner_cancel", {operationId:ownerOperation}); } catch {}
});
$("progress-connect").addEventListener("click", () => { location.hash = "home"; });
$("progress-invite").addEventListener("click", () => openServer(serverId));

function expiryText(device) {
  if (device.revoked) return "已停用";
  if (!device.expiryKnown) return "到期时间未知";
  if (device.expiresAt === null) return "永久可用";
  const end = new Date(device.expiresAt * 1000);
  if (end <= Date.now()) return "已过期";
  const days = Math.ceil((end - Date.now()) / 864e5);
  return end.toLocaleDateString("zh-CN") + " 到期" + (days <= 7 ? "，还剩 " + days + " 天" : "");
}

function showDevices() {
  const template = $("device-template").content.firstElementChild;
  const sorted = [...devices].sort((a, b) => a.revoked - b.revoked);
  const rows = sorted.map((device, i) => {
    const row = template.cloneNode(true);
    row.style.setProperty("--i", String(i));
    row.classList.toggle("revoked", device.revoked);
    row.querySelector("b").textContent = device.name;
    const small = row.querySelector("small");
    small.textContent = expiryText(device);
    small.classList.toggle("warn", !device.revoked && device.expiresAt !== null && device.expiresAt * 1000 - Date.now() < 7 * 864e5);
    row.querySelector(".renew").hidden = device.revoked;
    row.querySelector(".revoke").hidden = device.revoked;
    row.querySelector(".renew").addEventListener("click", () => {
      deviceTarget = device;
      setText($("renew-hint"), "「" + device.name + "」" + (device.expiresAt && device.expiresAt * 1000 > Date.now() ? "从到期那天往后加。" : "从今天开始算。"));
      $("confirm-renew").returnValue = "";
      $("confirm-renew").showModal();
    });
    row.querySelector(".revoke").addEventListener("click", () => {
      deviceTarget = device;
      setText($("revoke-hint"), "「" + device.name + "」会马上断开，以后也连不上了。想再用需要一条新的邀请。");
      $("confirm-revoke").returnValue = "";
      $("confirm-revoke").showModal();
    });
    return row;
  });
  if (!rows.length) {
    const empty = document.createElement("p");
    empty.className = "device-empty";
    empty.textContent = "还没有设备";
    rows.push(empty);
  }
  $("device-list").replaceChildren(...rows);
  const live = devices.filter(device => !device.revoked).length;
  setText($("device-meta"), live ? live + " 台" : "");
  serverControls();
}

async function loadDevices() {
  const button = $("devices-refresh");
  button.classList.add("spinning");
  try { devices = await owner({op:"devices", serverId}); showDevices(); }
  catch (err) { serverFeedback(ownerMessage(err, true), true); }
  finally { button.classList.remove("spinning"); }
}

function openServer(id) {
  serverId = id;
  serverFeedback("");
  $("invite-out").hidden = true;
  setText($("make-invite"), "生成邀请");
  $("make-invite").classList.add("primary");
  $("copy-invite").classList.remove("primary");
  devices = [];
  $("device-list").replaceChildren();
  setText($("device-meta"), "");
  showServerView("detail");
  loadDevices();
}
$("devices-refresh").addEventListener("click", loadDevices);

$("make-invite").addEventListener("click", async () => {
  serverFeedback("");
  setText($("make-invite"), "正在生成…");
  try {
    const {text} = await owner({op:"invite", serverId, days:chipValue("invite-days")});
    setText($("invite-text"), text);
    $("invite-out").hidden = false;
    setText($("make-invite"), "再生成一条");
    $("make-invite").classList.remove("primary");
    $("copy-invite").classList.add("primary");
    loadDevices();
  } catch (err) {
    setText($("make-invite"), "生成邀请");
    serverFeedback(ownerMessage(err, true), true);
  }
});
$("copy-invite").addEventListener("click", async () => {
  const label = $("copy-invite").lastChild;
  try {
    await navigator.clipboard.writeText($("invite-text").textContent);
    label.textContent = "已复制";
  } catch {
    getSelection().selectAllChildren($("invite-text"));
    label.textContent = "按 Ctrl+C";
  }
  setTimeout(() => { label.textContent = "复制"; }, 1800);
});

$("confirm-renew").addEventListener("close", async () => {
  if ($("confirm-renew").returnValue !== "renew" || !deviceTarget) return;
  const target = deviceTarget;
  try { await owner({op:"renew", serverId, accountId:target.accountId, days:chipValue("renew-days")}); serverFeedback("续好了"); }
  catch (err) { serverFeedback(ownerMessage(err, true), true); }
  loadDevices();
});
$("confirm-revoke").addEventListener("close", async () => {
  if ($("confirm-revoke").returnValue !== "revoke" || !deviceTarget) return;
  const target = deviceTarget;
  try { await owner({op:"revoke", serverId, deviceId:target.deviceId}); serverFeedback("已停用"); }
  catch (err) { serverFeedback(ownerMessage(err, true), true); }
  loadDevices();
});

navigate(false);
placeModePill();
// Pills are measured after fonts settle so their first position is exact.
document.fonts?.ready.then(() => { navigate(false); placeModePill(); });
softwareUpdate(true);
manage("subscriptions").then(checkImport).then(() => setTimeout(autoUpdateSubscriptions, 20e3));
if (location.hash === "#servers") openServers(); else loadServers();
refresh();

// One-click checkup: walks the path a connection takes and says, in plain words, where it stops.
let checking = false;
let checkupText = "";
function checkupTarget() {
  if (source === "subscription") {
    const sub = catalog.find(row => row.id === chosenSub);
    const node = sub?.nodes.find(item => item[0] === chosenNode);
    if (node) return {request:{subscriptionId:sub.id, nodeId:node[0]}, name:node[1], sub};
  } else if (identity) return {request:{v2:true}, name:"私人节点"};
  return {request:{}, name:""};
}
const span = seconds => seconds < 120 ? seconds + " 秒" : Math.round(seconds / 60) + " 分钟";
function checkupRows(target, r, connectedNow) {
  const rows = [];
  rows.push(r.network ? ["ok", "本机网络", "能正常上网"]
    : ["fail", "本机网络", "这台电脑上不了网。检查网线或 Wi-Fi，连上后再试。"]);
  if (r.skew !== undefined) {
    const off = Math.abs(r.skew), way = r.skew > 0 ? "快了 " : "慢了 ";
    rows.push(off < 30 ? ["ok", "系统时间", "时间准确"]
      : [off < 90 ? "warn" : "fail", "系统时间", "电脑时间" + way + span(off) + "，很多节点会因此连不上。打开 Windows 设置 → 时间和语言，点「立即同步」。"]);
  }
  if (!connectedNow) {
    rows.push(r.deadProxy ? ["fail", "系统代理", "系统代理还指向 127.0.0.1:" + r.deadProxy + "，但那个程序已经关了，所以网页打不开。", "fix"]
      : ["ok", "系统代理", "没有残留的代理设置"]);
  }
  if (target.sub) {
    const left = target.sub.expire > 0 ? target.sub.expire * 1000 - Date.now() : null;
    rows.push(left !== null && left <= 0 ? ["fail", "订阅", "订阅已经到期。续费后，在「订阅」页点「更新」。"]
      : target.sub.remaining === 0 ? ["fail", "订阅", "流量用完了。续费或等流量重置后，在「订阅」页点「更新」。"]
      : ["ok", "订阅", allowance(target.sub).parts.join(" · ") || "正常"]);
  }
  if (target.name) {
    const title = "节点 · " + target.name;
    if (r.dns === false) rows.push(["fail", title, "节点的域名解析不了。先在「订阅」页点「更新」；还不行就换个网络（比如手机热点）试试。"]);
    else if (r.reach === false) rows.push(["fail", title, "连不上节点的服务器。这个节点可能挂了或 IP 被封了，换一个节点试试。"]);
    else if (r.handshake === false) rows.push(["fail", title,
      target.request.v2 ? "私人节点没有回应。服务器可能关机了，或者 IP 被封了。"
      : r.udpBlocked ? "现在的网络封了 UDP，Hysteria2 这类节点用不了。换一个 VLESS、Trojan 之类的节点就行。"
      : r.quic ? "节点没有回应。可能节点挂了，或者这个网络限制了 UDP。换一个节点试试。"
      : "能连上服务器，但握手没通过。先在「订阅」页点「更新」；还不行多半是这条线路被干扰了，换一个节点。"]);
    else if (r.handshake) rows.push([r.latency > 2000 ? "warn" : "ok", title, "握手成功 · " + r.latency + " ms" + (r.latency > 2000 ? "，有点慢" : "")]);
  } else {
    rows.push(["warn", "节点", "还没选节点。先添加订阅，或粘贴朋友的邀请。"]);
  }
  if (r.through !== undefined) {
    rows.push(r.through ? ["ok", "通过 Nexus 打开网页", "能正常打开"]
      : ["fail", "通过 Nexus 打开网页", "节点能连上，但网页打不开。断开后重连一次，还不行就换个节点。"]);
  }
  return rows;
}
function showChecks(rows) {
  const list = $("checkup-list"), template = $("check-template").content.firstElementChild;
  list.replaceChildren(...rows.map(([state, title, detail, action], index) => {
    const row = template.cloneNode(true);
    row.classList.add(state);
    row.style.setProperty("--i", index);
    row.querySelector("b").textContent = title;
    row.querySelector("small").textContent = detail;
    if (action === "fix") {
      const fix = document.createElement("button");
      fix.type = "button";
      fix.className = "btn small";
      fix.textContent = "关掉它";
      fix.addEventListener("click", async () => {
        fix.disabled = true;
        try { await invoke("fix_dead_proxy"); }
        catch (error) { row.querySelector("small").textContent = messages[error] || messages.generic; return; }
        runCheckup();
      });
      row.append(fix);
    }
    return row;
  }));
}
async function runCheckup() {
  if (checking || !invoke) return;
  checking = true;
  const target = checkupTarget(), connectedNow = connected(snapshot[0]);
  const start = $("checkup-start"), summary = $("checkup-summary");
  start.disabled = true;
  summary.hidden = true;
  $("checkup-report").hidden = true;
  setText($("checkup-target"), target.name ? "检查这台电脑和「" + target.name + "」" : "检查这台电脑的网络");
  const steps = ["本机网络", "系统时间", ...(connectedNow ? [] : ["系统代理"]), ...(target.sub ? ["订阅"] : []), ...(target.name ? ["节点 · " + target.name] : []),
    ...(connectedNow ? ["通过 Nexus 打开网页"] : [])];
  showChecks(steps.map(title => ["testing", title, "检查中…"]));
  let rows;
  try {
    rows = checkupRows(target, await invoke("run_checkup", target.request), connectedNow);
  } catch (error) {
    rows = [["fail", "体检", messages[error] || messages.checkup_failed]];
  }
  showChecks(rows);
  const problems = rows.filter(row => row[0] !== "ok").length;
  summary.textContent = problems ? "发现 " + problems + " 个问题，按上面的提示处理。" : "全部正常。如果还有网站打不开，可以把结果发给我们。";
  summary.hidden = false;
  checkupText = "【一键体检】\n" + rows.map(([state, title, detail]) => ({ok:"✓", warn:"!", fail:"✗"})[state] + " " + title + "：" + detail).join("\n");
  $("checkup-report").hidden = false;
  start.textContent = "再检查一次";
  start.disabled = false;
  checking = false;
}
$("checkup-start").addEventListener("click", runCheckup);
// The result goes nowhere until the user reads it on the feedback page and presses 发送.
$("checkup-report").addEventListener("click", () => {
  const body = $("feedback-body");
  body.value = (body.value.trim() ? body.value.trim() + "\n\n" : "") + checkupText;
  body.value = body.value.slice(0, 2000);
  location.hash = "report";
});
window.addEventListener("hashchange", () => { if (location.hash === "#checkup") runCheckup(); });

// Feedback is sent only when the user presses 发送.
$("feedback-form").addEventListener("submit", async event => {
  event.preventDefault();
  const status = $("feedback-status"), send = $("feedback-send"), body = $("feedback-body");
  if (send.disabled || !body.value.trim()) return;
  if (!invoke) { status.textContent = messages.missing; return; }
  send.disabled = true;
  status.textContent = "正在发送…";
  try {
    await invoke("send_feedback", {body: body.value, contact: $("feedback-contact").value});
    body.value = "";
    status.textContent = "收到了，谢谢你的反馈！";
  } catch (error) {
    status.textContent = messages[error] || messages.feedback_failed;
  } finally {
    send.disabled = false;
  }
});
