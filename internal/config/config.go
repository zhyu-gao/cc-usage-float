package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/zhyu-gao/cc-usage-float/internal/scanner"
)

// Config 持久化到 %APPDATA%\io.ccusage.float\config.json，字段名与 Rust 版完全兼容。
type Config struct {
	X              *int               `json:"x"`
	Y              *int               `json:"y"`
	Range          string             `json:"range"`
	Theme          string             `json:"theme"`
	Opacity        float64            `json:"opacity"`
	AlwaysOnTop    bool               `json:"alwaysOnTop"`
	RefreshSeconds float64            `json:"refreshSeconds"`
	ExtraRoots     scanner.ExtraRoots `json:"extraRoots"`
	Expanded       bool               `json:"expanded"`
	Edge           *string            `json:"edge"`
	SnapEnabled    bool               `json:"snapEnabled"`
	AutoHide       bool               `json:"autoHide"`
}

func Default() Config {
	return Config{
		X:              nil,
		Y:              nil,
		Range:          "today",
		Theme:          "light",
		Opacity:        1.0,
		AlwaysOnTop:    true,
		RefreshSeconds: 30.0,
		ExtraRoots: scanner.ExtraRoots{
			Codex:  []string{},
			Claude: []string{},
		},
		Expanded:    false,
		Edge:        nil,
		SnapEnabled: true,
		AutoHide:    true,
	}
}

func AppConfigDir() string {
	dir := filepath.Join(os.Getenv("APPDATA"), "io.ccusage.float")
	if os.Getenv("APPDATA") == "" {
		dir = "."
	}
	return dir
}

func ConfigFile(dir string) string {
	return filepath.Join(dir, "config.json")
}

// Load 读取配置；缺失字段用默认值补齐（等价于 serde(default)），解析失败回退默认配置。
func Load(file string) Config {
	cfg := Default()
	data, err := os.ReadFile(file)
	if err != nil {
		return cfg
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Default()
	}
	// 防止 JSON 显式写入 null 把切片变成 nil
	if cfg.ExtraRoots.Codex == nil {
		cfg.ExtraRoots.Codex = []string{}
	}
	if cfg.ExtraRoots.Claude == nil {
		cfg.ExtraRoots.Claude = []string{}
	}
	return cfg
}

// Save 以 2 空格缩进写入配置文件（不转义 HTML 字符，与 serde_json::to_string_pretty 一致）。
func Save(file string, cfg Config) error {
	if cfg.ExtraRoots.Codex == nil {
		cfg.ExtraRoots.Codex = []string{}
	}
	if cfg.ExtraRoots.Claude == nil {
		cfg.ExtraRoots.Claude = []string{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		return err
	}
	// Encode 末尾自带换行，serde_json::to_string_pretty 不带换行，去掉以保持格式一致
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if parent := filepath.Dir(file); parent != "" && parent != "." {
		_ = os.MkdirAll(parent, 0o755)
	}
	return os.WriteFile(file, out, 0o644)
}
