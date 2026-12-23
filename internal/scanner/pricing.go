package scanner

import (
	"encoding/json"
	"os"
	"strings"
)

// CacheInclusive 表示该 app 的 input_tokens 已包含缓存读/写（计费前需扣除）。
func CacheInclusive(appType string) bool {
	switch appType {
	case "codex", "gemini", "grokbuild":
		return true
	}
	return false
}

var effortSuffixes = []string{"-xhigh", "-high", "-medium", "-low", "-minimal", "-none"}

type PricingEntry struct {
	Name       string  `json:"name"`
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Provider   string  `json:"provider"`
}

type PricingTable struct {
	Models   map[string]PricingEntry
	USDToCNY float64
	Currency string
}

type rawTable struct {
	Models    map[string]PricingEntry    `json:"models"`
	USDToCNY  *float64                   `json:"usdToCny"`
	Currency  string                     `json:"currency"`
	Overrides map[string]json.RawMessage `json:"overrides"`
}

func EmptyPricingTable() *PricingTable {
	return &PricingTable{
		Models:   make(map[string]PricingEntry),
		USDToCNY: 7.2,
		Currency: "USD",
	}
}

// LoadPricing 读取定价表文件；失败时降级为空模型表（汇率 7.2），与原实现一致。
func LoadPricing(path string) *PricingTable {
	data, err := os.ReadFile(path)
	if err != nil {
		return EmptyPricingTable()
	}
	return ParsePricing(string(data))
}

// ParsePricing 解析定价表 JSON，合并 overrides 并将 key 统一小写。
func ParsePricing(text string) *PricingTable {
	var raw rawTable
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return EmptyPricingTable()
	}
	t := &PricingTable{
		Models:   make(map[string]PricingEntry, len(raw.Models)+len(raw.Overrides)),
		USDToCNY: 7.2,
		Currency: "USD",
	}
	if raw.USDToCNY != nil {
		t.USDToCNY = *raw.USDToCNY
	}
	// currency 字段缺失时默认 USD（与 Rust Option<String> 的 unwrap_or_else 对齐）。
	var presence map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &presence); err == nil {
		if _, ok := presence["currency"]; ok {
			t.Currency = raw.Currency
		}
	}
	for k, v := range raw.Models {
		if k == "" {
			continue
		}
		t.Models[strings.ToLower(k)] = v
	}
	for k, rawVal := range raw.Overrides {
		if k == "" {
			continue
		}
		var entry PricingEntry
		if err := json.Unmarshal(rawVal, &entry); err == nil {
			t.Models[strings.ToLower(k)] = entry
		}
	}
	return t
}

func allDigits(b []byte) bool {
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func isDateSuffix(s string) bool {
	// -YYYY-MM-DD
	if len(s) != 11 || s[0] != '-' || s[5] != '-' || s[8] != '-' {
		return false
	}
	return allDigits([]byte(s[1:5])) && allDigits([]byte(s[6:8])) && allDigits([]byte(s[9:11]))
}

func isCompactDateSuffix(s string) bool {
	// -YYYYMMDD
	return len(s) == 9 && s[0] == '-' && allDigits([]byte(s[1:]))
}

// NormalizeModel 小写 -> 去 provider/ 前缀 -> 去 -YYYY-MM-DD 与 -YYYYMMDD 日期后缀。
func NormalizeModel(raw string) string {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return name
	}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if len(name) > 11 && isDateSuffix(name[len(name)-11:]) {
		name = name[:len(name)-11]
	}
	if len(name) > 9 && isCompactDateSuffix(name[len(name)-9:]) {
		name = name[:len(name)-9]
	}
	return name
}

// FindPricing 查价：精确 -> 去 effort 后缀 -> 去 :free 等后缀 -> 最长前缀匹配。
func FindPricing(table *PricingTable, modelID string) (string, *PricingEntry) {
	if table == nil {
		return "", nil
	}
	name := NormalizeModel(modelID)
	if name == "" {
		return "", nil
	}
	if v, ok := table.Models[name]; ok {
		return name, &v
	}
	for _, suf := range effortSuffixes {
		if strings.HasSuffix(name, suf) {
			base := strings.TrimSuffix(name, suf)
			if v, ok := table.Models[base]; ok {
				return base, &v
			}
		}
	}
	if colon := strings.Index(name, ":"); colon > 0 {
		base := name[:colon]
		if v, ok := table.Models[base]; ok {
			return base, &v
		}
	}
	// 最长前缀匹配：两个不同的 key 不可能同时满足「同为 name 的前缀且长度相等」，因此无需排序或分配切片
	bestKey := ""
	hasBest := false
	var bestVal PricingEntry
	for k, v := range table.Models {
		if k != "" && strings.HasPrefix(name, k) {
			if !hasBest || len(k) > len(bestKey) {
				hasBest = true
				bestKey = k
				bestVal = v
			}
		}
	}
	if hasBest {
		return bestKey, &bestVal
	}
	return "", nil
}

// ComputeCost 计算单次请求成本（USD）。p 为 nil 时返回 0。
func ComputeCost(appType string, usage Usage, p *PricingEntry) float64 {
	if p == nil {
		return 0
	}
	const m = 1_000_000.0
	cached := float64(usage.Cached)
	cacheWrite := float64(usage.CacheWrite)
	billableInput := float64(usage.Input)
	if CacheInclusive(appType) {
		billableInput = billableInput - cached - cacheWrite
		if billableInput < 0 {
			billableInput = 0
		}
	}
	return (billableInput*p.Input + float64(usage.Output)*p.Output + cached*p.CacheRead + cacheWrite*p.CacheWrite) / m
}
