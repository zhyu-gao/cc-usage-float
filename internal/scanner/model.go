package scanner

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	HourMs = int64(3600 * 1000)
	DayMs  = int64(24 * HourMs)
)

// Usage 表示一组 token 计数。对 Codex/OpenAI，Input 已包含 Cached 与 CacheWrite。
type Usage struct {
	Input      int64
	Cached     int64
	CacheWrite int64
	Output     int64
}

// optInt 是零分配的 Optional<i64>，用于内部状态机精确区分 None 与 0。
type optInt struct {
	v  int64
	ok bool
}

func someInt(v int64) optInt { return optInt{v: v, ok: true} }

func maxOptInt(a, b optInt) optInt {
	if !a.ok {
		return b
	}
	if !b.ok {
		return a
	}
	if a.v >= b.v {
		return a
	}
	return b
}

// Timing 记录由日志事件顺序推算出的请求耗时与首字延迟（毫秒）。
type Timing struct {
	LatencyMs    int64
	FirstTokenMs *int64
}

// Event 是跨 Codex / Claude 归一化后的单次请求事件。
type Event struct {
	Sig          string
	Delta        Usage
	Model        string
	TS           *int64
	Timing       *Timing
	CacheWrite1h int64
	Project      *string
}

// decodeObject 使用 UseNumber 解码 JSON 对象，以精确复刻 serde_json 的 as_i64 / as_f64 语义。
func decodeObject(raw string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// asI64 等价于 serde_json Value::as_i64：仅接受整数形式（含整数字面量浮点走 asF64）。
func asI64(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
	case float64:
		if n == float64(int64(n)) {
			return int64(n), true
		}
	}
	return 0, false
}

// numAt 等价于 Rust num_at：先 as_i64，再 as_f64 截断，缺省 0。
func numAt(obj map[string]any, key string) int64 {
	if obj == nil {
		return 0
	}
	v, exists := obj[key]
	if !exists {
		return 0
	}
	if i, ok := asI64(v); ok {
		return i
	}
	if n, ok := v.(json.Number); ok {
		if f, err := n.Float64(); err == nil {
			return int64(f)
		}
	}
	return 0
}

// numI64 等价于 Rust 里只调 as_i64() 的位置。
func numI64(obj map[string]any, key string) int64 {
	if obj == nil {
		return 0
	}
	i, _ := asI64(obj[key])
	return i
}

// firstExisting 按顺序返回第一个存在的 key（即使值为 null），与 Rust .get(a).or_else(|| .get(b)) 一致。
func firstExisting(obj map[string]any, keys ...string) (any, bool) {
	if obj == nil {
		return nil, false
	}
	for _, k := range keys {
		if v, ok := obj[k]; ok {
			return v, true
		}
	}
	return nil, false
}

// ParseTSMs 解析日志时间戳：优先 RFC3339（带偏移），无时区格式按本地时间解释。
func ParseTSMs(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli(), true
	}
	// 兼容 "YYYY-MM-DDTHH:MM:SS(.f)" 与 "YYYY-MM-DD HH:MM:SS(.f)"，无时区按本地时间
	naiveLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999",
	}
	// RFC3339 但未带时区的变体（如 "2006-01-02T15:04:05.123+08:00" 已由上面覆盖）
	for _, layout := range naiveLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

// StartOfDay 返回给定毫秒时间戳所在本地自然日的零点毫秒。
func StartOfDay(ts int64) int64 {
	t := time.UnixMilli(ts).In(time.Local)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local).UnixMilli()
}

type window struct {
	start  int64
	end    int64
	bucket string
}

func resolveWindow(preset string, now int64) window {
	today := StartOfDay(now)
	switch preset {
	case "7d":
		return window{start: today - 6*DayMs, end: now, bucket: "day"}
	case "30d":
		return window{start: today - 29*DayMs, end: now, bucket: "day"}
	case "all":
		return window{start: 0, end: now, bucket: "day"}
	default:
		return window{start: today, end: now, bucket: "hour"}
	}
}

// truncateHead 截取前 n 字节，回退到 UTF-8 字符边界，与 Rust truncate_head 等价。
func truncateHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// trimLineEnd 去掉行尾 CR / LF。
func trimLineEnd(b []byte) string {
	return string(bytes.TrimRight(b, "\r\n"))
}

// ---------------------------------------------------------------- 快照 JSON 结构（与 Rust serde 完全一致）

type Summary struct {
	Cost       float64 `json:"cost"`
	Requests   int64   `json:"requests"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cacheRead"`
	CacheWrite int64   `json:"cacheWrite"`
	Tokens     int64   `json:"tokens"`
	HitRate    float64 `json:"hitRate"`
	AvgCost    float64 `json:"avgCost"`
}

type ModelStat struct {
	Model     string  `json:"model"`
	Requests  int64   `json:"requests"`
	Cost      float64 `json:"cost"`
	Tokens    int64   `json:"tokens"`
	Input     int64   `json:"input"`
	Output    int64   `json:"output"`
	CacheRead int64   `json:"cacheRead"`
}

type AppStat struct {
	AppType  string  `json:"appType"`
	Requests int64   `json:"requests"`
	Cost     float64 `json:"cost"`
	Tokens   int64   `json:"tokens"`
}

type Bucket struct {
	TS       int64   `json:"ts"`
	Label    string  `json:"label"`
	Cost     float64 `json:"cost"`
	Tokens   int64   `json:"tokens"`
	Requests int64   `json:"requests"`
}

type DetailRow struct {
	TS         int64    `json:"ts"`
	Time       string   `json:"time"`
	Date       string   `json:"date"`
	AppType    string   `json:"appType"`
	Model      string   `json:"model"`
	Input      int64    `json:"input"`
	Output     int64    `json:"output"`
	CacheRead  int64    `json:"cacheRead"`
	CacheWrite int64    `json:"cacheWrite"`
	Tokens     int64    `json:"tokens"`
	Cost       float64  `json:"cost"`
	Priced     bool     `json:"priced"`
	TTFTMs     *int64   `json:"ttftMs"`
	Speed      *float64 `json:"speed"`
	LatencyMs  *int64   `json:"latencyMs"`
	Project    *string  `json:"project"`
}

type Sources struct {
	CodexFiles     int `json:"codexFiles"`
	ClaudeFiles    int `json:"claudeFiles"`
	CodexRequests  int `json:"codexRequests"`
	ClaudeRequests int `json:"claudeRequests"`
	Rows           int `json:"rows"`
}

type RangeInfo struct {
	Preset string `json:"preset"`
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
	Bucket string `json:"bucket"`
}

type Snapshot struct {
	GeneratedAt    int64       `json:"generatedAt"`
	Range          RangeInfo   `json:"range"`
	Summary        Summary     `json:"summary"`
	Models         []ModelStat `json:"models"`
	Apps           []AppStat   `json:"apps"`
	Buckets        []Bucket    `json:"buckets"`
	Detail         []DetailRow `json:"detail"`
	UnpricedModels []string    `json:"unpricedModels"`
	Sources        Sources     `json:"sources"`
}
