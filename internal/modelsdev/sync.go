package modelsdev

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var providerPriority = []string{
	"openai",
	"anthropic",
	"google",
	"xai",
	"deepseek",
	"qwen",
	"moonshotai",
	"zhipuai",
	"minimax",
	"mistral",
	"groq",
}

func providerRank(id string) int {
	for i, p := range providerPriority {
		if p == id {
			return i
		}
	}
	return len(providerPriority)
}

type rawCost struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

type rawModel struct {
	Name string   `json:"name"`
	Cost *rawCost `json:"cost"`
}

type rawProvider struct {
	Models map[string]rawModel `json:"models"`
}

func f64Or(v *float64, def float64) float64 {
	if v == nil {
		return def
	}
	return *v
}

func trimAllSuffix(s, suffix string) string {
	for strings.HasSuffix(s, suffix) {
		s = strings.TrimSuffix(s, suffix)
	}
	return s
}

// Sync 从 https://models.dev/api.json 拉取定价并写入指定 pricing.json，返回写入的模型数。
// 规则与 Rust 版一致：provider 优先级、只取基础档、effort 后缀补别名、overrides 不被覆盖。
func Sync(file string) (int, error) {
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	client := &http.Client{Timeout: 60 * time.Second, Transport: tr}
	resp, err := client.Get("https://models.dev/api.json")
	if err != nil {
		return 0, fmt.Errorf("请求 models.dev 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("请求 models.dev 失败: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, fmt.Errorf("读取 models.dev 响应失败: %w", err)
	}

	// 按文档原始顺序读取 provider 列表（与 serde_json preserve_order + 稳定排序对齐）
	dec2 := json.NewDecoder(bytes.NewReader(body))
	firstTok, err := dec2.Token()
	if err != nil {
		return 0, fmt.Errorf("解析 models.dev 响应失败: %w", err)
	}
	if d, ok := firstTok.(json.Delim); !ok || d != '{' {
		return 0, fmt.Errorf("解析 models.dev 响应失败: 顶层不是 JSON 对象")
	}

	type namedProvider struct {
		id  string
		mod map[string]rawModel
	}
	var ordered []namedProvider
	for dec2.More() {
		kt, err := dec2.Token()
		if err != nil {
			return 0, fmt.Errorf("解析 models.dev provider key 失败: %w", err)
		}
		pid, _ := kt.(string)
		var pv rawProvider
		if err := dec2.Decode(&pv); err != nil {
			continue
		}
		ordered = append(ordered, namedProvider{id: pid, mod: pv.Models})
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return providerRank(ordered[i].id) < providerRank(ordered[j].id)
	})

	existing := map[string]any{}
	if data, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(data, &existing)
	}
	overrides := map[string]any{}
	if ov, ok := existing["overrides"].(map[string]any); ok {
		for k, v := range ov {
			overrides[k] = v
		}
	}
	usdToCNY := float64(7.2)
	if r, ok := existing["usdToCny"].(float64); ok {
		usdToCNY = r
	}

	picked := make(map[string]map[string]any)
	for _, np := range ordered {
		if np.mod == nil {
			continue
		}
		for id, m := range np.mod {
			if m.Cost == nil || m.Cost.Input == nil {
				continue
			}
			key := strings.ToLower(id)
			input := *m.Cost.Input
			name := m.Name
			if name == "" {
				name = key
			}
			entry := map[string]any{
				"name":       name,
				"input":      input,
				"output":     f64Or(m.Cost.Output, 0),
				"cacheRead":  f64Or(m.Cost.CacheRead, 0),
				"cacheWrite": f64Or(m.Cost.CacheWrite, 0),
				"provider":   np.id,
			}
			prev, exists := picked[key]
			if !exists {
				picked[key] = entry
			} else {
				prevInput, _ := prev["input"].(float64)
				if prevInput == 0 && input > 0 {
					picked[key] = entry
				}
			}
		}
	}

	// 里层用 effort 后缀区分档位、外层没有的，补一个无后缀别名
	snapshotKeys := make([]string, 0, len(picked))
	for k := range picked {
		snapshotKeys = append(snapshotKeys, k)
	}
	sort.Strings(snapshotKeys)
	suffixes := []string{"-xhigh", "-high", "-medium", "-low", "-minimal"}
	for _, key := range snapshotKeys {
		for _, suf := range suffixes {
			if strings.HasSuffix(key, suf) {
				base := strings.TrimSuffix(key, suf)
				if _, exists := picked[base]; !exists {
					alias := make(map[string]any, len(picked[key]))
					for k, v := range picked[key] {
						alias[k] = v
					}
					if name, ok := alias["name"].(string); ok {
						trimmed := trimAllSuffix(name, suf)
						trimmed = trimAllSuffix(trimmed, strings.ToUpper(suf))
						alias["name"] = trimmed
					}
					picked[base] = alias
				}
				break
			}
		}
	}

	for k, v := range overrides {
		if m, ok := v.(map[string]any); ok {
			picked[strings.ToLower(k)] = m
		}
	}

	out := map[string]any{
		"_comment":  "单位 USD / 100万 tokens。input=新增输入 output=输出 cacheRead=缓存命中 cacheWrite=缓存写入。由 Go 端从 models.dev 生成；overrides 里的条目重跑不会丢，可自行改价。",
		"updatedAt": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"currency":  "USD",
		"usdToCny":  usdToCNY,
		"overrides": overrides,
		"models":    picked,
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return 0, err
	}
	data := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))

	if parent := filepath.Dir(file); parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return 0, fmt.Errorf("创建目录 %s 失败: %w", parent, err)
		}
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		return 0, fmt.Errorf("写入 %s 失败: %w", file, err)
	}
	return len(picked), nil
}
