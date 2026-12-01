//! 扫描调度 + 聚合
//!
//! 职责边界：只做「找到日志文件 -> 解析（带 mtime 缓存）-> 按时间窗口聚合」，
//! 不碰任何 UI。前端拿到的就是一份可以直接画的快照。

pub mod claude;
pub mod codex;
pub mod pricing;

use chrono::{Datelike, Local, TimeZone, Timelike};
use serde::Serialize;
use std::collections::{HashMap, HashSet};
use std::fs;
use std::path::{Path, PathBuf};

const HOUR: i64 = 3600 * 1000;
const DAY: i64 = 24 * HOUR;

#[derive(Debug, Clone, Copy, Default, PartialEq)]
pub struct Usage {
    pub input: i64,
    pub cached: i64,
    pub cache_write: i64,
    pub output: i64,
}

// ---------------------------------------------------------------- 时间

/// 解析日志里的 ISO 时间戳；RFC3339 优先，无时区的按本地时间解释（与 `Date.parse` 对齐）
pub fn parse_ts_ms(s: &str) -> Option<i64> {
    if s.is_empty() {
        return None;
    }
    if let Ok(dt) = chrono::DateTime::parse_from_rfc3339(s) {
        return Some(dt.timestamp_millis());
    }
    for fmt in ["%Y-%m-%dT%H:%M:%S%.f", "%Y-%m-%d %H:%M:%S%.f"] {
        if let Ok(ndt) = chrono::NaiveDateTime::parse_from_str(s, fmt) {
            return Local.from_local_datetime(&ndt).single().map(|d| d.timestamp_millis());
        }
    }
    None
}

pub fn start_of_day(ts: i64) -> i64 {
    let Some(dt) = Local.timestamp_millis_opt(ts).single() else {
        return ts;
    };
    Local
        .with_ymd_and_hms(dt.year(), dt.month(), dt.day(), 0, 0, 0)
        .single()
        .map(|d| d.timestamp_millis())
        .unwrap_or(ts)
}

struct Window {
    start: i64,
    end: i64,
    bucket: &'static str,
}

fn resolve_window(preset: &str, now: i64) -> Window {
    let today = start_of_day(now);
    match preset {
        "7d" => Window {
            start: today - 6 * DAY,
            end: now,
            bucket: "day",
        },
        "30d" => Window {
            start: today - 29 * DAY,
            end: now,
            bucket: "day",
        },
        "all" => Window {
            start: 0,
            end: now,
            bucket: "day",
        },
        _ => Window {
            start: today,
            end: now,
            bucket: "hour",
        },
    }
}

// ---------------------------------------------------------------- 快照结构

#[derive(Debug, Clone, Serialize, Default)]
pub struct Summary {
    pub cost: f64,
    pub requests: i64,
    pub input: i64,
    pub output: i64,
    #[serde(rename = "cacheRead")]
    pub cache_read: i64,
    #[serde(rename = "cacheWrite")]
    pub cache_write: i64,
    pub tokens: i64,
    #[serde(rename = "hitRate")]
    pub hit_rate: f64,
    #[serde(rename = "avgCost")]
    pub avg_cost: f64,
}

#[derive(Debug, Clone, Serialize)]
pub struct ModelStat {
    pub model: String,
    pub requests: i64,
    pub cost: f64,
    pub tokens: i64,
    pub input: i64,
    pub output: i64,
    #[serde(rename = "cacheRead")]
    pub cache_read: i64,
}

#[derive(Debug, Clone, Serialize)]
pub struct AppStat {
    #[serde(rename = "appType")]
    pub app_type: String,
    pub requests: i64,
    pub cost: f64,
    pub tokens: i64,
}

#[derive(Debug, Clone, Serialize)]
pub struct Bucket {
    pub ts: i64,
    pub label: String,
    pub cost: f64,
    pub tokens: i64,
    pub requests: i64,
}

