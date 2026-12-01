//! 持久化配置（`%APPDATA%\io.ccusage.float\config.json`）

use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct Config {
    pub x: Option<i32>,
    pub y: Option<i32>,
    pub range: String,
    pub theme: String,
    pub opacity: f64,
    pub always_on_top: bool,
    pub refresh_seconds: f64,
    pub extra_roots: crate::scanner::ExtraRoots,
    pub expanded: bool,
    /// 贴边：left / right / top，None 表示自由悬浮
    pub edge: Option<String>,
    pub snap_enabled: bool,
    /// 贴边后缩成胶囊
    pub auto_hide: bool,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            x: None,
            y: None,
            range: "today".into(),
            theme: "light".into(),
            opacity: 1.0,
            always_on_top: true,
            refresh_seconds: 30.0,
            extra_roots: Default::default(),
            expanded: false,
            edge: None,
            snap_enabled: true,
            auto_hide: true,
        }
    }
}

pub fn config_file(dir: &Path) -> PathBuf {
    dir.join("config.json")
}

pub fn load(file: &Path) -> Config {
    match std::fs::read_to_string(file) {
        Ok(raw) => serde_json::from_str(&raw).unwrap_or_else(|e| {
            eprintln!("配置解析失败，使用默认值: {}", e);
            Config::default()
        }),
        Err(_) => Config::default(),
    }
}

pub fn save(file: &Path, cfg: &Config) {
    if let Some(parent) = file.parent() {
        let _ = std::fs::create_dir_all(parent);
    }
    match serde_json::to_string_pretty(cfg) {
        Ok(text) => {
            if let Err(e) = std::fs::write(file, text) {
                eprintln!("保存配置失败: {}", e);
            }
        }
        Err(e) => eprintln!("序列化配置失败: {}", e),
    }
}
