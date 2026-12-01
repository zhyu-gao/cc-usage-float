//! 定价表与成本计算，语义与 cc-switch 对齐：
//!   1. Codex / OpenAI 风格的 `input_tokens` 已包含 cached 与 cache_write，计费前必须扣掉；
//!   2. Claude / Anthropic 的 `input_tokens` 不含缓存，直接使用。

use serde::Deserialize;
use std::collections::HashMap;
use std::path::Path;

/// 这些 app 的 input_tokens 包含 cache_read / cache_write（镜像上游 CACHE_INCLUSIVE_APP_TYPES）
pub fn cache_inclusive(app_type: &str) -> bool {
    matches!(app_type, "codex" | "gemini" | "grokbuild")
}

const EFFORT_SUFFIXES: [&str; 6] = ["-xhigh", "-high", "-medium", "-low", "-minimal", "-none"];

#[derive(Debug, Clone, Default, Deserialize)]
#[allow(dead_code)]
pub struct PricingEntry {
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub input: f64,
    #[serde(default)]
    pub output: f64,
    #[serde(default, rename = "cacheRead")]
    pub cache_read: f64,
    #[serde(default, rename = "cacheWrite")]
    pub cache_write: f64,
    #[serde(default)]
    pub provider: Option<String>,
    #[serde(default)]
    pub overrides: Option<serde_json::Value>,
}

#[derive(Debug, Clone, Default)]
#[allow(dead_code)]
pub struct PricingTable {
    pub models: HashMap<String, PricingEntry>,
    pub usd_to_cny: f64,
    pub currency: String,
}

#[derive(Debug, Clone, Copy, Default)]
pub struct Cost {
    pub total: f64,
}

#[derive(Debug, Deserialize)]
struct RawTable {
    #[serde(default)]
    models: HashMap<String, PricingEntry>,
    #[serde(default, rename = "usdToCny")]
    usd_to_cny: Option<f64>,
    #[serde(default)]
    currency: Option<String>,
    #[serde(default)]
    overrides: Option<serde_json::Map<String, serde_json::Value>>,
}

fn empty_table() -> PricingTable {
    PricingTable {
        models: HashMap::new(),
        usd_to_cny: 7.2,
        currency: "USD".into(),
    }
}

/// 读取定价表；失败时返回默认值（汇率 7.2、空模型表），与原实现的降级行为一致
pub fn load(file: &Path) -> PricingTable {
    match std::fs::read_to_string(file) {
        Ok(t) => parse_str(&t),
        Err(e) => {
            eprintln!("定价表读取失败 {}: {}", file.display(), e);
            empty_table()
        }
    }
}

/// 直接解析一段 JSON，供内置定价表（`include_str!`）使用
pub fn parse_str(text: &str) -> PricingTable {
    let raw: RawTable = match serde_json::from_str(text) {
        Ok(r) => r,
        Err(e) => {
            eprintln!("定价表解析失败: {}", e);
            return empty_table();
        }
    };
    let mut models: HashMap<String, PricingEntry> = raw
        .models
        .into_iter()
        .filter(|(k, _)| !k.is_empty())
        .map(|(k, v)| (k.to_lowercase(), v))
        .collect();
    // overrides 优先，且与 models 同等对待
    if let Some(ov) = raw.overrides {
        for (k, v) in ov {
            if k.is_empty() {
                continue;
            }
            if let Ok(entry) = serde_json::from_value::<PricingEntry>(v) {
                models.insert(k.to_lowercase(), entry);
            }
        }
    }
    PricingTable {
        models,
        usd_to_cny: raw.usd_to_cny.unwrap_or(7.2),
        currency: raw.currency.unwrap_or_else(|| "USD".into()),
    }
}

fn is_date_suffix(s: &str) -> bool {
    // -YYYY-MM-DD
    let b = s.as_bytes();
    b.len() == 11
        && b[0] == b'-'
        && b[1..5].iter().all(|c| c.is_ascii_digit())
        && b[5] == b'-'
        && b[6..8].iter().all(|c| c.is_ascii_digit())
        && b[8] == b'-'
        && b[9..11].iter().all(|c| c.is_ascii_digit())
}

fn is_compact_date_suffix(s: &str) -> bool {
    // -YYYYMMDD
    let b = s.as_bytes();
    b.len() == 9 && b[0] == b'-' && b[1..].iter().all(|c| c.is_ascii_digit())
}

/// 归一化模型名：小写 -> 剥离 provider/ 前缀 -> 剥离 -YYYY-MM-DD 与 -YYYYMMDD 后缀
pub fn normalize_model(raw: &str) -> String {
    let mut name = raw.trim().to_lowercase();
    if name.is_empty() {
        return name;
    }
    if let Some(i) = name.rfind('/') {
        name = name[i + 1..].to_string();
    }
    if name.len() > 11 && is_date_suffix(&name[name.len() - 11..]) {
        name.truncate(name.len() - 11);
    }
    if name.len() > 9 && is_compact_date_suffix(&name[name.len() - 9..]) {
        name.truncate(name.len() - 9);
    }
    name
}

/// 查价：精确 -> 去 effort 后缀 -> 去版本锚点（:free 之类）-> 最长前缀匹配
pub fn find_pricing<'a>(table: &'a PricingTable, model_id: &str) -> Option<(&'a str, &'a PricingEntry)> {
    let name = normalize_model(model_id);
    if name.is_empty() {
        return None;
    }
    if let Some((k, v)) = table.models.get_key_value(&name) {
        return Some((k.as_str(), v));
    }
    for suf in EFFORT_SUFFIXES {
        if let Some(base) = name.strip_suffix(suf) {
            if let Some((k, v)) = table.models.get_key_value(base) {
                return Some((k.as_str(), v));
            }
        }
    }
    if let Some(colon) = name.find(':') {
        if colon > 0 {
            let base = &name[..colon];
            if let Some((k, v)) = table.models.get_key_value(base) {
                return Some((k.as_str(), v));
            }
        }
    }
    let mut best: Option<(&String, &PricingEntry)> = None;
    for (k, v) in table.models.iter() {
        if !k.is_empty() && name.starts_with(k.as_str()) && best.map_or(true, |(bk, _)| k.len() > bk.len()) {
            best = Some((k, v));
        }
    }
    best.map(|(k, v)| (k.as_str(), v))
}

/// 计算单次请求成本
pub fn compute_cost(app_type: &str, usage: &super::Usage, pricing: Option<&PricingEntry>) -> Cost {
    let Some(p) = pricing else {
        return Cost { total: 0.0 };
    };
    let m = 1_000_000.0;
    let cached = usage.cached as f64;
    let cache_write = usage.cache_write as f64;
    let billable_input = if cache_inclusive(app_type) {
        (usage.input as f64 - cached - cache_write).max(0.0)
    } else {
        usage.input as f64
    };
    let total = (billable_input * p.input
        + usage.output as f64 * p.output
        + cached * p.cache_read
        + cache_write * p.cache_write)
        / m;
    Cost { total }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_str_normalizes_keys_and_applies_overrides() {
        let json = r#"{
            "models": {
                "GPT-5": { "input": 2.0, "output": 10.0 },
                "": { "input": 99.0, "output": 99.0 }
            },
            "overrides": {
                "GPT-5": { "input": 1.5, "output": 8.0 }
            }
        }"#;
        let table = parse_str(json);
        let (_, entry) = find_pricing(&table, "openai/gpt-5-2026-01-01").expect("should match gpt-5");
        assert_eq!(entry.input, 1.5);
        assert!(find_pricing(&table, "unpriced-model").is_none());
    }
}