#[derive(Debug, Clone, Serialize)]
pub struct DetailRow {
    pub ts: i64,
    pub time: String,
    pub date: String,
    #[serde(rename = "appType")]
    pub app_type: String,
    pub model: String,
    pub input: i64,
    pub output: i64,
    #[serde(rename = "cacheRead")]
    pub cache_read: i64,
    #[serde(rename = "cacheWrite")]
    pub cache_write: i64,
    pub tokens: i64,
    pub cost: f64,
    pub priced: bool,
    #[serde(rename = "ttftMs")]
    pub ttft_ms: Option<i64>,
    pub speed: Option<f64>,
    #[serde(rename = "latencyMs")]
    pub latency_ms: Option<i64>,
    pub project: Option<String>,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct Sources {
    #[serde(rename = "codexFiles")]
    pub codex_files: usize,
    #[serde(rename = "claudeFiles")]
    pub claude_files: usize,
    #[serde(rename = "codexRequests")]
    pub codex_requests: usize,
    #[serde(rename = "claudeRequests")]
    pub claude_requests: usize,
    pub rows: usize,
}

#[derive(Debug, Clone, Serialize)]
pub struct RangeInfo {
    pub preset: String,
    pub start: i64,
    pub end: i64,
    pub bucket: String,
}

#[derive(Debug, Clone, Serialize)]
pub struct Snapshot {
    #[serde(rename = "generatedAt")]
    pub generated_at: i64,
    pub range: RangeInfo,
    pub summary: Summary,
    pub models: Vec<ModelStat>,
    pub apps: Vec<AppStat>,
    pub buckets: Vec<Bucket>,
    pub detail: Vec<DetailRow>,
    #[serde(rename = "unpricedModels")]
    pub unpriced_models: Vec<String>,
    pub sources: Sources,
}

// ---------------------------------------------------------------- 文件发现

#[derive(Debug, Clone, Default, serde::Serialize, serde::Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct ExtraRoots {
    pub codex: Vec<String>,
    pub claude: Vec<String>,
}

fn walk(dir: &Path, filter: &dyn Fn(&str) -> bool, out: &mut Vec<PathBuf>, depth: usize) {
    if depth > 6 {
        return;
    }
    let Ok(entries) = fs::read_dir(dir) else {
        return;
    };
    for entry in entries.flatten() {
        let path = entry.path();
        match entry.file_type() {
            Ok(ft) if ft.is_dir() => walk(&path, filter, out, depth + 1),
            Ok(ft) if ft.is_file() => {
                if let Some(name) = path.file_name().and_then(|n| n.to_str()) {
                    if filter(name) {
                        out.push(path);
                    }
                }
            }
            _ => {}
        }
    }
}

fn is_rollout_file(name: &str) -> bool {
    name.ends_with(".jsonl") && name.starts_with("rollout-") && !name.contains(".zst")
}

fn is_claude_session_file(name: &str) -> bool {
    name.ends_with(".jsonl")
}

pub fn home_dir() -> PathBuf {
    std::env::var_os("USERPROFILE")
        .or_else(|| std::env::var_os("HOME"))
        .map(PathBuf::from)
        .unwrap_or_default()
}

pub fn default_roots() -> (Vec<PathBuf>, Vec<PathBuf>) {
    let home = home_dir();
    (
        vec![home.join(".codex").join("sessions")],
        vec![home.join(".claude").join("projects")],
    )
}

fn collect_files(roots: &[PathBuf], filter: &dyn Fn(&str) -> bool) -> Vec<PathBuf> {
    let mut out = Vec::new();
    for root in roots {
        if root.as_os_str().is_empty() || !root.exists() {
            continue;
        }
        walk(root, filter, &mut out, 0);
    }
    out
}

