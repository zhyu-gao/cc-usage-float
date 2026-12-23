package state

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zhyu-gao/cc-usage-float/internal/config"
	"github.com/zhyu-gao/cc-usage-float/internal/scanner"
)

type AppState struct {
	mu          sync.Mutex
	cfg         config.Config
	pricing     *scanner.PricingTable
	pricingFile string
	configFile  string
	snapshots   map[string]scanner.Snapshot
	expanded    bool
	mini        bool

	scanMu  sync.Mutex
	scanner *scanner.Scanner

	pushMu sync.RWMutex
	onPush func(payloadJSON []byte)
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneConfig(c config.Config) config.Config {
	c.X = clonePtr(c.X)
	c.Y = clonePtr(c.Y)
	c.Edge = clonePtr(c.Edge)
	c.ExtraRoots.Codex = append([]string(nil), c.ExtraRoots.Codex...)
	if c.ExtraRoots.Codex == nil {
		c.ExtraRoots.Codex = []string{}
	}
	c.ExtraRoots.Claude = append([]string(nil), c.ExtraRoots.Claude...)
	if c.ExtraRoots.Claude == nil {
		c.ExtraRoots.Claude = []string{}
	}
	return c
}

func NewAppState(embeddedPricing string) *AppState {
	dir := config.AppConfigDir()
	_ = os.MkdirAll(dir, 0o755)
	configFile := config.ConfigFile(dir)
	cfg := config.Load(configFile)

	pricingFile := filepath.Join(dir, "pricing.json")
	if _, err := os.Stat(pricingFile); os.IsNotExist(err) {
		_ = os.WriteFile(pricingFile, []byte(embeddedPricing), 0o644)
	}
	var table *scanner.PricingTable
	if _, err := os.Stat(pricingFile); err == nil {
		table = scanner.LoadPricing(pricingFile)
	} else {
		table = scanner.ParsePricing(embeddedPricing)
	}

	return &AppState{
		cfg:         cfg,
		pricing:     table,
		pricingFile: pricingFile,
		configFile:  configFile,
		snapshots:   make(map[string]scanner.Snapshot),
		expanded:    false,
		mini:        cfg.Edge != nil && cfg.AutoHide,
		scanner:     scanner.NewScanner(),
	}
}

func (s *AppState) SetOnPush(fn func(payloadJSON []byte)) {
	s.pushMu.Lock()
	s.onPush = fn
	s.pushMu.Unlock()
}

func (s *AppState) ConfigSnapshot() config.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneConfig(s.cfg)
}

func (s *AppState) ConfigFile() string  { return s.configFile }
func (s *AppState) PricingFile() string { return s.pricingFile }

func (s *AppState) Expanded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.expanded
}

func (s *AppState) IsMini() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mini
}

func (s *AppState) Edge() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clonePtr(s.cfg.Edge)
}

func (s *AppState) AlwaysOnTop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.AlwaysOnTop
}

func (s *AppState) Range() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Range
}

func (s *AppState) RefreshSeconds() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.RefreshSeconds
}

func (s *AppState) SaveConfig() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = config.Save(s.configFile, s.cfg)
}

// ApplyShapeState 原子更新 expanded / mini / cfg.Expanded 并持久化。
func (s *AppState) ApplyShapeState(expanded, mini bool) {
	s.UpdateConfig(func(c *config.Config) {
		c.Expanded = expanded
		s.expanded = expanded
		s.mini = mini
	})
}

func (s *AppState) SetMiniFlag(mini bool) {
	s.mu.Lock()
	s.mini = mini
	s.mu.Unlock()
}

// UpdateConfig 在锁内修改配置并落盘。fn 内禁止调用其它 AppState 方法（锁不可重入）。
func (s *AppState) UpdateConfig(fn func(c *config.Config)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
	_ = config.Save(s.configFile, s.cfg)
}

func (s *AppState) ReloadPricing() {
	file := s.PricingFile()
	table := scanner.LoadPricing(file)
	s.mu.Lock()
	s.pricing = table
	s.snapshots = make(map[string]scanner.Snapshot)
	s.mu.Unlock()
}

