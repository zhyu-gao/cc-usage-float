//! 从 models.dev 同步定价表
//!
//! 规则：
//!  - 同名模型按 provider 优先级取官方价；
//!  - 只取基础档，大上下文阶梯价不参与；
//!  - `overrides` 里的手改条目优先级最高，重跑不会被覆盖。

use crate::state::{self, AppState};
use chrono::{SecondsFormat, Utc};
use serde_json::{json, Map, Value};
use std::time::Duration;
use tauri::{AppHandle, Manager};
use tauri_plugin_dialog::{DialogExt, MessageDialogKind};

const PROVIDER_PRIORITY: [&str; 11] = [
    "openai",
    "anthropic",
    "google",
    "xai",
    "deepseek",
    "qwen",
    "moonshotai",
    "zhipuai",
    "minimax",
    "mistral",
    "groq",
];

fn provider_rank(id: &str) -> usize {
    PROVIDER_PRIORITY
        .iter()
        .position(|p| *p == id)
        .unwrap_or(PROVIDER_PRIORITY.len())
}

fn agent() -> ureq::Agent {
    let mut builder = ureq::AgentBuilder::new().timeout(Duration::from_secs(60));

    // ureq 只开 native-tls 特性时，默认仍是「无 TLS」的快捷路径：
    // https 必须把 connector 显式挂到 Agent 上，否则报 no TLS backend is configured。
    match native_tls::TlsConnector::builder().build() {
        Ok(tls) => {
            builder = builder.tls_connector(std::sync::Arc::new(tls));
        }
        Err(e) => eprintln!("TLS 初始化失败: {}", e),
    }

    let proxy = std::env::var("HTTPS_PROXY")
        .or_else(|_| std::env::var("https_proxy"))
        .or_else(|_| std::env::var("HTTP_PROXY"));
    if let Ok(p) = proxy {
        if let Ok(px) = ureq::Proxy::new(&p) {
            builder = builder.proxy(px);
        }
    }
    builder.build()
}

pub fn run(app: AppHandle) {
    let file = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        g.pricing_file.clone()
    };

    match sync(&file) {
        Ok(count) => {
            state::reload_pricing(&app);
            state::refresh_all(&app);
            app.dialog()
                .message(format!("定价表已更新，共 {} 个模型", count))
                .title("定价同步")
                .kind(MessageDialogKind::Info)
                .show(|_| {});
        }
        Err(e) => {
            app.dialog()
                .message(format!("定价同步失败：{}", e))
                .title("定价同步")
                .kind(MessageDialogKind::Error)
                .show(|_| {});
        }
    }
}

/// 同步到指定 pricing.json；返回写入的模型数。CLI 与菜单共用这一条路径。
pub fn sync(file: &std::path::Path) -> Result<usize, String> {
    let body: Value = agent()
        .get("https://models.dev/api.json")
        .call()
        .map_err(|e| format!("请求 models.dev 失败: {}", e))?
        .into_json()
        .map_err(|e| format!("解析 models.dev 响应失败: {}", e))?;

    let existing: Value = std::fs::read_to_string(file)
        .ok()
        .and_then(|t| serde_json::from_str(&t).ok())
        .unwrap_or_else(|| json!({}));
    let overrides = existing
        .get("overrides")
        .and_then(|o| o.as_object())
        .cloned()
        .unwrap_or_default();
    let usd_to_cny = existing
        .get("usdToCny")
        .and_then(|v| v.as_f64())
        .unwrap_or(7.2);

    let mut providers: Vec<(usize, String)> = body
        .as_object()
        .map(|m| m.keys().map(|k| (provider_rank(k), k.clone())).collect())
        .unwrap_or_default();
    providers.sort_by_key(|(rank, _)| *rank);

    let mut picked: Map<String, Value> = Map::new();
    for (_, pid) in &providers {
        let Some(models) = body
            .get(pid)
            .and_then(|p| p.get("models"))
            .and_then(|m| m.as_object())
        else {
            continue;
        };
        for (id, m) in models {
            let Some(cost) = m.get("cost") else { continue };
            let Some(input) = cost.get("input").and_then(|v| v.as_f64()) else {
                continue;
            };
            let key = id.to_lowercase();
            let entry = json!({
                "name": m.get("name").and_then(|v| v.as_str()).unwrap_or(&key),
                "input": input,
                "output": cost.get("output").and_then(|v| v.as_f64()).unwrap_or(0.0),
                "cacheRead": cost.get("cache_read").and_then(|v| v.as_f64()).unwrap_or(0.0),
                "cacheWrite": cost.get("cache_write").and_then(|v| v.as_f64()).unwrap_or(0.0),
                "provider": pid,
            });
            match picked.get(&key) {
                None => {
                    picked.insert(key, entry);
                }
                Some(prev) => {
                    let prev_input = prev.get("input").and_then(|v| v.as_f64()).unwrap_or(0.0);
                    if prev_input == 0.0 && input > 0.0 {
                        picked.insert(key, entry);
                    }
                }
            }
        }
    }

    // 里层用 effort 后缀区分档位、外层没有的，补一个无后缀别名
    let snapshot: Vec<(String, Value)> = picked.iter().map(|(k, v)| (k.clone(), v.clone())).collect();
    for (key, v) in snapshot {
        for suf in ["-xhigh", "-high", "-medium", "-low", "-minimal"] {
            if let Some(base) = key.strip_suffix(suf) {
                if !picked.contains_key(base) {
                    let mut alias = v.clone();
                    if let Some(name) = alias.get("name").and_then(|n| n.as_str()) {
                        let trimmed = name
                            .trim_end_matches(suf)
                            .trim_end_matches(&suf.to_uppercase())
                            .to_string();
                        alias["name"] = json!(trimmed);
                    }
                    picked.insert(base.to_string(), alias);
                }
                break;
            }
        }
    }

    for (k, v) in &overrides {
        picked.insert(k.to_lowercase(), v.clone());
    }

    let mut keys: Vec<&String> = picked.keys().collect();
    keys.sort();
    let mut models = Map::new();
    for k in keys {
        models.insert(k.clone(), picked.get(k).cloned().unwrap_or(Value::Null));
    }
    let count = models.len();

    let out = json!({
        "_comment": "单位 USD / 100万 tokens。input=新增输入 output=输出 cacheRead=缓存命中 cacheWrite=缓存写入。由 Rust 端从 models.dev 生成；overrides 里的条目重跑不会丢，可自行改价。",
        "updatedAt": Utc::now().to_rfc3339_opts(SecondsFormat::Millis, true),
        "currency": "USD",
        "usdToCny": usd_to_cny,
        "overrides": overrides,
        "models": models,
    });

    let text = serde_json::to_string_pretty(&out).map_err(|e| e.to_string())?;
    if let Some(parent) = file.parent() {
        if !parent.as_os_str().is_empty() {
            std::fs::create_dir_all(parent)
                .map_err(|e| format!("创建目录 {} 失败: {}", parent.display(), e))?;
        }
    }
    std::fs::write(file, text).map_err(|e| format!("写入 {} 失败: {}", file.display(), e))?;
    Ok(count)
}