fn mtime_ms(meta: &fs::Metadata) -> i64 {
    meta.modified()
        .ok()
        .and_then(|t| t.duration_since(std::time::UNIX_EPOCH).ok())
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

// ---------------------------------------------------------------- 解析缓存

struct CacheEntry<T> {
    mtime_ms: i64,
    size: u64,
    value: T,
}

#[derive(Default)]
pub struct Scanner {
    codex_cache: HashMap<PathBuf, CacheEntry<codex::ParsedFile>>,
    claude_cache: HashMap<PathBuf, CacheEntry<Vec<codex::Event>>>,
}

impl Scanner {
    fn cached_codex(&mut self, path: &Path) -> Option<codex::ParsedFile> {
        let meta = fs::metadata(path).ok()?;
        let (mt, size) = (mtime_ms(&meta), meta.len());
        if let Some(e) = self.codex_cache.get(path) {
            if e.mtime_ms == mt && e.size == size {
                return Some(e.value.clone());
            }
        }
        let parsed = codex::parse_file(path)?;
        self.codex_cache.insert(
            path.to_path_buf(),
            CacheEntry {
                mtime_ms: mt,
                size,
                value: parsed.clone(),
            },
        );
        Some(parsed)
    }

    fn cached_claude(&mut self, path: &Path) -> Vec<codex::Event> {
        let Ok(meta) = fs::metadata(path) else {
            return Vec::new();
        };
        let (mt, size) = (mtime_ms(&meta), meta.len());
        if let Some(e) = self.claude_cache.get(path) {
            if e.mtime_ms == mt && e.size == size {
                return e.value.clone();
            }
        }
        let events = claude::parse_file(path);
        self.claude_cache.insert(
            path.to_path_buf(),
            CacheEntry {
                mtime_ms: mt,
                size,
                value: events.clone(),
            },
        );
        events
    }

    /// 构造一份快照。`preset` 取 today / 7d / 30d / all。
    pub fn build_snapshot(
        &mut self,
        preset: &str,
        extra: &ExtraRoots,
        pricing: &pricing::PricingTable,
    ) -> Snapshot {
        let now = Local::now().timestamp_millis();
        let window = resolve_window(preset, now);

        let (mut codex_roots, mut claude_roots) = default_roots();
        codex_roots.extend(extra.codex.iter().filter(|s| !s.is_empty()).map(PathBuf::from));
        claude_roots.extend(extra.claude.iter().filter(|s| !s.is_empty()).map(PathBuf::from));

        // ---- codex
        let codex_files = collect_files(&codex_roots, &is_rollout_file);
        let mut parsed_codex = Vec::new();
        for file in &codex_files {
            if let Some(p) = self.cached_codex(file) {
                if !p.events.is_empty() {
                    parsed_codex.push(p);
                }
            }
        }
        let codex_events = codex::resolve_forked_events(&parsed_codex);

        // ---- claude
        let claude_files = collect_files(&claude_roots, &is_claude_session_file);
        let mut claude_events: Vec<codex::Event> = Vec::new();
        for file in &claude_files {
            claude_events.extend(self.cached_claude(file));
        }

        // ---- 计价
        struct Row {
            ts: i64,
            app: &'static str,
            model: String,
            input: i64,
            output: i64,
            cache_read: i64,
            cache_write: i64,
            tokens: i64,
            cost: f64,
            priced: bool,
            latency_ms: Option<i64>,
            ttft_ms: Option<i64>,
            speed: Option<f64>,
            project: Option<String>,
        }

        let mut unpriced: HashSet<String> = HashSet::new();
        let mut rows: Vec<Row> = Vec::new();

        let mut push_event = |e: &codex::Event, app: &'static str, rows: &mut Vec<Row>| {
            let Some(ts) = e.ts else { return };
            if ts < window.start || ts > window.end {
                return;
            }
            let model = if e.model.is_empty() {
                "unknown".to_string()
            } else {
                e.model.clone()
            };
            let found = pricing::find_pricing(pricing, &model);
            if found.is_none() {
                unpriced.insert(model.clone());
            }
            let base = pricing::compute_cost(app, &e.delta, found.map(|(_, p)| p));
            let mut total = base.total;
            if e.cache_write_1h != 0 {
                let extra = e.cache_write_1h as f64 * 1.6 * found.map(|(_, p)| p.cache_write).unwrap_or(0.0)
                    / 1_000_000.0;
                total += extra;
            }
            let fresh_input = if app == "codex" || app == "gemini" {
                (e.delta.input - e.delta.cached - e.delta.cache_write).max(0)
            } else {
                e.delta.input
            };
            let gen_ms = e.timing.as_ref().map(|t| {
                let lat = t.latency_ms;
                let ft = t.first_token_ms.unwrap_or(0);
                (lat - ft).max(1)
            });
            let speed = gen_ms.filter(|_| e.delta.output >= 100).map(|ms| {
                e.delta.output as f64 / ms as f64 * 1000.0
            });
            rows.push(Row {
                ts,
                app,
                model,
                input: fresh_input,
                output: e.delta.output,
                cache_read: e.delta.cached,
                cache_write: e.delta.cache_write,
                tokens: fresh_input + e.delta.output + e.delta.cached + e.delta.cache_write,
                cost: total,
                priced: found.is_some(),
                latency_ms: e.timing.as_ref().map(|t| t.latency_ms),
                ttft_ms: e.timing.as_ref().and_then(|t| t.first_token_ms),
                speed,
                project: e.project.clone(),
            });
        };

        for e in &codex_events {
            push_event(e, "codex", &mut rows);
        }
        for e in &claude_events {
            push_event(e, "claude", &mut rows);
        }

        rows.sort_by_key(|r| r.ts);

        // ---- 汇总
        let mut summary = Summary::default();
        let mut by_model: HashMap<String, ModelStat> = HashMap::new();
        let mut by_app: HashMap<String, AppStat> = HashMap::new();
        for r in &rows {
            summary.cost += r.cost;
            summary.requests += 1;
            summary.input += r.input;
            summary.output += r.output;
            summary.cache_read += r.cache_read;
            summary.cache_write += r.cache_write;

            let m = by_model.entry(r.model.clone()).or_insert_with(|| ModelStat {
                model: r.model.clone(),
                requests: 0,
                cost: 0.0,
                tokens: 0,
                input: 0,
                output: 0,
                cache_read: 0,
            });
            m.requests += 1;
            m.cost += r.cost;
            m.tokens += r.tokens;
            m.input += r.input;
            m.output += r.output;
            m.cache_read += r.cache_read;

            let a = by_app.entry(r.app.to_string()).or_insert_with(|| AppStat {
                app_type: r.app.to_string(),
                requests: 0,
                cost: 0.0,
                tokens: 0,
            });
            a.requests += 1;
            a.cost += r.cost;
            a.tokens += r.tokens;
        }

        let cacheable = summary.input + summary.cache_write + summary.cache_read;
        summary.tokens = summary.input + summary.output + summary.cache_write + summary.cache_read;
        summary.hit_rate = if cacheable > 0 {
            summary.cache_read as f64 / cacheable as f64
        } else {
            0.0
        };
        summary.avg_cost = if summary.requests > 0 {
            summary.cost / summary.requests as f64
        } else {
            0.0
        };

        // ---- 时间桶
        let mut buckets: Vec<Bucket> = Vec::new();
        if window.bucket == "hour" {
            let base = start_of_day(now);
            for h in 0..24 {
                buckets.push(Bucket {
                    ts: base + h as i64 * HOUR,
                    label: format!("{:02}:00", h),
                    cost: 0.0,
                    tokens: 0,
                    requests: 0,
                });
            }
            for r in &rows {
                let idx = ((r.ts - base) / HOUR) as isize;
                if (0..24isize).contains(&idx) {
                    let b = &mut buckets[idx as usize];
                    b.cost += r.cost;
                    b.tokens += r.tokens;
                    b.requests += 1;
                }
            }
        } else {
            let start = if window.start == 0 {
                start_of_day(rows.first().map(|r| r.ts).unwrap_or(now))
            } else {
                start_of_day(window.start)
            };
            let days = ((start_of_day(now) - start) / DAY).max(0) + 1;
            let mut index: HashMap<i64, usize> = HashMap::new();
            for i in 0..days {
                let ts = start + i * DAY;
                if let Some(d) = Local.timestamp_millis_opt(ts).single() {
                    index.insert(ts, buckets.len());
                    buckets.push(Bucket {
                        ts,
                        label: format!("{}/{}", d.month(), d.day()),
                        cost: 0.0,
                        tokens: 0,
                        requests: 0,
                    });
                }
            }
            for r in &rows {
                if let Some(&i) = index.get(&start_of_day(r.ts)) {
                    let b = &mut buckets[i];
                    b.cost += r.cost;
                    b.tokens += r.tokens;
                    b.requests += 1;
                }
            }
        }

        // ---- 明细（倒序，最多 300 条够悬浮窗滚动）
        let detail: Vec<DetailRow> = rows
            .iter()
            .rev()
            .take(300)
            .map(|r| {
                let d = Local.timestamp_millis_opt(r.ts).single();
                DetailRow {
                    ts: r.ts,
                    time: d
                        .map(|d| format!("{:02}:{:02}:{:02}", d.hour(), d.minute(), d.second()))
                        .unwrap_or_default(),
                    date: d.map(|d| format!("{}/{}", d.month(), d.day())).unwrap_or_default(),
                    app_type: r.app.to_string(),
                    model: r.model.clone(),
                    input: r.input,
                    output: r.output,
                    cache_read: r.cache_read,
                    cache_write: r.cache_write,
                    tokens: r.tokens,
                    cost: r.cost,
                    priced: r.priced,
                    ttft_ms: r.ttft_ms,
                    speed: r.speed,
                    latency_ms: r.latency_ms,
                    project: r.project.clone(),
                }
            })
            .collect();

        let mut models: Vec<ModelStat> = by_model.into_values().collect();
        models.sort_by(|a, b| b.cost.total_cmp(&a.cost));
        let mut apps: Vec<AppStat> = by_app.into_values().collect();
        apps.sort_by(|a, b| b.cost.total_cmp(&a.cost));

        Snapshot {
            generated_at: Local::now().timestamp_millis(),
            range: RangeInfo {
                preset: preset.to_string(),
                start: window.start,
                end: window.end,
                bucket: window.bucket.to_string(),
            },
            summary,
            models,
            apps,
            buckets,
            detail,
            unpriced_models: unpriced.into_iter().collect(),
            sources: Sources {
                codex_files: codex_files.len(),
                claude_files: claude_files.len(),
                codex_requests: codex_events.len(),
                claude_requests: claude_events.len(),
                rows: rows.len(),
            },
        }
    }
}
