//! Codex 会话日志解析（`~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl`）
//!
//! 保留三件决定数字准不准的事：
//!   1. 优先用 `last_token_usage`，只有缺失时才用 `total_token_usage` 的高水位差分；
//!   2. 同签名重复快照不重复计数；
//!   3. fork / 子代理会话重放的历史按签名前缀剔除。
//!
//! 性能要点：
//!   - 逐行流式读取（`BufReader::read_until`），避免整文件读入内存；
//!   - 行分类只读前 512 字节，避免对超大行整行扫描。

use super::{parse_ts_ms, Usage};
use crate::scanner::pricing::normalize_model;
use serde_json::Value;
use std::collections::{HashMap, HashSet};
use std::fs::File;
use std::io::{BufRead, BufReader};
use std::path::{Path, PathBuf};

const SAME_FLUSH_SLACK_MS: i64 = 100;
const HEAD_BYTES: usize = 512;

#[derive(Debug, Clone)]
pub struct Timing {
    pub latency_ms: i64,
    pub first_token_ms: Option<i64>,
}

#[derive(Debug, Clone)]
pub struct Event {
    pub sig: String,
    pub delta: Usage,
    pub model: String,
    pub ts: Option<i64>,
    pub timing: Option<Timing>,
    pub cache_write_1h: i64,
    /// Claude 日志里的 cwd，用于明细行的 title 提示
    pub project: Option<String>,
}

#[derive(Debug, Clone)]
pub struct ParsedFile {
    #[allow(dead_code)]
    pub path: PathBuf,
    pub thread_id: Option<String>,
    pub parent_id: Option<String>,
    pub events: Vec<Event>,
}

// ---------------------------------------------------------------- 工具

fn truncate_head(s: &str) -> &str {
    if s.len() <= HEAD_BYTES {
        return s;
    }
    let mut i = HEAD_BYTES;
    while i > 0 && !s.is_char_boundary(i) {
        i -= 1;
    }
    &s[..i]
}

/// 等价于 Rust 版 `head_str`：取 `"key":"value"` 里的 value（要求是字符串）
fn head_field<'a>(seg: &'a str, key: &str) -> Option<&'a str> {
    let marker = format!("\"{}\":\"", key);
    let at = seg.find(&marker)?;
    let rest = &seg[at + marker.len()..];
    let end = rest.find('"')?;
    Some(&rest[..end])
}

fn counter_keys_present(obj: &Value) -> bool {
    const KEYS: [&str; 6] = [
        "input_tokens",
        "cached_input_tokens",
        "cache_read_input_tokens",
        "output_tokens",
        "reasoning_output_tokens",
        "total_tokens",
    ];
    obj.as_object()
        .map(|m| KEYS.iter().any(|k| m.contains_key(*k)))
        .unwrap_or(false)
}

fn num_at(obj: &Value, key: &str) -> i64 {
    obj.get(key)
        .and_then(|v| v.as_i64().or_else(|| v.as_f64().map(|f| f as i64)))
        .unwrap_or(0)
}

pub fn parse_cumulative(obj: &Value) -> Option<Usage> {
    if !obj.is_object() || !counter_keys_present(obj) {
        return None;
    }
    let cached = if obj.get("cached_input_tokens").is_some() {
        num_at(obj, "cached_input_tokens")
    } else {
        num_at(obj, "cache_read_input_tokens")
    };
    Some(Usage {
        input: num_at(obj, "input_tokens"),
        cached,
        cache_write: num_at(obj, "cache_write_input_tokens"),
        output: num_at(obj, "output_tokens"),
    })
}

fn counters_sig(obj: &Value) -> Option<String> {
    if !obj.is_object() {
        return None;
    }
    let cached = {
        let a = num_at(obj, "cached_input_tokens");
        if a != 0 {
            a
        } else {
            num_at(obj, "cache_read_input_tokens")
        }
    };
    Some(format!(
        "{}/{}/{}",
        num_at(obj, "input_tokens"),
        cached,
        num_at(obj, "output_tokens")
    ))
}

/// 等价于 `parse_token_signature`：total + last 两份计数器指纹
fn parse_token_signature(info: &Value) -> Option<String> {
    let total = counters_sig(info.get("total_token_usage").unwrap_or(&Value::Null));
    let last = counters_sig(info.get("last_token_usage").unwrap_or(&Value::Null));
    if total.is_none() && last.is_none() {
        return None;
    }
    Some(format!(
        "{}|{}",
        total.unwrap_or_else(|| "-".into()),
        last.unwrap_or_else(|| "-".into())
    ))
}

