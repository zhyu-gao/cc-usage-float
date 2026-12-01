//! 窗口几何：四态尺寸、贴边吸附、展开动画、拖动
//!
//! 所有对外尺寸为 CSS（逻辑）像素，进 Win32 或 set_bounds 之前乘以 DPI 缩放。

use crate::config::Config;
use crate::state::AppState;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::{Duration, Instant};
use tauri::{
    AppHandle, Manager, PhysicalPosition, PhysicalSize, WebviewUrl, WebviewWindow,
    WebviewWindowBuilder,
};
use windows_sys::Win32::Foundation::POINT;
use windows_sys::Win32::Graphics::Gdi::{
    GetMonitorInfoW, MonitorFromPoint, MONITORINFO, MONITOR_DEFAULTTONEAREST,
};

pub const COLLAPSED: (f64, f64) = (272.0, 106.0);
pub const EXPANDED: (f64, f64) = (560.0, 660.0);
pub const MINI: (f64, f64) = (216.0, 62.0);
pub const MINI_TOP: (f64, f64) = (336.0, 56.0);
pub const MIN_VISIBLE: i32 = 60;
pub const EDGE_INSET: i32 = 12;
pub const SNAP_DISTANCE: i32 = 32;

#[derive(Debug, Clone, Copy)]
pub struct Rect {
    pub x: i32,
    pub y: i32,
    pub w: i32,
    pub h: i32,
}

pub struct DragHandle {
    pub stop: Arc<AtomicBool>,
    pub moved: Arc<AtomicBool>,
    pub started: Instant,
}

// ---------------------------------------------------------------- Win32 工作区

/// 取某个屏幕坐标所在显示器的**工作区**（已排除任务栏）
fn work_area_at(x: i32, y: i32) -> Rect {
    unsafe {
        let hmon = MonitorFromPoint(POINT { x, y }, MONITOR_DEFAULTTONEAREST);
        if !hmon.is_null() {
            let mut info: MONITORINFO = std::mem::zeroed();
            info.cbSize = std::mem::size_of::<MONITORINFO>() as u32;
            if GetMonitorInfoW(hmon, &mut info) != 0 {
                let r = info.rcWork;
                return Rect {
                    x: r.left,
                    y: r.top,
                    w: r.right - r.left,
                    h: r.bottom - r.top,
                };
            }
        }
    }
    // 取不到就退回 1080p 主屏，至少不会把窗口算到屏幕外
    Rect {
        x: 0,
        y: 0,
        w: 1920,
        h: 1040,
    }
}

fn primary_work_area(win: &WebviewWindow) -> Rect {
    if let Ok(Some(m)) = win.primary_monitor() {
        let p = m.position();
        let s = m.size();
        return work_area_at(p.x + s.width as i32 / 2, p.y + s.height as i32 / 2);
    }
    work_area_at(0, 0)
}

/// 窗口位置至少要有一部分落在某块屏幕的工作区内，否则回到默认落位（右上角附近）
fn clamp_to_display(win: &WebviewWindow, r: Rect) -> Rect {
    if let Ok(monitors) = win.available_monitors() {
        for m in monitors {
            let p = m.position();
            let s = m.size();
            let a = work_area_at(p.x + s.width as i32 / 2, p.y + s.height as i32 / 2);
            if r.x >= a.x - MIN_VISIBLE
                && r.x <= a.x + a.w - MIN_VISIBLE
                && r.y >= a.y - EDGE_INSET - 2
                && r.y <= a.y + a.h - MIN_VISIBLE
            {
                return r;
            }
        }
    }
    let a = primary_work_area(win);
    Rect {
        x: a.x + a.w - r.w - 24,
        y: a.y + 120,
        ..r
    }
}

fn work_area_of_bounds(win: &WebviewWindow) -> Rect {
    let b = current_bounds(win);
    work_area_at(b.x + b.w / 2, b.y + b.h / 2)
}

fn current_bounds(win: &WebviewWindow) -> Rect {
    let pos = win.outer_position().unwrap_or(PhysicalPosition::new(0, 0));
    let size = win.outer_size().unwrap_or(PhysicalSize::new(272, 106));
    Rect {
        x: pos.x,
        y: pos.y,
        w: size.width as i32,
        h: size.height as i32,
    }
}