// GetSnapshot 取一份快照；未命中缓存且 force=false 时直接复用缓存。扫描期间不持状态锁。
func (s *AppState) GetSnapshot(preset string, force bool) scanner.Snapshot {
	if !force {
		s.mu.Lock()
		if snap, ok := s.snapshots[preset]; ok {
			s.mu.Unlock()
			return snap
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	extra := cloneConfig(s.cfg).ExtraRoots
	table := s.pricing
	s.mu.Unlock()

	s.scanMu.Lock()
	snap := s.scanner.BuildSnapshot(preset, extra, table)
	s.scanMu.Unlock()

	s.mu.Lock()
	s.snapshots[preset] = snap
	s.mu.Unlock()
	return snap
}

// UIState 对应推送给前端的 state 事件 / state_get 返回值。
type UIState struct {
	Expanded       bool              `json:"expanded"`
	Range          string            `json:"range"`
	Theme          string            `json:"theme"`
	Opacity        float64           `json:"opacity"`
	AlwaysOnTop    bool              `json:"alwaysOnTop"`
	RefreshSeconds float64           `json:"refreshSeconds"`
	PricingRate    float64           `json:"pricingRate"`
	Edge           *string           `json:"edge"`
	Mini           bool              `json:"mini"`
	Snapshot       *scanner.Snapshot `json:"snapshot"`
}

func (s *AppState) UIStateJSON(snapshot *scanner.Snapshot) []byte {
	s.mu.Lock()
	rate := 7.2
	if s.pricing != nil {
		rate = s.pricing.USDToCNY
	}
	st := UIState{
		Expanded:       s.expanded,
		Range:          s.cfg.Range,
		Theme:          s.cfg.Theme,
		Opacity:        s.cfg.Opacity,
		AlwaysOnTop:    s.cfg.AlwaysOnTop,
		RefreshSeconds: s.cfg.RefreshSeconds,
		PricingRate:    rate,
		Edge:           clonePtr(s.cfg.Edge),
		Mini:           s.mini,
		Snapshot:       snapshot,
	}
	s.mu.Unlock()

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(st); err != nil {
		return []byte("{}")
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func (s *AppState) PushState(snapshot *scanner.Snapshot) {
	payload := s.UIStateJSON(snapshot)
	s.pushMu.RLock()
	fn := s.onPush
	s.pushMu.RUnlock()
	if fn != nil {
		fn(payload)
	}
}

func (s *AppState) RefreshAll() {
	preset := s.Range()
	snap := s.GetSnapshot(preset, true)
	if preset != "today" {
		// 收起态也要「今日」；preset 已是 today 时不必重复强扫
		_ = s.GetSnapshot("today", true)
	}
	s.PushState(&snap)
}

func (s *AppState) StartRefreshLoop(stopCh <-chan struct{}) {
	go func() {
		for {
			secs := s.RefreshSeconds()
			if secs < 5 {
				secs = 5
			}
			timer := time.NewTimer(time.Duration(secs * float64(time.Second)))
			select {
			case <-stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
			preset := s.Range()
			snap := s.GetSnapshot(preset, true)
			s.PushState(&snap)
		}
	}()
}

// ---------------------------------------------------------------- 设置项变更（统一落盘 + 推送）

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (s *AppState) SetRange(preset string) {
	s.UpdateConfig(func(c *config.Config) { c.Range = preset })
	snap := s.GetSnapshot(preset, true)
	s.PushState(&snap)
}

func (s *AppState) SetTheme(theme string) {
	s.UpdateConfig(func(c *config.Config) { c.Theme = theme })
	s.PushState(nil)
}

func (s *AppState) SetOpacity(v float64) {
	s.UpdateConfig(func(c *config.Config) { c.Opacity = math.Max(0.4, math.Min(1.0, v)) })
	s.PushState(nil)
}

// SetAlwaysOnTopState 只更新状态与持久化；窗口 Z 序由桌面层设置。
func (s *AppState) SetAlwaysOnTopState(v bool) {
	s.UpdateConfig(func(c *config.Config) { c.AlwaysOnTop = v })
	s.PushState(nil)
}

func (s *AppState) SetRefreshSeconds(sec float64) {
	if sec <= 0 {
		sec = 30
	}
	s.UpdateConfig(func(c *config.Config) { c.RefreshSeconds = sec })
	s.PushState(nil)
}