fn is_zero(c: &Usage) -> bool {
    c.input == 0 && c.cached == 0 && c.cache_write == 0 && c.output == 0
}

fn compute_delta(prev: Option<&Usage>, cur: &Usage) -> Usage {
    match prev {
        None => *cur,
        Some(p) => Usage {
            input: (cur.input - p.input).max(0),
            cached: (cur.cached - p.cached).max(0),
            cache_write: (cur.cache_write - p.cache_write).max(0),
            output: (cur.output - p.output).max(0),
        },
    }
}

fn update_high_water(hw: &mut Usage, cur: &Usage) {
    hw.input = hw.input.max(cur.input);
    hw.cached = hw.cached.max(cur.cached);
    hw.cache_write = hw.cache_write.max(cur.cache_write);
    hw.output = hw.output.max(cur.output);
}

// ---------------------------------------------------------------- 计时

#[derive(Debug, Clone, Copy, PartialEq)]
enum LineKind {
    Boundary,
    ToolOutput,
    ModelOutput,
    TurnReset,
    UsageRecord,
    OutputItemStarted(i64),
}

/// 每行分类：只做字符串前缀判断，避免对每个大行都 JSON.parse
fn classify_line(line: &str) -> Option<(i64, LineKind)> {
    let head = truncate_head(line);
    let payload_at = head.find("\"payload\":{");
    let (envelope, payload) = match payload_at {
        Some(i) => (&head[..i], &head[i..]),
        None => (head, ""),
    };
    let ty = head_field(envelope, "type")?;

    let kind = if ty == "turn_context" {
        LineKind::Boundary
    } else if ty == "token_usage_record" {
        LineKind::UsageRecord
    } else if ty == "response_item" {
        let item_type = head_field(payload, "type")?;
        if item_type == "message" {
            if head_field(payload, "role") == Some("assistant") {
                LineKind::ModelOutput
            } else {
                LineKind::Boundary
            }
        } else if item_type == "reasoning" || item_type.ends_with("_call") {
            LineKind::ModelOutput
        } else if item_type.ends_with("_output") {
            LineKind::ToolOutput
        } else {
            return None;
        }
    } else if ty == "event_msg" {
        let sub = head_field(payload, "type")?;
        if sub == "task_started" || sub == "turn_aborted" {
            LineKind::TurnReset
        } else if sub == "item_completed" {
            let item_at = payload.find("\"item\":{")?;
            let item_type = head_field(&payload[item_at..], "type")?;
            if item_type != "Reasoning" && item_type != "AgentMessage" {
                return None;
            }
            let v: Value = serde_json::from_str(line).ok()?;
            let started = v.get("payload")?.get("started_at_ms")?.as_i64()?;
            let ms = parse_ts_ms(head_field(envelope, "timestamp")?)?;
            return Some((ms, LineKind::OutputItemStarted(started)));
        } else {
            return None;
        }
    } else {
        return None;
    };

    let ms = parse_ts_ms(head_field(envelope, "timestamp")?)?;
    Some((ms, kind))
}

/// Codex 日志没有请求级计时，靠事件顺序推：
/// 起点 = 这次请求第一个输出项之前最近的边界行；终点 = token_count / 最后输出项。
#[derive(Default)]
struct RequestTimer {
    last_boundary_ms: Option<i64>,
    last_token_count_ms: Option<i64>,
    request_start_ms: Option<i64>,
    last_model_output_ms: Option<i64>,
    tool_output_after_model_output_ms: Option<i64>,
    usage_record: Option<(i64, Usage)>,
    first_output_ms: Option<i64>,
}

fn max_opt(a: Option<i64>, b: Option<i64>) -> Option<i64> {
    match (a, b) {
        (Some(x), Some(y)) => Some(x.max(y)),
        (Some(x), None) => Some(x),
        (None, Some(y)) => Some(y),
        (None, None) => None,
    }
}