fn clamp_y(y: i32, h: i32, area: &Rect) -> i32 {
    let max = area.y.max(area.y + area.h - h);
    y.max(area.y).min(max)
}

fn clamp_x(x: i32, w: i32, area: &Rect, inset: i32) -> i32 {
    (area.x - inset).max((area.x + area.w - w + inset).min(x))
}

fn free_drag_target(cur: Rect, area: &Rect, scale: f64, lw: f64, lh: f64) -> Rect {
    let w = (lw * scale).round() as i32;
    let h = (lh * scale).round() as i32;
    let inset = (EDGE_INSET as f64 * scale).round() as i32;
    Rect {
        x: clamp_x(cur.x, w, area, inset),
        y: clamp_y(cur.y, h, area),
        w,
        h,
    }
}

fn edge_x(edge: Option<&str>, w: i32, area: &Rect, inset: i32) -> Option<i32> {
    match edge {
        Some("left") => Some(area.x - inset),
        Some("right") => Some(area.x + area.w - w + inset),
        _ => None,
    }
}

// ---------------------------------------------------------------- 尺寸

pub fn logical_size(cfg: &Config, expanded: bool, mini: bool) -> (f64, f64) {
    if expanded {
        return EXPANDED;
    }
    if mini {
        if cfg.edge.as_deref() == Some("top") {
            return MINI_TOP;
        }
        return MINI;
    }
    COLLAPSED
}

fn shape_bounds(win: &WebviewWindow, cfg: &Config, expanded: bool, mini: bool) -> Rect {
    let scale = win.scale_factor().unwrap_or(1.0);
    let inset = (EDGE_INSET as f64 * scale).round() as i32;
    let (lw, lh) = logical_size(cfg, expanded, mini);
    let tw = (lw * scale).round() as i32;
    let th = (lh * scale).round() as i32;
    let cur = current_bounds(win);
    let area = work_area_at(cur.x + cur.w / 2, cur.y + cur.h / 2);

    let edge = cfg.edge.as_deref();
    let x = if let Some(ax) = edge_x(edge, tw, &area, inset) {
        ax
    } else if edge == Some("top") {
        cur.x + cur.w / 2 - tw / 2
    } else {
        let grow_left = cur.x + cur.w / 2 > area.x + area.w / 2;
        if grow_left {
            cur.x - (tw - cur.w)
        } else {
            cur.x
        }
    };

    let top_docked = edge == Some("top");
    let height = if top_docked { th - inset } else { th };
    let y = if top_docked {
        area.y
    } else {
        clamp_y(cur.y, height, &area)
    };

    Rect {
        x: clamp_x(x, tw, &area, inset),
        y,
        w: tw,
        h: height.max(1),
    }
}

fn set_bounds(win: &WebviewWindow, r: Rect) {
    let _ = win.set_size(PhysicalSize::new(r.w.max(1) as u32, r.h.max(1) as u32));
    let _ = win.set_position(PhysicalPosition::new(r.x, r.y));
}

fn ease_out_back(p: f64) -> f64 {
    let s = 1.1;
    let q = p - 1.0;
    1.0 + (s + 1.0) * q * q * q + s * q * q
}

fn lerp(a: i32, b: i32, e: f64) -> i32 {
    (a as f64 + (b - a) as f64 * e).round() as i32
}

fn animate_bounds(app: &AppHandle, win: &WebviewWindow, target: Rect, duration_ms: u64, overshoot: bool) {
    let st = app.state::<AppState>();
    let epoch = st.cancel_animation();
    let start = current_bounds(win);
    let win = win.clone();
    let app = app.clone();
    thread::spawn(move || {
        let t0 = Instant::now();
        loop {
            let st = app.state::<AppState>();
            if st.anim.load(Ordering::SeqCst) != epoch {
                return;
            }
            let p = (t0.elapsed().as_millis() as f64 / duration_ms as f64).min(1.0);
            if p >= 1.0 {
                set_bounds(&win, target);
                return;
            }
            let e = if overshoot {
                ease_out_back(p)
            } else {
                1.0 - (1.0 - p).powi(3)
            };
            set_bounds(
                &win,
                Rect {
                    x: lerp(start.x, target.x, e),
                    y: lerp(start.y, target.y, e),
                    w: lerp(start.w, target.w, e),
                    h: lerp(start.h, target.h, e),
                },
            );
            thread::sleep(Duration::from_millis(16));
        }
    });
}

