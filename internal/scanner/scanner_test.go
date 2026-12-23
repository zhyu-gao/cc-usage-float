package scanner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeModelAndPricing(t *testing.T) {
	jsonText := `{
		"usdToCny": 7.5,
		"models": {
			"GPT-5": {"name": "GPT-5", "input": 2.0, "output": 10.0, "cacheRead": 0.2, "cacheWrite": 2.5},
			"gpt-5-codex-xhigh": {"input": 99, "output": 99},
			"": {"input": 999}
		},
		"overrides": {
			"GPT-5": {"input": 1.5, "output": 8.0, "cacheRead": 0.15, "cacheWrite": 1.0},
			"bad-entry": "not-an-object"
		}
	}`
	table := ParsePricing(jsonText)
	if table.USDToCNY != 7.5 {
		t.Fatalf("USDToCNY = %v, want 7.5", table.USDToCNY)
	}
	if NormalizeModel("openai/GPT-5-2026-01-02") != "gpt-5" {
		t.Fatalf("normalize with dashed date failed: %s", NormalizeModel("openai/GPT-5-2026-01-02"))
	}
	if NormalizeModel("anthropic/claude-sonnet-4-5-20250929") != "claude-sonnet-4-5" {
		t.Fatalf("normalize with compact date failed")
	}
	_, e := FindPricing(table, "openai/gpt-5-2026-01-01")
	if e == nil || e.Input != 1.5 {
		t.Fatalf("expected override input 1.5, got %+v", e)
	}
	_, exact := FindPricing(table, "gpt-5-codex-xhigh")
	if exact == nil || exact.Input != 99 {
		t.Fatalf("effort suffix should prefer exact match before stripping")
	}
	_, stripped := FindPricing(table, "other-model-high")
	if stripped != nil {
		t.Fatalf("unpriced model must stay unpriced")
	}

	// Codex input 含缓存，计费前扣除 cached；Claude 不扣
	u := Usage{Input: 1100, Cached: 1000, Output: 100}
	cCodex := ComputeCost("codex", u, &PricingEntry{Input: 2, Output: 10, CacheRead: 0.2})
	// 新增输入 (1100-1000)=100*2 + 输出 100*10 + 缓存 1000*0.2 = 1400 / 1e6 = 0.0014
	if diff(cCodex, 0.0014) > 1e-12 {
		t.Fatalf("codex cost = %v, want 0.0014", cCodex)
	}
	cClaude := ComputeCost("claude", u, &PricingEntry{Input: 2, Output: 10, CacheRead: 0.2})
	// 1100*2 + 1000 + 200 = 3400 / 1e6
	if diff(cClaude, 0.0034) > 1e-12 {
		t.Fatalf("claude cost = %v, want 0.0034", cClaude)
	}
}

func diff(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}

func TestClaudeParseDedupAnd1hCache(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "s.jsonl")
	line := `{"type":"assistant","timestamp":"2026-01-02T03:04:05.000Z","cwd":"D:\\proj","message":{"id":"m1","model":"claude-sonnet-4-5-20250929","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_1h_input_tokens":8}}}}`
	synthetic := `{"type":"assistant","timestamp":"2026-01-02T03:05:00.000Z","message":{"id":"m2","model":"<synthetic>","usage":{"input_tokens":50,"output_tokens":5}}}`
	os.WriteFile(file, []byte(line+"\r\n"+line+"\n"+synthetic+"\n"), 0o644)

	events := ParseClaudeFile(file)
	if len(events) != 1 {
		t.Fatalf("expected 1 deduped event, got %d", len(events))
	}
	e := events[0]
	if e.Delta.Input != 10 || e.CacheWrite1h != 8 || e.Model != "claude-sonnet-4-5" {
		t.Fatalf("unexpected event: %+v", e)
	}
	if e.Project == nil || *e.Project != `D:\proj` {
		t.Fatalf("project cwd not parsed: %+v", e.Project)
	}
}