impl RequestTimer {
    fn observe(&mut self, line: &str) {
        let Some((ms, kind)) = classify_line(line) else {
            return;
        };
        match kind {
            LineKind::Boundary => {
                self.last_boundary_ms = max_opt(self.last_boundary_ms, Some(ms));
            }
            LineKind::ToolOutput => {
                self.last_boundary_ms = max_opt(self.last_boundary_ms, Some(ms));
                if self.last_model_output_ms.is_some() {
                    self.tool_output_after_model_output_ms = Some(ms);
                }
            }
            LineKind::ModelOutput => {
                // 旧布局会把上一次响应的输出项补写在它的 token_count 之后，忽略
                if self.request_start_ms.is_none() {
                    if let Some(tc) = self.last_token_count_ms {
                        if ms - tc <= SAME_FLUSH_SLACK_MS {
                            return;
                        }
                    }
                }
                if self.request_start_ms.is_none() {
                    self.request_start_ms = self.last_boundary_ms;
                }
                self.last_model_output_ms = Some(ms);
                self.tool_output_after_model_output_ms = None;
            }
            LineKind::UsageRecord => {
                self.usage_record = serde_json::from_str::<Value>(line)
                    .ok()
                    .and_then(|v| v.get("payload").and_then(|p| p.get("usage")).and_then(parse_cumulative))
                    .map(|u| (ms, u));
            }
            LineKind::TurnReset => {
                self.last_boundary_ms = max_opt(self.last_boundary_ms, Some(ms));
                self.request_start_ms = None;
                self.last_model_output_ms = None;
                self.tool_output_after_model_output_ms = None;
                self.first_output_ms = None;
            }
            LineKind::OutputItemStarted(started) => {
                self.first_output_ms = Some(match self.first_output_ms {
                    None => started,
                    Some(v) => v.min(started),
                });
            }
        }
    }

    /// 结算一次请求的耗时 / 首字，并把它作为下一次请求的起点
    fn finish_request(&mut self, token_count_ms: Option<i64>, last: Option<&Usage>) -> Option<Timing> {
        let start_ms = self.request_start_ms.or(self.last_boundary_ms);
        let first_output_ms = self.first_output_ms;

        let mut record_end_ms = None;
        if let Some((rec_ms, rec_usage)) = &self.usage_record {
            let matches = match last {
                None => true,
                Some(l) => {
                    rec_usage.input == l.input && rec_usage.cached == l.cached && rec_usage.output == l.output
                }
            };
            if matches {
                record_end_ms = Some(*rec_ms);
            }
        }

        let mut waited_for_tools = false;
        if let Some(t) = self.tool_output_after_model_output_ms {
            waited_for_tools = match token_count_ms {
                Some(tc) => tc - t <= SAME_FLUSH_SLACK_MS,
                None => true,
            };
        }

        let end_ms = record_end_ms.or(if waited_for_tools {
            self.last_model_output_ms
        } else {
            token_count_ms
        });

        self.last_boundary_ms = max_opt(self.last_boundary_ms, token_count_ms);
        self.last_token_count_ms = token_count_ms;
        self.request_start_ms = None;
        self.last_model_output_ms = None;
        self.tool_output_after_model_output_ms = None;
        self.usage_record = None;
        self.first_output_ms = None;

        let (start_ms, end_ms) = (start_ms?, end_ms?);
        let latency_ms = end_ms - start_ms;
        if latency_ms <= 0 || latency_ms > 6 * 3600 * 1000 {
            return None;
        }
        let first_token_ms = first_output_ms.and_then(|f| {
            let ttft = f - start_ms;
            if ttft > 0 && ttft <= latency_ms {
                Some(ttft)
            } else {
                None
            }
        });
        Some(Timing {
            latency_ms,
            first_token_ms,
        })
    }
}

// ---------------------------------------------------------------- 单文件解析