// ---------------------------------------------------------------- 对外操作

pub fn create(app: &AppHandle) -> tauri::Result<()> {
    let cfg = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        g.cfg.clone()
    };
    // 每次启动都从收起态开始：窗口尺寸必须和渲染层的 expanded 状态一致，
    // 否则会出现「窗口是展开尺寸、内容却只画了收起态」的空面板。
    let expanded = false;
    let mini = cfg.edge.is_some() && cfg.auto_hide;

    let mut builder = WebviewWindowBuilder::new(app, "main", WebviewUrl::App("index.html".into()))
        .title("用量悬浮窗")
        .inner_size(COLLAPSED.0, COLLAPSED.1)
        .decorations(false)
        .transparent(true)
        .shadow(false)
        .resizable(false)
        .maximizable(false)
        .minimizable(false)
        .skip_taskbar(true)
        .always_on_top(cfg.always_on_top)
        .visible(false)
        .focused(false);

    // 悬浮窗内容极小，软件合成足够用；关掉 WebView2 的 GPU 合成能省下
    // 一个 80 MB 上下的 GPU 进程（实测私有内存 188 MB -> 118 MB）。
    // 需要硬件加速时设 CCUF_GPU=1。
    if std::env::var("CCUF_GPU").ok().as_deref() != Some("1") {
        builder = builder.additional_browser_args("--disable-gpu --disable-gpu-compositing");
    }
    let win = builder.build()?;

    let menu_handle = app.clone();
    win.on_menu_event(move |_window, event| {
        crate::menu::handle(&menu_handle, event.id().as_ref());
    });

    let app_for_event = app.clone();
    win.on_window_event(move |e| {
        if matches!(e, tauri::WindowEvent::ScaleFactorChanged { .. }) {
            let a = app_for_event.clone();
            thread::spawn(move || reflow_edge(&a));
        }
    });

    // 位置与尺寸一律按物理像素重算，避免多屏不同 DPI 下首次落位偏移。
    // 贴边锚定必须落在**配置坐标所在的那块屏**上，否则副屏贴边在重启后会跳回主屏。
    let mut target = shape_bounds(&win, &cfg, expanded, mini);
    let scale = win.scale_factor().unwrap_or(1.0);
    let inset = (EDGE_INSET as f64 * scale).round() as i32;
    let anchor = match (cfg.x, cfg.y) {
        (Some(x), Some(y)) => work_area_at(x + target.w / 2, y + target.h / 2),
        _ => primary_work_area(&win),
    };
    match cfg.edge.as_deref() {
        Some("top") => {
            // 刘海位：纵向贴住工作区顶边；有历史横坐标就沿用，首次才在屏内居中
            target.y = anchor.y;
            target.x = cfg
                .x
                .unwrap_or(anchor.x + (anchor.w - target.w) / 2);
            target.x = clamp_x(target.x, target.w, &anchor, inset);
        }
        Some("left") => {
            target.x = anchor.x - inset;
            target.y = clamp_y(cfg.y.unwrap_or(anchor.y + 120), target.h, &anchor);
        }
        Some("right") => {
            target.x = anchor.x + anchor.w - target.w + inset;
            target.y = clamp_y(cfg.y.unwrap_or(anchor.y + 120), target.h, &anchor);
        }
        _ => {
            let area = primary_work_area(&win);
            match (cfg.x, cfg.y) {
                (Some(x), Some(y)) => {
                    target.x = x;
                    target.y = y;
                }
                _ => {
                    target.x = area.x + area.w - target.w - (24.0 * scale).round() as i32;
                    target.y = area.y + (120.0 * scale).round() as i32;
                }
            }
            target = clamp_to_display(&win, target);
        }
    }
    set_bounds(&win, target);
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.expanded = expanded;
        g.cfg.x = Some(target.x);
        g.cfg.y = Some(target.y);
    }

    win.show()?;
    crate::state::save_config(app);
    crate::state::refresh_all(app);
    Ok(())
}

