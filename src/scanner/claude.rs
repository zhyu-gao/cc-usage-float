//! Claude Code 会话日志解析（`~/.claude/projects/<cwd>/<session>.jsonl`）
//!
//! 与 Codex 的差别：
//!   - 一行一条消息，assistant 消息直接带 `message.usage`，无需差分；
//!   - 同一条消息可能被重复写入，按 `message.id` 去重；
//!   - 缓存写入区分 5m / 1h 两档，1h 写入按定价表的 1.6 倍计。

use super::codex::Event;
use super::{parse_ts_ms, Usage};
use crate::scanner::pricing::normalize_model;
use serde_json::Value;
use std::collections::HashSet;
use std::fs::File;
use std::io::{BufRead, BufReader};
use std::path::Path;

fn num(v: Option<&Value>) -> i64 {
    v.and_then(|v| v.as_i64().or_else(|| v.as_f64().map(|f| f as i64)))
        .unwrap_or(0)
}

pub fn parse_file(path: &Path) -> Vec<Event> {
    let Ok(file) = File::open(path) else {
        return Vec::new();
    };
    let mut reader = BufReader::with_capacity(64 * 1024, file);
    let mut buf: Vec<u8> = Vec::with_capacity(4096);
    let mut events: Vec<Event> = Vec::new();
    let mut seen: HashSet<String> = HashSet::new();

    loop {
        buf.clear();
        let Ok(n) = reader.read_until(b'\n', &mut buf) else {
            break;
        };
        if n == 0 {
            break;
        }
        let raw = String::from_utf8_lossy(&buf);
        let line = raw.trim_end_matches(['\r', '\n']);
        if line.len() < 10 || !line.contains("\"usage\"") {
            continue;
        }
        let Ok(v) = serde_json::from_str::<Value>(line) else {
            continue;
        };
        if v.get("type").and_then(|t| t.as_str()) != Some("assistant") {
            continue;
        }
        let Some(msg) = v.get("message") else { continue };
        let Some(u) = msg.get("usage") else { continue };

        let model = msg.get("model").and_then(|m| m.as_str()).unwrap_or("");
        if model == "<synthetic>" {
            continue;
        }

        let input = num(u.get("input_tokens"));
        let output = num(u.get("output_tokens"));
        let cache_read = num(u.get("cache_read_input_tokens"));
        let cache_write = num(u.get("cache_creation_input_tokens"));
        if input + output + cache_read + cache_write == 0 {
            continue;
        }

        let timestamp = v.get("timestamp").and_then(|t| t.as_str()).unwrap_or("");
        let dedupe_key = msg
            .get("id")
            .and_then(|id| id.as_str())
            .map(|s| s.to_string())
            .or_else(|| v.get("uuid").and_then(|u| u.as_str()).map(|s| s.to_string()))
            .unwrap_or_else(|| format!("{}:{}:{}", timestamp, input, output));
        if !seen.insert(dedupe_key.clone()) {
            continue;
        }

        let one_hour = u
            .get("cache_creation")
            .and_then(|c| c.get("ephemeral_1h_input_tokens"))
            .and_then(|v| v.as_i64())
            .unwrap_or(0);

        events.push(Event {
            sig: dedupe_key,
            delta: Usage {
                input,
                cached: cache_read,
                cache_write,
                output,
            },
            cache_write_1h: one_hour.min(cache_write),
            model: normalize_model(model),
            ts: parse_ts_ms(timestamp),
            timing: None,
            project: v.get("cwd").and_then(|c| c.as_str()).map(|s| s.to_string()),
        });
    }

    events
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write;

    #[test]
    fn parses_assistant_usage_and_dedupes() {
        let dir = std::env::temp_dir().join("ccuf-claude-test");
        std::fs::create_dir_all(&dir).unwrap();
        let file = dir.join("s.jsonl");
        let mut f = std::fs::File::create(&file).unwrap();
        let line = r#"{"type":"assistant","timestamp":"2026-01-02T03:04:05.000Z","message":{"id":"m1","model":"claude-sonnet-4-5-20250929","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_1h_input_tokens":8}}}}"#;
        writeln!(f, "{}", line).unwrap();
        writeln!(f, "{}", line).unwrap();
        drop(f);
        let events = parse_file(&file);
        assert_eq!(events.len(), 1);
        assert_eq!(events[0].delta.input, 10);
        assert_eq!(events[0].cache_write_1h, 8);
        assert_eq!(events[0].model, "claude-sonnet-4-5");
    }
}
