#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

//! CC Usage Float —— Codex / Claude Code 本地用量悬浮窗（Rust + Tauri 版）
//!
//! 无边框透明置顶、点击展开、拖动贴边、右键菜单、Ctrl+Alt+U 显隐、
//! 30 秒自动刷新、定价热同步，扫描器采用流式读取。

mod config;
mod menu;
mod scanner;
mod state;
mod sync;
mod window;

use state::AppState;
use tauri::Manager;
use tauri_plugin_global_shortcut::{Code, GlobalShortcutExt, Modifiers, Shortcut, ShortcutState};

#[tauri::command]
fn state_get(app: tauri::AppHandle) -> serde_json::Value {
    let preset = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        g.cfg.range.clone()
    };
    let snap = state::get_snapshot(&app, &preset, false);
    state::ui_state(&app, Some(snap))
}

#[tauri::command]
fn usage_get(app: tauri::AppHandle, preset: String) -> scanner::Snapshot {
    state::get_snapshot(&app, &preset, true)
}

#[tauri::command]
fn usage_refresh(app: tauri::AppHandle) -> bool {
    state::refresh_all(&app);
    true
}

#[tauri::command]
fn window_toggle(app: tauri::AppHandle) {
    let expanded = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        g.expanded
    };
    window::apply_shape(&app, !expanded, true);
}

#[tauri::command]
fn window_set_expanded(app: tauri::AppHandle, v: bool) {
    window::apply_shape(&app, v, true);
}

#[tauri::command]
fn range_set(app: tauri::AppHandle, preset: String) {
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.range = preset.clone();
        config::save(&g.config_file, &g.cfg);
    }
    let snap = state::get_snapshot(&app, &preset, true);
    state::push_state(&app, Some(snap));
}

#[tauri::command]
fn theme_set(app: tauri::AppHandle, theme: String) {
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.theme = theme;
        config::save(&g.config_file, &g.cfg);
    }
    state::push_state(&app, None);
}

#[tauri::command]
fn opacity_set(app: tauri::AppHandle, v: f64) {
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.opacity = v.clamp(0.4, 1.0);
        config::save(&g.config_file, &g.cfg);
    }
    state::push_state(&app, None);
}

#[tauri::command]
fn ontop_set(app: tauri::AppHandle, v: bool) {
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.always_on_top = v;
        config::save(&g.config_file, &g.cfg);
    }
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.set_always_on_top(v);
    }
    state::push_state(&app, None);
}

#[tauri::command]
fn refresh_interval_set(app: tauri::AppHandle, sec: f64) {
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.refresh_seconds = if sec <= 0.0 { 30.0 } else { sec };
        config::save(&g.config_file, &g.cfg);
    }
    state::push_state(&app, None);
}

#[tauri::command]
fn drag_start(app: tauri::AppHandle) {
    window::drag_start(&app);
}

#[tauri::command]
fn drag_end(app: tauri::AppHandle) {
    window::drag_end(&app);
}

#[tauri::command]
fn menu_show(app: tauri::AppHandle) {
    let _ = menu::show(&app);
}

fn compact(n: i64) -> String {
    let v = n as f64;
    if v >= 1e6 {
        format!("{:.1}M", v / 1e6)
    } else if v >= 1e3 {
        format!("{:.0}K", v / 1e3)
    } else {
        n.to_string()
    }
}

/// 命令行探针：不启动界面，直接打印扫描结果
fn probe() {
    let pricing_path = std::path::PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("data")
        .join("pricing.json");
    let table = if pricing_path.exists() {
        scanner::pricing::load(&pricing_path)
    } else {
        scanner::pricing::parse_str(state::EMBEDDED_PRICING)
    };
    let extra = scanner::ExtraRoots::default();
    let mut sc = scanner::Scanner::default();

    for range in ["today", "7d", "30d", "all"] {
        let t0 = std::time::Instant::now();
        let snap = sc.build_snapshot(range, &extra, &table);
        let s = &snap.summary;
        println!(
            "\n[{}] cost=${:.4} requests={} tokens={} in={} out={} cacheR={} hitRate={:.1}%  ({}ms)",
            range,
            s.cost,
            s.requests,
            compact(s.tokens),
            compact(s.input),
            compact(s.output),
            compact(s.cache_read),
            s.hit_rate * 100.0,
            t0.elapsed().as_millis()
        );
        println!(
            "  files: codex={} claude={} events: codex={} claude={}",
            snap.sources.codex_files,
            snap.sources.claude_files,
            snap.sources.codex_requests,
            snap.sources.claude_requests
        );
        if !snap.unpriced_models.is_empty() {
            println!("  未定价模型: {}", snap.unpriced_models.join(", "));
        }
    }

    let all = sc.build_snapshot("30d", &extra, &table);
    println!("\n--- 按模型 ---");
    for m in all.models.iter().take(8) {
        println!(
            "{:<28} req={:>4} cost=${:.4} tokens={}",
            m.model,
            m.requests,
            m.cost,
            compact(m.tokens)
        );
    }
    println!("\n--- 按天 ---");
    let start = all.buckets.len().saturating_sub(8);
    for b in &all.buckets[start..] {
        println!(
            "{:<6} req={:>4} cost=${:.4} tokens={}",
            b.label,
            b.requests,
            b.cost,
            compact(b.tokens)
        );
    }
    println!("\n--- 最近 8 条明细（今日）---");
    let today = sc.build_snapshot("today", &extra, &table);
    for d in today.detail.iter().take(8) {
        println!(
            "{} {:<24} in={:>6} out={:>5} cache={:>6} cost=${:.4} ttft={} speed={}",
            d.time,
            d.model,
            d.input,
            d.output,
            compact(d.cache_read),
            d.cost,
            d.ttft_ms.map(|v| format!("{:.1}s", v as f64 / 1000.0)).unwrap_or_else(|| "-".into()),
            d.speed.map(|v| format!("{:.1}t/s", v)).unwrap_or_else(|| "-".into())
        );
    }
}