pub fn apply_shape(app: &AppHandle, expanded: bool, animate: bool) {
    let Some(win) = app.get_webview_window("main") else {
        return;
    };
    let (cfg, mini) = {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.expanded = expanded;
        g.cfg.expanded = expanded;
        g.mini = g.cfg.edge.is_some() && g.cfg.auto_hide && !expanded;
        let mini = g.mini;
        let cfg = g.cfg.clone();
        crate::config::save(&g.config_file, &cfg);
        (cfg, mini)
    };

    let target = shape_bounds(&win, &cfg, expanded, mini);
    if animate {
        animate_bounds(app, &win, target, 220, true);
    } else {
        set_bounds(&win, target);
    }
    crate::state::push_state(app, None);
}

/// 松手吸附：返回贴上的边，未吸附返回 None
pub fn snap_to_edge(app: &AppHandle, animate: bool) -> Option<String> {
    let win = app.get_webview_window("main")?;
    let cfg = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        g.cfg.clone()
    };
    if !cfg.snap_enabled {
        return None;
    }
    let b = current_bounds(&win);
    let area = work_area_of_bounds(&win);
    let scale = win.scale_factor().unwrap_or(1.0);
    let dist = (SNAP_DISTANCE as f64 * scale).round() as i32;

    let mut best = dist + 1;
    let mut edge: Option<&str> = None;
    for (name, d) in [
        ("left", b.x - area.x),
        ("right", area.x + area.w - (b.x + b.w)),
        ("top", b.y - area.y),
    ] {
        if d <= dist && d < best {
            best = d;
            edge = Some(name);
        }
    }
    let edge = edge?;

    let (cfg2, expanded, mini) = {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.edge = Some(edge.to_string());
        g.mini = g.cfg.auto_hide && !g.expanded;
        (g.cfg.clone(), g.expanded, g.mini)
    };
    let target = shape_bounds(&win, &cfg2, expanded, mini);
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.x = Some(target.x);
        g.cfg.y = Some(target.y);
        crate::config::save(&g.config_file, &g.cfg);
    }
    if animate {
        animate_bounds(app, &win, target, 180, true);
    } else {
        set_bounds(&win, target);
    }
    Some(edge.to_string())
}

pub fn dock(app: &AppHandle, edge: Option<&str>) {
    let Some(win) = app.get_webview_window("main") else {
        return;
    };
    let (cfg, mini, expanded) = {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.edge = edge.map(|e| e.to_string());
        g.mini = g.cfg.edge.is_some() && g.cfg.auto_hide && !g.expanded;
        (g.cfg.clone(), g.mini, g.expanded)
    };
    let mut target = shape_bounds(&win, &cfg, expanded, mini);
    if edge == Some("top") {
        let area = work_area_of_bounds(&win);
        target.x = area.x + (area.w - target.w) / 2;
    }
    {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.x = Some(target.x);
        g.cfg.y = Some(target.y);
        crate::config::save(&g.config_file, &g.cfg);
    }
    animate_bounds(app, &win, target, 220, true);
    crate::state::push_state(app, None);
}

/// 分辨率 / 显示器变化后重新贴合，避免窗口停在屏幕外
pub fn reflow_edge(app: &AppHandle) {
    let Some(win) = app.get_webview_window("main") else {
        return;
    };
    let (cfg, mini, expanded) = {
        let st = app.state::<AppState>();
        let g = st.inner.lock().unwrap();
        (g.cfg.clone(), g.mini, g.expanded)
    };
    if cfg.edge.is_none() {
        return;
    }
    let target = shape_bounds(&win, &cfg, expanded, mini);
    set_bounds(&win, target);
    if !mini {
        let st = app.state::<AppState>();
        let mut g = st.inner.lock().unwrap();
        g.cfg.x = Some(target.x);
        g.cfg.y = Some(target.y);
        crate::config::save(&g.config_file, &g.cfg);
    }
}

// ---------------------------------------------------------------- 拖动

