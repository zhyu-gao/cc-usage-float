//! 右键菜单：贴边 / 置顶 / 自启动 / 刷新间隔 / 透明度 / 维护动作
//!
//! 每次弹出时按当前配置重建，勾选状态与 config.json 保持一致，不需要额外同步。

use crate::state::AppState;
use tauri::menu::{CheckMenuItem, Menu, MenuItem, PredefinedMenuItem, Submenu};
use tauri::{AppHandle, Manager};
use tauri_plugin_autostart::ManagerExt;
use tauri_plugin_dialog::{DialogExt, MessageDialogKind};

fn open_in_explorer(path: &std::path::Path) {
    let _ = std::process::Command::new("explorer").arg(path).spawn();
}

pub fn show(app: &AppHandle) -> tauri::Result<()> {
    let Some(win) = app.get_webview_window("main") else {
        return Ok(());
    };
    let (cfg, expanded) = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        (g.cfg.clone(), g.expanded)
    };
    let autostart_on = app.autolaunch().is_enabled().unwrap_or(false);

    let toggle = MenuItem::with_id(
        app,
        "win_toggle",
        if expanded { "收起" } else { "展开" },
        true,
        None::<&str>,
    )?;
    let ontop = CheckMenuItem::with_id(app, "win_ontop", "窗口置顶", true, cfg.always_on_top, None::<&str>)?;
    let autostart = CheckMenuItem::with_id(app, "autostart", "开机自启动", true, autostart_on, None::<&str>)?;
    let sep1 = PredefinedMenuItem::separator(app)?;

    let snap = CheckMenuItem::with_id(app, "snap", "磁吸屏幕边缘", true, cfg.snap_enabled, None::<&str>)?;
    let autohide = CheckMenuItem::with_id(app, "autohide", "贴边后缩成胶囊", true, cfg.auto_hide, None::<&str>)?;
    let sep_dock = PredefinedMenuItem::separator(app)?;
    let dtop = CheckMenuItem::with_id(app, "dock_top", "贴到顶部（刘海位）", true, cfg.edge.as_deref() == Some("top"), None::<&str>)?;
    let dleft = CheckMenuItem::with_id(app, "dock_left", "贴到左边缘", true, cfg.edge.as_deref() == Some("left"), None::<&str>)?;
    let dright = CheckMenuItem::with_id(app, "dock_right", "贴到右边缘", true, cfg.edge.as_deref() == Some("right"), None::<&str>)?;
    let dnone = CheckMenuItem::with_id(app, "dock_none", "取消贴边", true, cfg.edge.is_none(), None::<&str>)?;
    let dock_menu = Submenu::with_items(
        app,
        "贴边",
        true,
        &[&snap, &autohide, &sep_dock, &dtop, &dleft, &dright, &dnone],
    )?;

    let mut interval_items: Vec<CheckMenuItem<tauri::Wry>> = Vec::new();
    for sec in [10u32, 30, 60, 300] {
        let label = if sec < 60 {
            format!("{} 秒", sec)
        } else {
            format!("{} 分钟", sec / 60)
        };
        interval_items.push(CheckMenuItem::with_id(
            app,
            format!("refresh_{}", sec),
            label,
            true,
            (cfg.refresh_seconds as u32) == sec,
            None::<&str>,
        )?);
    }
    let interval_refs: Vec<&dyn tauri::menu::IsMenuItem<tauri::Wry>> = interval_items
        .iter()
        .map(|i| i as &dyn tauri::menu::IsMenuItem<tauri::Wry>)
        .collect();
    let interval_menu = Submenu::with_items(app, "刷新间隔", true, &interval_refs)?;

    let mut opacity_items: Vec<CheckMenuItem<tauri::Wry>> = Vec::new();
    for pct in [100u32, 90, 80, 70] {
        opacity_items.push(CheckMenuItem::with_id(
            app,
            format!("opacity_{}", pct),
            format!("{}%", pct),
            true,
            ((cfg.opacity * 100.0) as u32).abs_diff(pct) < 1,
            None::<&str>,
        )?);
    }
    let opacity_refs: Vec<&dyn tauri::menu::IsMenuItem<tauri::Wry>> = opacity_items
        .iter()
        .map(|i| i as &dyn tauri::menu::IsMenuItem<tauri::Wry>)
        .collect();
    let opacity_menu = Submenu::with_items(app, "透明度", true, &opacity_refs)?;

    let sep2 = PredefinedMenuItem::separator(app)?;
    let refresh_now = MenuItem::with_id(app, "refresh_now", "立即刷新", true, None::<&str>)?;
    let open_pricing = MenuItem::with_id(app, "open_pricing", "打开定价文件…", true, None::<&str>)?;
    let sync_pricing = MenuItem::with_id(app, "sync_pricing", "重新同步定价…", true, None::<&str>)?;
    let open_config = MenuItem::with_id(app, "open_config", "打开配置目录", true, None::<&str>)?;
    let sep3 = PredefinedMenuItem::separator(app)?;
    let quit = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;

    let menu = Menu::with_items(
        app,
        &[
            &toggle,
            &ontop,
            &autostart,
            &sep1,
            &dock_menu,
            &interval_menu,
            &opacity_menu,
            &sep2,
            &refresh_now,
            &open_pricing,
            &sync_pricing,
            &open_config,
            &sep3,
            &quit,
        ],
    )?;
    win.popup_menu(&menu)?;
    Ok(())
}

