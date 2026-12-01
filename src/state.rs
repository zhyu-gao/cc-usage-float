//! 运行时状态：配置、定价表、快照缓存

use crate::config::{self, Config};
use crate::scanner::{pricing, Scanner, Snapshot};
use serde_json::{json, Value};
use std::collections::HashMap;
use std::path::PathBuf;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;
use tauri::{AppHandle, Emitter, Manager};

/// 内置定价表（编译期嵌入，约 680 KB）。CI 出的单文件 exe 只靠它起步。
pub const EMBEDDED_PRICING: &str = include_str!("../data/pricing.json");

pub struct Inner {
    pub cfg: Config,
    pub pricing: Arc<pricing::PricingTable>,
    pub pricing_file: PathBuf,
    pub config_file: PathBuf,
    pub snapshots: HashMap<String, Snapshot>,
    pub expanded: bool,
    pub mini: bool,
}

pub struct AppState {
    pub inner: Mutex<Inner>,
    pub scanner: Mutex<Scanner>,
    pub drag: Mutex<Option<crate::window::DragHandle>>,
    /// 窗口动画世代号：自增即取消进行中的动画
    pub anim: AtomicU64,
}

impl AppState {
    pub fn cancel_animation(&self) -> u64 {
        self.anim.fetch_add(1, Ordering::SeqCst) + 1
    }
}

pub fn build(app: &AppHandle) -> AppState {
    let dir = app
        .path()
        .app_config_dir()
        .unwrap_or_else(|_| PathBuf::from("."));
    let _ = std::fs::create_dir_all(&dir);
    let config_file = config::config_file(&dir);
    let cfg = config::load(&config_file);

    // 定价表：编译期直接内嵌进二进制，首次启动写一份到用户目录，之后读写该副本。
    // 这样 CI 产出的单文件 exe 没有 resources 目录也能正常计价，
    // 「重新同步定价」也能直接落盘。
    let pricing_file = dir.join("pricing.json");
    if !pricing_file.exists() {
        let _ = std::fs::write(&pricing_file, EMBEDDED_PRICING);
    }
    let table = if pricing_file.exists() {
        pricing::load(&pricing_file)
    } else {
        // 用户目录不可写时退回内存里的那份，至少不会把成本全算成 0
        pricing::parse_str(EMBEDDED_PRICING)
    };

    let mini = cfg.edge.is_some() && cfg.auto_hide;
    AppState {
        inner: Mutex::new(Inner {
            expanded: false,
            mini,
            cfg,
            pricing: Arc::new(table),
            pricing_file,
            config_file,
            snapshots: HashMap::new(),
        }),
        scanner: Mutex::new(Scanner::default()),
        drag: Mutex::new(None),
        anim: AtomicU64::new(0),
    }
}

pub fn save_config(app: &AppHandle) {
    let st = app.state::<AppState>();
    let g = st.inner.lock().unwrap();
    config::save(&g.config_file, &g.cfg);
}

pub fn reload_pricing(app: &AppHandle) {
    let st = app.state::<AppState>();
    let file = {
        let g = st.inner.lock().unwrap();
        g.pricing_file.clone()
    };
    let table = pricing::load(&file);
    let mut g = st.inner.lock().unwrap();
    g.pricing = Arc::new(table);
    g.snapshots.clear();
}

/// 取一份快照；未命中缓存且 `force` 为 false 时直接复用
pub fn get_snapshot(app: &AppHandle, preset: &str, force: bool) -> Snapshot {
    let st = app.state::<AppState>();
    if !force {
        let g = st.inner.lock().unwrap();
        if let Some(s) = g.snapshots.get(preset) {
            return s.clone();
        }
    }
    let (extra, table) = {
        let g = st.inner.lock().unwrap();
        (g.cfg.extra_roots.clone(), Arc::clone(&g.pricing))
    };
    // 扫描期间不持锁，避免 30 秒一次的长任务把 UI 线程卡住
    let snap = st
        .scanner
        .lock()
        .unwrap()
        .build_snapshot(preset, &extra, &table);
    st.inner
        .lock()
        .unwrap()
        .snapshots
        .insert(preset.to_string(), snap.clone());
    snap
}

pub fn ui_state(app: &AppHandle, snapshot: Option<Snapshot>) -> Value {
    let st = app.state::<AppState>();
    // 调试版用 try_lock：一旦有人在持锁状态下调用本函数（Mutex 不可重入，
    // 会静默死锁把 UI 线程卡死），这里直接 panic 把问题暴露在开发阶段。
    #[cfg(debug_assertions)]
    let g = st
        .inner
        .try_lock()
        .expect("ui_state 被重入调用：调用方仍持有 inner 锁，会死锁");
    #[cfg(not(debug_assertions))]
    let g = st.inner.lock().unwrap();
    let rate = g.pricing.usd_to_cny;
    json!({
        "expanded": g.expanded,
        "range": g.cfg.range,
        "theme": g.cfg.theme,
        "opacity": g.cfg.opacity,
        "alwaysOnTop": g.cfg.always_on_top,
        "refreshSeconds": g.cfg.refresh_seconds,
        "pricingRate": rate,
        "edge": g.cfg.edge,
        "mini": g.mini,
        "snapshot": snapshot,
    })
}

pub fn push_state(app: &AppHandle, snapshot: Option<Snapshot>) {
    let payload = ui_state(app, snapshot);
    let _ = app.emit("state", payload);
}

pub fn refresh_all(app: &AppHandle) {
    let preset = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        g.cfg.range.clone()
    };
    let snap = get_snapshot(app, &preset, true);
    // 收起态也要「今日」：展开时切范围不用等
    let _ = get_snapshot(app, "today", true);
    push_state(app, Some(snap));
}

/// 周期刷新线程：间隔可变，每轮重新读配置
pub fn start_refresh_loop(app: AppHandle) {
    thread::spawn(move || loop {
        let secs = {
            let st = app.state::<AppState>();
            let g = st.inner.lock().unwrap();
            g.cfg.refresh_seconds
        };
        let ms = (secs.max(5.0) * 1000.0) as u64;
        thread::sleep(Duration::from_millis(ms));

        let preset = {
            let st = app.state::<AppState>();
            let g = st.inner.lock().unwrap();
            g.cfg.range.clone()
        };
        let snap = get_snapshot(&app, &preset, true);
        push_state(&app, Some(snap));
    });
}