func TestCodexDedupAndForkReplay(t *testing.T) {
	dir := t.TempDir()
	parentPath := filepath.Join(dir, "rollout-parent.jsonl")
	childPath := filepath.Join(dir, "rollout-child.jsonl")

	meta := func(id, fork string) string {
		if fork != "" {
			return `{"type":"session_meta","timestamp":"2026-01-02T02:00:00.000Z","payload":{"id":"` + id + `","forked_from_id":"` + fork + `"}}` + "\n"
		}
		return `{"type":"session_meta","timestamp":"2026-01-02T02:00:00.000Z","payload":{"id":"` + id + `"}}` + "\n"
	}
	tc := func(model string) string {
		return `{"type":"turn_context","timestamp":"2026-01-02T02:00:01.000Z","payload":{"model":"` + model + `"}}` + "\n"
	}
	tcEvent := func(ts, lastJSON, totalJSON string) string {
		return `{"type":"event_msg","timestamp":"` + ts + `","payload":{"type":"token_count","info":{"last_token_usage":` + lastJSON + `,"total_token_usage":` + totalJSON + `}}}` + "\n"
	}

	l1 := `{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20}`
	l2 := `{"input_tokens":120,"cached_input_tokens":50,"output_tokens":30}`
	l3 := `{"input_tokens":110,"cached_input_tokens":20,"output_tokens":15}`
	t1 := `{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20}`
	t2 := `{"input_tokens":220,"cached_input_tokens":90,"output_tokens":50}`
	t3 := `{"input_tokens":330,"cached_input_tokens":110,"output_tokens":65}`

	// 父会话 3 次请求；其中第 2 条原样重写一次完全相同的 token_count 快照（签名 total|last 相同，需去重）
	dup := `{"type":"event_msg","timestamp":"2026-01-02T02:00:03.100Z","payload":{"type":"token_count","rate_limits":{"limit_id":"codex"},"info":{"last_token_usage":` + l2 + `,"total_token_usage":` + t2 + `}}}` + "\n"
	pLines := meta("P1", "") + tc("gpt-5") +
		`{"type":"event_msg","timestamp":"2026-01-02T02:00:02.000Z","payload":{"type":"token_count","rate_limits":{"limit_id":"codex"},"info":{"last_token_usage":` + l1 + `,"total_token_usage":` + t1 + `}}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-01-02T02:00:03.000Z","payload":{"type":"token_count","rate_limits":{"limit_id":"codex"},"info":{"last_token_usage":` + l2 + `,"total_token_usage":` + t2 + `}}}` + "\n" +
		dup + tcEvent("2026-01-02T02:00:04.000Z", l3, t3)
	os.WriteFile(parentPath, []byte(pLines), 0o644)

	// 子会话重放了父会话前 2 条签名（使用父的 total/last 组合），随后 1 条自己的新请求
	cLines := meta("C1", "P1") + tc("gpt-5") +
		`{"type":"event_msg","timestamp":"2026-01-02T02:01:00.000Z","payload":{"type":"token_count","info":{"last_token_usage":` + l1 + `,"total_token_usage":` + t1 + `}}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-01-02T02:01:01.000Z","payload":{"type":"token_count","info":{"last_token_usage":` + l2 + `,"total_token_usage":` + t2 + `}}}` + "\n" +
		tcEvent("2026-01-02T02:01:02.000Z", l1, `{"input_tokens":1000,"cached_input_tokens":400,"output_tokens":200}`)
	os.WriteFile(childPath, []byte(cLines), 0o644)

	p1, ok := ParseCodexFile(parentPath)
	if !ok {
		t.Fatal("parse parent failed")
	}
	c1, ok := ParseCodexFile(childPath)
	if !ok {
		t.Fatal("parse child failed")
	}
	// 父：第2、3行非0计数 3 条（重复快照被丢弃），child 自身 3 条
	if len(p1.Events) != 3 {
		t.Fatalf("parent events = %d, want 3 (duplicate snapshot should be filtered)", len(p1.Events))
	}
	// 注意父的第1、2条 sig 为 total|last 组合，第3条为 t3|l3；子重放前2条应与父前2条签名完全一致
	if p1.Events[0].Sig != c1.Events[0].Sig || p1.Events[1].Sig != c1.Events[1].Sig {
		t.Fatalf("child replay sigs do not match parent: %v vs %v", c1.Events[0].Sig, p1.Events[0].Sig)
	}

	all := ResolveForkedEvents([]ParsedFile{*p1, *c1})
	// 父 3 条 + 子剔除 2 条重放后剩 1 条 = 4 条
	if len(all) != 4 {
		t.Fatalf("resolved forked events = %d, want 4", len(all))
	}
}

func TestWindowAndSnapshotAggregation(t *testing.T) {
	extra := ExtraRoots{}
	s := NewScanner()
	now := int64(1767248400000) // 固定时刻，仅验证窗口边界
	w1 := resolveWindow("today", now)
	if w1.bucket != "hour" || w1.start != StartOfDay(now) {
		t.Fatalf("today window wrong: %+v", w1)
	}
	w7 := resolveWindow("7d", now)
	if w7.bucket != "day" || w7.start != StartOfDay(now)-6*DayMs {
		t.Fatalf("7d window wrong: %+v", w7)
	}
	wAll := resolveWindow("all", now)
	if wAll.start != 0 {
		t.Fatalf("all window start should be 0")
	}
	snap := s.BuildSnapshot("today", extra, EmptyPricingTable())
	if len(snap.Buckets) != 24 {
		t.Fatalf("today snapshot should have 24 hourly buckets, got %d", len(snap.Buckets))
	}
}