pub fn handle(app: &AppHandle, id: &str) {
    match id {
        "win_toggle" => {
            let expanded = {
                let st = app.state::<AppState>();
                let g = st.inner.lock().unwrap();
                g.expanded
            };
            crate::window::apply_shape(app, !expanded, true);
        }
        "win_ontop" => {
            let v = {
                let st = app.state::<AppState>();
                let mut g = st.inner.lock().unwrap();
                g.cfg.always_on_top = !g.cfg.always_on_top;
                let v = g.cfg.always_on_top;
                crate::config::save(&g.config_file, &g.cfg);
                v
            };
            if let Some(win) = app.get_webview_window("main") {
                let _ = win.set_always_on_top(v);
            }
            crate::state::push_state(app, None);
        }
        "autostart" => {
            let enabled = app.autolaunch().is_enabled().unwrap_or(false);
            let result = if enabled {
                app.autolaunch().disable()
            } else {
                app.autolaunch().enable()
            };
            if result.is_err() || app.autolaunch().is_enabled().unwrap_or(false) == enabled {
                app.dialog()
                    .message(if enabled {
                        "取消开机自启动失败"
                    } else {
                        "设置开机自启动失败"
                    })
                    .title("开机自启动")
                    .kind(MessageDialogKind::Warning)
                    .show(|_| {});
            }
        }
        "snap" => {
            let st = app.state::<AppState>();
            let mut g = st.inner.lock().unwrap();
            g.cfg.snap_enabled = !g.cfg.snap_enabled;
            crate::config::save(&g.config_file, &g.cfg);
        }
        "autohide" => {
            let st = app.state::<AppState>();
            let expanded = {
                let mut g = st.inner.lock().unwrap();
                g.cfg.auto_hide = !g.cfg.auto_hide;
                crate::config::save(&g.config_file, &g.cfg);
                g.expanded
            };
            crate::window::apply_shape(app, expanded, true);
        }
        "dock_top" => crate::window::dock(app, Some("top")),
        "dock_left" => crate::window::dock(app, Some("left")),
        "dock_right" => crate::window::dock(app, Some("right")),
        "dock_none" => crate::window::dock(app, None),
        "refresh_now" => crate::state::refresh_all(app),
        "open_pricing" => {
            let st = app.state::<AppState>();
            let file = st.inner.lock().unwrap().pricing_file.clone();
            open_in_explorer(&file);
        }
        "open_config" => {
            let st = app.state::<AppState>();
            let file = st.inner.lock().unwrap().config_file.clone();
            let dir = file.parent().map(|p| p.to_path_buf()).unwrap_or(file);
            open_in_explorer(&dir);
        }
        "sync_pricing" => {
            let app = app.clone();
            std::thread::spawn(move || crate::sync::run(app));
        }
        "quit" => app.exit(0),
        other => {
            // 注意：这里的写操作必须单独成块，锁在 push_state 之前释放。
            // push_state -> ui_state 会再拿一次 inner 锁，Mutex 不可重入，
            // 持锁调用会直接死锁（表现就是点菜单后窗口卡住）。
            if let Some(rest) = other.strip_prefix("refresh_") {
                if let Ok(sec) = rest.parse::<f64>() {
                    {
                        let st = app.state::<AppState>();
                        let mut g = st.inner.lock().unwrap();
                        g.cfg.refresh_seconds = sec;
                        crate::config::save(&g.config_file, &g.cfg);
                    }
                    crate::state::push_state(app, None);
                }
            } else if let Some(rest) = other.strip_prefix("opacity_") {
                if let Ok(pct) = rest.parse::<f64>() {
                    {
                        let st = app.state::<AppState>();
                        let mut g = st.inner.lock().unwrap();
                        g.cfg.opacity = (pct / 100.0).clamp(0.4, 1.0);
                        crate::config::save(&g.config_file, &g.cfg);
                    }
                    crate::state::push_state(app, None);
                }
            }
        }
    }
}