pub fn drag_start(app: &AppHandle) {
    let Some(win) = app.get_webview_window("main") else {
        return;
    };
    let st = app.state::<AppState>();
    st.cancel_animation();

    let pos = current_bounds(&win);
    let Ok(cursor) = win.cursor_position() else {
        return;
    };
    let dx = cursor.x - pos.x as f64;
    let dy = cursor.y - pos.y as f64;
    let (sx, sy) = (cursor.x, cursor.y);

    let stop = Arc::new(AtomicBool::new(false));
    let moved = Arc::new(AtomicBool::new(false));

    {
        let mut d = st.drag.lock().unwrap();
        if let Some(old) = d.take() {
            old.stop.store(true, Ordering::SeqCst);
        }
        *d = Some(DragHandle {
            stop: Arc::clone(&stop),
            moved: Arc::clone(&moved),
            started: Instant::now(),
        });
    }

    let w = win.clone();
    let m = Arc::clone(&moved);
    thread::spawn(move || loop {
        if stop.load(Ordering::SeqCst) {
            return;
        }
        let Ok(c) = w.cursor_position() else {
            thread::sleep(Duration::from_millis(12));
            continue;
        };
        if (c.x - sx).abs() > 3.0 || (c.y - sy).abs() > 3.0 {
            m.store(true, Ordering::SeqCst);
        }
        if m.load(Ordering::SeqCst) {
            let _ = w.set_position(PhysicalPosition::new(
                (c.x - dx).round() as i32,
                (c.y - dy).round() as i32,
            ));
        }
        thread::sleep(Duration::from_millis(12));
    });
}

pub fn drag_end(app: &AppHandle) {
    let Some(win) = app.get_webview_window("main") else {
        return;
    };
    let st = app.state::<AppState>();
    let handle = st.drag.lock().unwrap().take();
    let Some(h) = handle else { return };
    h.stop.store(true, Ordering::SeqCst);
    let moved = h.moved.load(Ordering::SeqCst);
    let timed_out = h.started.elapsed() > Duration::from_secs(20);

    if !moved || timed_out {
        let expanded = {
            let g = st.inner.lock().unwrap();
            g.expanded
        };
        apply_shape(app, !expanded, true);
        return;
    }

    {
        let mut g = st.inner.lock().unwrap();
        g.cfg.edge = None;
    }
    if snap_to_edge(app, true).is_none() {
        // 没吸上边：退出胶囊态，按当前 expanded 状态维持展开或收起尺寸
        let (cfg_snapshot, expanded) = {
            let mut g = st.inner.lock().unwrap();
            g.mini = false;
            (g.cfg.clone(), g.expanded)
        };
        let (lw, lh) = logical_size(&cfg_snapshot, expanded, false);
        let scale = win.scale_factor().unwrap_or(1.0);
        let b = current_bounds(&win);
        let area = work_area_at(b.x + b.w / 2, b.y + b.h / 2);
        let target = free_drag_target(b, &area, scale, lw, lh);
        set_bounds(&win, target);
        let mut g = st.inner.lock().unwrap();
        g.cfg.x = Some(target.x);
        g.cfg.y = Some(target.y);
        crate::config::save(&g.config_file, &g.cfg);
    }
    crate::state::push_state(app, None);
}

pub fn toggle_visibility(app: &AppHandle) {
    let Some(win) = app.get_webview_window("main") else {
        return;
    };
    if win.is_visible().unwrap_or(false) {
        let _ = win.hide();
    } else {
        let _ = win.show();
        let _ = win.set_focus();
    }
}

pub fn show_existing(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.set_focus();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn free_drag_preserves_expanded_dimensions_and_clamps() {
        let area = Rect {
            x: 0,
            y: 0,
            w: 1920,
            h: 1040,
        };
        let cfg = Config::default();

        let (ew, eh) = logical_size(&cfg, true, false);
        assert_eq!((ew, eh), EXPANDED);
        let exp = free_drag_target(
            Rect {
                x: 400,
                y: 200,
                w: 560,
                h: 660,
            },
            &area,
            1.0,
            ew,
            eh,
        );
        assert_eq!((exp.w, exp.h), (560, 660));

        let (cw, ch) = logical_size(&cfg, false, false);
        assert_eq!((cw, ch), COLLAPSED);
        let col = free_drag_target(
            Rect {
                x: 500,
                y: 200,
                w: 216,
                h: 62,
            },
            &area,
            1.0,
            cw,
            ch,
        );
        assert_eq!((col.w, col.h), (272, 106));
    }
}
