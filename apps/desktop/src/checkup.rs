use std::{
    io::{Read, Write},
    sync::{mpsc, Mutex},
    thread,
    time::{Duration, Instant},
};
use tauri::ipc::{InvokeBody, Request};

static CHECKING: Mutex<()> = Mutex::new(());
const FIELDS: [&str; 9] = [
    "network", "skew", "dns", "reach", "handshake", "latency", "quic", "udpBlocked", "through",
];

fn run(line: String, deadline: Instant) -> Result<serde_json::Value, &'static str> {
    let _check = CHECKING.try_lock().map_err(|_| "checkup_busy")?;
    let _guard = super::updates::REQUESTS
        .try_read()
        .map_err(|_| "update_busy")?;
    let mut child = super::spawn_core()?;
    let mut output = child.stdout.take().unwrap();
    let (send, recv) = mpsc::channel();
    thread::spawn(move || {
        let mut bytes = Vec::new();
        let result = output.by_ref().take(4097).read_to_end(&mut bytes);
        let _ = send.send(result.map(|_| bytes));
    });
    let reply = writeln!(child.stdin.take().unwrap(), "{line}")
        .ok()
        .and_then(|_| {
            recv.recv_timeout(deadline.saturating_duration_since(Instant::now()))
                .ok()
        })
        .and_then(Result::ok)
        .filter(|bytes| bytes.len() <= 4096);
    if reply.is_none() {
        let _ = child.kill();
    }
    let status = child.wait().map_err(|_| "checkup_failed")?;
    let reply = reply.ok_or("checkup_failed")?;
    if !status.success() {
        return Err(super::error_label(
            std::str::from_utf8(&reply).unwrap_or("").trim_end(),
        ));
    }
    let value: serde_json::Value = serde_json::from_slice(&reply).map_err(|_| "checkup_failed")?;
    let fields = value.as_object().ok_or("checkup_failed")?;
    if !fields.iter().all(|(key, v)| {
        FIELDS.contains(&key.as_str()) && (v.is_boolean() || v.as_i64().is_some_and(|n| n.abs() < 1 << 40))
    }) {
        return Err("checkup_failed");
    }
    Ok(value)
}

/// Checks this computer's network, the clock and the chosen node, and, while
/// connected, a page through Nexus. Nothing leaves the computer except these probes.
#[tauri::command]
pub(super) async fn run_checkup(request: Request<'_>) -> Result<serde_json::Value, &'static str> {
    let deadline = Instant::now() + Duration::from_secs(16);
    let InvokeBody::Json(body) = request.body() else {
        return Err("invalid_request");
    };
    let id = |key: &str| {
        body.get(key)
            .and_then(|v| v.as_str())
            .filter(|id| super::subscriptions::valid_id(id))
    };
    let port = {
        let core = super::CORE.lock().unwrap();
        if matches!(core.status, "h3" | "h2" | "subscription") {
            core.http
        } else {
            0
        }
    };
    let mut line = serde_json::json!({"action": "checkup", "httpPort": port});
    if body.get("v2").and_then(|v| v.as_bool()) == Some(true) {
        line["v2"] = true.into();
    } else if let (Some(sub), Some(node)) = (id("subscriptionId"), id("nodeId")) {
        line["subscriptionId"] = sub.into();
        line["nodeId"] = node.into();
    }
    let line = line.to_string();
    let mut result = tauri::async_runtime::spawn_blocking(move || run(line, deadline))
        .await
        .map_err(|_| "checkup_failed")??;
    if port == 0 {
        if let Some(leftover) = super::system_proxy::dead_local_proxy() {
            result["deadProxy"] = leftover.into();
        }
    }
    Ok(result)
}

/// Turns off a system proxy left behind by another app, after the user asked.
#[tauri::command]
pub(super) fn fix_dead_proxy() -> Result<(), &'static str> {
    super::system_proxy::clear_dead_local_proxy()
}