pub fn parse_file(path: &Path) -> Option<ParsedFile> {
    let file = File::open(path).ok()?;
    let mut reader = BufReader::with_capacity(64 * 1024, file);
    let mut buf: Vec<u8> = Vec::with_capacity(4096);

    let mut events: Vec<Event> = Vec::new();
    let mut record_events: Vec<Event> = Vec::new();

    let mut model = String::new();
    let mut high_water: Option<Usage> = None;
    let mut prev_sig: Option<String> = None;
    let mut sig_by_source: HashMap<String, String> = HashMap::new();
    let mut pending_usage: Option<(Usage, Option<i64>, String)> = None;
    let mut thread_id: Option<String> = None;
    let mut parent_id: Option<String> = None;
    let mut meta_seen = false;
    let mut timer = RequestTimer::default();

    loop {
        buf.clear();
        let n = reader.read_until(b'\n', &mut buf).ok()?;
        if n == 0 {
            break;
        }
        let raw = String::from_utf8_lossy(&buf);
        let line = raw.trim_end_matches(['\r', '\n']);
        if line.len() < 8 {
            continue;
        }

        timer.observe(line);

        let has_event_msg = line.contains("\"event_msg\"");
        let has_turn_ctx = line.contains("\"turn_context\"");
        let has_meta = line.contains("\"session_meta\"");
        let has_record = line.contains("\"token_usage_record\"");
        if !has_event_msg && !has_turn_ctx && !has_meta && !has_record {
            continue;
        }
        if has_event_msg && !line.contains("\"token_count\"") && !line.contains("\"thread_settings_applied\"") {
            continue;
        }

        let Ok(value) = serde_json::from_str::<Value>(line) else {
            continue;
        };
        let Some(ty) = value.get("type").and_then(|v| v.as_str()) else {
            continue;
        };

        match ty {
            "session_meta" if !meta_seen => {
                meta_seen = true;
                let payload = value.get("payload").unwrap_or(&Value::Null);
                thread_id = payload
                    .get("id")
                    .or_else(|| payload.get("thread_id"))
                    .or_else(|| payload.get("threadId"))
                    .and_then(|v| v.as_str())
                    .map(|s| s.to_string());
                let forked_from = payload.get("forked_from_id").and_then(|v| v.as_str());
                let spawned_from = payload
                    .get("source")
                    .and_then(|s| s.get("subagent"))
                    .and_then(|s| s.get("thread_spawn"))
                    .and_then(|s| s.get("parent_thread_id"))
                    .and_then(|v| v.as_str());
                parent_id = match (forked_from, spawned_from) {
                    (Some(a), Some(b)) if a != b => None,
                    (Some(a), _) => Some(a.to_string()),
                    (None, Some(b)) => Some(b.to_string()),
                    (None, None) => None,
                };
            }
            "turn_context" => {
                let payload = value.get("payload").unwrap_or(&Value::Null);
                let m = payload
                    .get("model")
                    .and_then(|v| v.as_str())
                    .or_else(|| payload.get("info").and_then(|i| i.get("model")).and_then(|v| v.as_str()));
                if let Some(m) = m {
                    if !m.trim().is_empty() {
                        model = normalize_model(m);
                    }
                }
            }
            "event_msg" => {
                let Some(payload) = value.get("payload") else {
                    continue;
                };
                let sub = payload.get("type").and_then(|v| v.as_str()).unwrap_or("");
                if sub == "thread_settings_applied" {
                    if let Some(m) = payload
                        .get("thread_settings")
                        .and_then(|t| t.get("model"))
                        .and_then(|v| v.as_str())
                    {
                        if !m.trim().is_empty() {
                            model = normalize_model(m);
                        }
                    }
                    continue;
                }
                if sub != "token_count" {
                    continue;
                }
                let Some(info) = payload.get("info") else {
                    continue;
                };
                if !info.is_object() {
                    continue;
                }
                let Some(signature) = parse_token_signature(info) else {
                    continue;
                };
                let info_model = info
                    .get("model")
                    .or_else(|| info.get("model_name"))
                    .or_else(|| payload.get("model"))
                    .and_then(|v| v.as_str());
                if let Some(m) = info_model {
                    if !m.trim().is_empty() {
                        model = normalize_model(m);
                    }
                }

                let total = info.get("total_token_usage").and_then(parse_cumulative);
                let last = info.get("last_token_usage").and_then(parse_cumulative);

                if let Some((p_usage, p_ts, p_model)) = pending_usage.take() {
                    let covered = last
                        .as_ref()
                        .map(|l| l.input == p_usage.input && l.cached == p_usage.cached && l.output == p_usage.output)
                        .unwrap_or(false);
                    if !covered && last.as_ref().map(is_zero).unwrap_or(false) && !is_zero(&p_usage) {
                        record_events.push(Event {
                            sig: format!("rec:{}/{}/{}", p_usage.input, p_usage.cached, p_usage.output),
                            delta: p_usage,
                            model: p_model,
                            ts: p_ts,
                            timing: None,
                            cache_write_1h: 0,
                            project: None,
                        });
                    }
                }

                if total.is_none() && last.is_none() {
                    continue;
                }

                let source = payload
                    .get("rate_limits")
                    .and_then(|r| r.get("limit_id"))
                    .and_then(|v| v.as_str())
                    .unwrap_or("");
                let duplicate = total.is_some()
                    && (sig_by_source.get(source) == Some(&signature) || prev_sig.as_deref() == Some(&signature));
                if total.is_some() {
                    sig_by_source.insert(source.to_string(), signature.clone());
                }
                prev_sig = Some(signature.clone());

                let mut delta = if duplicate {
                    Usage::default()
                } else if let Some(l) = last {
                    l
                } else if let Some(t) = total {
                    compute_delta(high_water.as_ref(), &t)
                } else {
                    Usage::default()
                };
                if let Some(t) = &total {
                    match &mut high_water {
                        Some(hw) => update_high_water(hw, t),
                        None => high_water = Some(*t),
                    }
                }

                // 缓存读写都是 input 的子集，夹紧防止脏日志把成本算歪
                delta.cached = delta.cached.min(delta.input);
                delta.cache_write = delta.cache_write.min(delta.input - delta.cached);

                let zero = is_zero(&delta);
                let ts = parse_ts_ms(value.get("timestamp").and_then(|v| v.as_str()).unwrap_or(""));
                let timing = if zero { None } else { timer.finish_request(ts, last.as_ref()) };

                if !zero {
                    events.push(Event {
                        sig: signature,
                        delta,
                        model: model.clone(),
                        ts,
                        timing,
                        cache_write_1h: 0,
                        project: None,
                    });
                }
            }
            "token_usage_record" => {
                let Some(payload) = value.get("payload") else {
                    continue;
                };
                let Some(usage) = payload.get("usage").and_then(parse_cumulative) else {
                    continue;
                };
                if is_zero(&usage) {
                    continue;
                }
                pending_usage = Some((
                    usage,
                    parse_ts_ms(value.get("timestamp").and_then(|v| v.as_str()).unwrap_or("")),
                    model.clone(),
                ));
            }
            _ => {}
        }
    }

    events.append(&mut record_events);
    Some(ParsedFile {
        path: path.to_path_buf(),
        thread_id,
        parent_id,
        events,
    })
}