/// 自启动项名必须与 tauri.conf.json 的 productName 一致：
/// 菜单里那个勾选框走的是 tauri-plugin-autostart，它用的就是这个名字，
/// 两边指向同一个注册表值，否则菜单状态会和命令行开关对不上。
const AUTOSTART_APP_NAME: &str = "CC Usage Float";

/// `--autostart=on|off|status`
///
/// 必须在 Tauri 起来之前处理：单实例插件会在 setup 阶段直接放行第二个进程，
/// 应用正在运行时命令就永远执行不到（退出码 0 但什么也没发生）。
/// 退出码：0 = 已生效 / 已开启，1 = 未生效 / 未开启，2 = 参数或环境错误。
fn handle_autostart_cli() -> Option<i32> {
    let cmd = std::env::args().find(|a| a.starts_with("--autostart="))?;
    let mode = cmd.trim_start_matches("--autostart=").to_string();
    let exe = std::env::current_exe()
        .map(|p| p.display().to_string())
        .unwrap_or_default();

    let mut builder = auto_launch::AutoLaunchBuilder::new();
    builder.set_app_name(AUTOSTART_APP_NAME);
    builder.set_app_path(&exe);
    let no_args: &[&str] = &[];
    builder.set_args(no_args);
    let manager = match builder.build() {
        Ok(m) => m,
        Err(e) => {
            eprintln!("[autostart] 初始化失败: {}", e);
            return Some(2);
        }
    };

    Some(match mode.as_str() {
        "on" => match manager.enable() {
            Ok(()) if manager.is_enabled().unwrap_or(false) => 0,
            _ => 1,
        },
        "off" => match manager.disable() {
            Ok(()) if !manager.is_enabled().unwrap_or(false) => 0,
            _ => 1,
        },
        "status" => {
            if manager.is_enabled().unwrap_or(false) {
                0
            } else {
                1
            }
        }
        _ => 2,
    })
}

fn main() {
    if let Some(code) = handle_autostart_cli() {
        std::process::exit(code);
    }
    // 无界面同步定价：不弹窗，只用退出码反馈（0 成功 / 1 失败），方便脚本或排查用
    if std::env::args().any(|a| a == "--sync-pricing") {
        let path = std::env::var("APPDATA")
            .map(std::path::PathBuf::from)
            .unwrap_or_default()
            .join("io.ccusage.float")
            .join("pricing.json");
        match crate::sync::sync(&path) {
            Ok(n) => {
                eprintln!("synced {} models -> {}", n, path.display());
                std::process::exit(0);
            }
            Err(e) => {
                eprintln!("sync failed: {}", e);
                std::process::exit(1);
            }
        }
    }
    if std::env::args().any(|a| a == "--probe") {
        probe();
        return;
    }
    let shortcut = Shortcut::new(Some(Modifiers::CONTROL | Modifiers::ALT), Code::KeyU);

    tauri::Builder::default()
        .plugin(tauri_plugin_single_instance::init(|app, _argv, _cwd| {
            window::show_existing(app);
        }))
        .plugin(tauri_plugin_autostart::init(
            tauri_plugin_autostart::MacosLauncher::LaunchAgent,
            None,
        ))
        .plugin(tauri_plugin_dialog::init())
        .plugin(
            tauri_plugin_global_shortcut::Builder::new()
                .with_handler(|app, _shortcut, event| {
                    if event.state() == ShortcutState::Pressed {
                        window::toggle_visibility(app);
                    }
                })
                .build(),
        )
        .setup(move |app| {
            debug_assert_eq!(
                app.package_info().name,
                AUTOSTART_APP_NAME,
                "自启动项名与 tauri.conf.json 的 productName 不一致"
            );
            let handle = app.handle().clone();
            let st = state::build(&handle);
            app.manage(st);

            window::create(&handle)?;
            state::start_refresh_loop(handle.clone());

            // 仅调试版：CCUF_MENU_CMD=opacity_70 之类，启动后触发一次菜单命令。
            // 用来验证菜单分支不会让 UI 线程死锁（发布版不含这段）。
            #[cfg(debug_assertions)]
            if let Ok(cmd) = std::env::var("CCUF_MENU_CMD") {
                let h = handle.clone();
                std::thread::spawn(move || {
                    std::thread::sleep(std::time::Duration::from_millis(1500));
                    let inner = h.clone();
                    let _ = h.run_on_main_thread(move || crate::menu::handle(&inner, &cmd));
                });
            }

            // 仅用于截图自检：CCUF_EXPAND=1 时启动即展开
            if std::env::var("CCUF_EXPAND").ok().as_deref() == Some("1") {
                window::apply_shape(&handle, true, false);
            }

            if let Err(e) = app.global_shortcut().register(shortcut) {
                eprintln!("全局快捷键注册失败: {}", e);
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            state_get,
            usage_get,
            usage_refresh,
            window_toggle,
            window_set_expanded,
            range_set,
            theme_set,
            opacity_set,
            ontop_set,
            refresh_interval_set,
            drag_start,
            drag_end,
            menu_show
        ])
        .run(tauri::generate_context!())
        .expect("启动 CC Usage Float 失败");
}