// ---------------------------------------------------------------- fork 重放剔除

/// 子会话按顺序在父会话签名序列里找匹配，返回重放前缀长度
fn matching_replay_prefix(child: &[Event], parent_sigs: &[String]) -> usize {
    let mut offset = 0usize;
    let mut matched = 0usize;
    for ev in child {
        let mut found = None;
        for (j, sig) in parent_sigs.iter().enumerate().skip(offset) {
            if sig == &ev.sig {
                found = Some(j);
                break;
            }
        }
        let Some(j) = found else { break };
        offset = j + 1;
        matched += 1;
    }
    matched
}

/// 两遍处理：先解析得到每个线程的事件，再按 fork 关系剔除重放前缀
pub fn resolve_forked_events(parsed: &[ParsedFile]) -> Vec<Event> {
    let mut by_thread: HashMap<String, usize> = HashMap::new();
    for (i, p) in parsed.iter().enumerate() {
        if let Some(t) = &p.thread_id {
            by_thread.entry(t.to_lowercase()).or_insert(i);
        }
    }

    let mut resolved: HashMap<usize, Vec<Event>> = HashMap::new();
    let mut resolving: HashSet<usize> = HashSet::new();

    fn resolve(
        i: usize,
        parsed: &[ParsedFile],
        by_thread: &HashMap<String, usize>,
        resolved: &mut HashMap<usize, Vec<Event>>,
        resolving: &mut HashSet<usize>,
    ) -> Vec<Event> {
        if let Some(v) = resolved.get(&i) {
            return v.clone();
        }
        if resolving.contains(&i) {
            return parsed[i].events.clone();
        }
        resolving.insert(i);

        let mut events = parsed[i].events.clone();
        if let Some(pid) = &parsed[i].parent_id {
            if let Some(&pi) = by_thread.get(&pid.to_lowercase()) {
                if pi != i {
                    let parent_events = resolve(pi, parsed, by_thread, resolved, resolving);
                    let parent_sigs: Vec<String> = parent_events.iter().map(|e| e.sig.clone()).collect();
                    let prefix = matching_replay_prefix(&events, &parent_sigs);
                    if prefix > 0 {
                        events.drain(..prefix);
                    }
                }
            }
        }
        resolving.remove(&i);
        resolved.insert(i, events.clone());
        events
    }

    let mut all = Vec::new();
    for i in 0..parsed.len() {
        all.extend(resolve(i, parsed, &by_thread, &mut resolved, &mut resolving));
    }
    all
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn head_field_reads_string_value() {
        let seg = r#"{"type":"event_msg","payload":{"type":"token_count"}}"#;
        assert_eq!(head_field(seg, "type"), Some("event_msg"));
        assert_eq!(head_field(seg, "missing"), None);
    }

    #[test]
    fn signature_keeps_total_and_last() {
        let v: Value = serde_json::from_str(
            r#"{"total_token_usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":2}}"#,
        )
        .unwrap();
        assert_eq!(parse_token_signature(&v).as_deref(), Some("10/4/2|-"));
    }
}
