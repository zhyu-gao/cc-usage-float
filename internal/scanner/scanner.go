package scanner

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type ExtraRoots struct {
	Codex  []string `json:"codex"`
	Claude []string `json:"claude"`
}

type cacheEntry[T any] struct {
	mtimeMs int64
	size    int64
	value   T
}

// Scanner 持有按 mtime + size 缓存的解析结果，只重新解析改动过的文件。
// 非并发安全：并发调用方需自行加锁（AppState 使用 scanMu 串行化扫描）。
type Scanner struct {
	codexCache  map[string]cacheEntry[ParsedFile]
	claudeCache map[string]cacheEntry[[]Event]
}

func NewScanner() *Scanner {
	return &Scanner{
		codexCache:  make(map[string]cacheEntry[ParsedFile]),
		claudeCache: make(map[string]cacheEntry[[]Event]),
	}
}

func homeDir() string {
	if h := os.Getenv("USERPROFILE"); h != "" {
		return h
	}
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func defaultRoots() (codexRoots, claudeRoots []string) {
	home := homeDir()
	return []string{filepath.Join(home, ".codex", "sessions")},
		[]string{filepath.Join(home, ".claude", "projects")}
}

func isRolloutFile(name string) bool {
	return strings.HasSuffix(name, ".jsonl") && strings.HasPrefix(name, "rollout-") && !strings.Contains(name, ".zst")
}

func isClaudeSessionFile(name string) bool {
	return strings.HasSuffix(name, ".jsonl")
}

func walkFiles(dir string, filter func(string) bool, out *[]string, depth int) {
	if depth > 6 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, de := range entries {
		p := filepath.Join(dir, de.Name())
		if de.IsDir() {
			walkFiles(p, filter, out, depth+1)
		} else if de.Type().IsRegular() {
			if filter(de.Name()) {
				*out = append(*out, p)
			}
		}
	}
}

func collectFiles(roots []string, filter func(string) bool) []string {
	out := make([]string, 0, 64)
	for _, root := range roots {
		if root == "" {
			continue
		}
		if _, err := os.Stat(root); err != nil {
			continue
		}
		walkFiles(root, filter, &out, 0)
	}
	return out
}

func (s *Scanner) cachedCodex(path string) (ParsedFile, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return ParsedFile{}, false
	}
	mt, size := info.ModTime().UnixMilli(), info.Size()
	if e, ok := s.codexCache[path]; ok && e.mtimeMs == mt && e.size == size {
		return e.value, true
	}
	parsed, ok := ParseCodexFile(path)
	if !ok || parsed == nil {
		return ParsedFile{}, false
	}
	s.codexCache[path] = cacheEntry[ParsedFile]{mtimeMs: mt, size: size, value: *parsed}
	return *parsed, true
}

func (s *Scanner) cachedClaude(path string) []Event {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	mt, size := info.ModTime().UnixMilli(), info.Size()
	if e, ok := s.claudeCache[path]; ok && e.mtimeMs == mt && e.size == size {
		return e.value
	}
	events := ParseClaudeFile(path)
	s.claudeCache[path] = cacheEntry[[]Event]{mtimeMs: mt, size: size, value: events}
	return events
}

type row struct {
	ts         int64
	app        string
	model      string
	input      int64
	output     int64
	cacheRead  int64
	cacheWrite int64
	tokens     int64
	cost       float64
	priced     bool
	latencyMs  *int64
	ttftMs     *int64
	speed      *float64
	project    *string
}

func maxI64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// BuildSnapshot 构造指定时间窗（today / 7d / 30d / all）的聚合快照。
func (s *Scanner) BuildSnapshot(preset string, extra ExtraRoots, pricing *PricingTable) Snapshot {
	now := time.Now().UnixMilli()
	win := resolveWindow(preset, now)

	codexRoots, claudeRoots := defaultRoots()
	for _, r := range extra.Codex {
		if r != "" {
			codexRoots = append(codexRoots, r)
		}
	}
	for _, r := range extra.Claude {
		if r != "" {
			claudeRoots = append(claudeRoots, r)
		}
	}

	// ---- Codex
	codexFiles := collectFiles(codexRoots, isRolloutFile)
	parsedCodex := make([]ParsedFile, 0, len(codexFiles))
	for _, file := range codexFiles {
		if p, ok := s.cachedCodex(file); ok && len(p.Events) > 0 {
			parsedCodex = append(parsedCodex, p)
		}
	}
	codexEvents := ResolveForkedEvents(parsedCodex)

	// ---- Claude
	claudeFiles := collectFiles(claudeRoots, isClaudeSessionFile)
	claudeEvents := make([]Event, 0)
	for _, file := range claudeFiles {
		claudeEvents = append(claudeEvents, s.cachedClaude(file)...)
	}

	// ---- 计价与筛选
	unpricedSet := make(map[string]struct{})
	rows := make([]row, 0)

	// 按模型名缓存本次快照的查价结果（未定价模型在长前缀表中的匹配不必每条请求重复执行）
	type priceLookup struct {
		entry *PricingEntry
	}
	priceCache := make(map[string]priceLookup, 16)

	pushEvent := func(e *Event, app string) {
		if e.TS == nil {
			return
		}
		ts := *e.TS
		if ts < win.start || ts > win.end {
			return
		}
		model := e.Model
		if model == "" {
			model = "unknown"
		}
		lk, cached := priceCache[model]
		if !cached {
			_, found := FindPricing(pricing, model)
			lk = priceLookup{entry: found}
			priceCache[model] = lk
		}
		p := lk.entry
		if p == nil {
			unpricedSet[model] = struct{}{}
		}
		total := ComputeCost(app, e.Delta, p)
		if e.CacheWrite1h != 0 {
			cwPrice := float64(0)
			if p != nil {
				cwPrice = p.CacheWrite
			}
			total += float64(e.CacheWrite1h) * 1.6 * cwPrice / 1_000_000.0
		}
		freshInput := e.Delta.Input
		if app == "codex" || app == "gemini" {
			freshInput = maxI64(e.Delta.Input-e.Delta.Cached-e.Delta.CacheWrite, 0)
		}
		var speed *float64
		var latPtr, ttftPtr *int64
		if e.Timing != nil {
			lat := e.Timing.LatencyMs
			latPtr = &lat
			ft := int64(0)
			if e.Timing.FirstTokenMs != nil {
				ft = *e.Timing.FirstTokenMs
			}
			genMs := lat - ft
			if genMs < 1 {
				genMs = 1
			}
			if e.Delta.Output >= 100 {
				sp := float64(e.Delta.Output) / float64(genMs) * 1000.0
				speed = &sp
			}
			if e.Timing.FirstTokenMs != nil {
				v := *e.Timing.FirstTokenMs
				ttftPtr = &v
			}
		}
		rows = append(rows, row{
			ts:         ts,
			app:        app,
			model:      model,
			input:      freshInput,
			output:     e.Delta.Output,
			cacheRead:  e.Delta.Cached,
			cacheWrite: e.Delta.CacheWrite,
			tokens:     freshInput + e.Delta.Output + e.Delta.Cached + e.Delta.CacheWrite,
			cost:       total,
			priced:     p != nil,
			latencyMs:  latPtr,
			ttftMs:     ttftPtr,
			speed:      speed,
			project:    e.Project,
		})
	}

	for i := range codexEvents {
		pushEvent(&codexEvents[i], "codex")
	}
	for i := range claudeEvents {
		pushEvent(&claudeEvents[i], "claude")
	}

	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ts < rows[j].ts })

	// ---- 汇总
	var summary Summary
	byModel := make(map[string]*ModelStat)
	byApp := make(map[string]*AppStat)
	for i := range rows {
		r := &rows[i]
		summary.Cost += r.cost
		summary.Requests++
		summary.Input += r.input
		summary.Output += r.output
		summary.CacheRead += r.cacheRead
		summary.CacheWrite += r.cacheWrite

		m, ok := byModel[r.model]
		if !ok {
			m = &ModelStat{Model: r.model}
			byModel[r.model] = m
		}
		m.Requests++
		m.Cost += r.cost
		m.Tokens += r.tokens
		m.Input += r.input
		m.Output += r.output
		m.CacheRead += r.cacheRead

		a, ok := byApp[r.app]
		if !ok {
			a = &AppStat{AppType: r.app}
			byApp[r.app] = a
		}
		a.Requests++
		a.Cost += r.cost
		a.Tokens += r.tokens
	}

	cacheable := summary.Input + summary.CacheWrite + summary.CacheRead
	summary.Tokens = summary.Input + summary.Output + summary.CacheWrite + summary.CacheRead
	if cacheable > 0 {
		summary.HitRate = float64(summary.CacheRead) / float64(cacheable)
	}
	if summary.Requests > 0 {
		summary.AvgCost = summary.Cost / float64(summary.Requests)
	}

	// ---- 时间桶
	buckets := make([]Bucket, 0, 24)
	if win.bucket == "hour" {
		base := StartOfDay(now)
		for h := 0; h < 24; h++ {
			buckets = append(buckets, Bucket{
				TS:    base + int64(h)*HourMs,
				Label: pad2(h) + ":00",
			})
		}
		for i := range rows {
			r := &rows[i]
			idx := (r.ts - base) / HourMs
			if idx >= 0 && idx < 24 {
				b := &buckets[idx]
				b.Cost += r.cost
				b.Tokens += r.tokens
				b.Requests++
			}
		}
	} else {
		firstTS := now
		if len(rows) > 0 {
			firstTS = rows[0].ts
		}
		start := StartOfDay(win.start)
		if win.start == 0 {
			start = StartOfDay(firstTS)
		}
		days := maxI64((StartOfDay(now)-start)/DayMs, 0) + 1
		index := make(map[int64]int, days)
		for i := int64(0); i < days; i++ {
			ts := start + i*DayMs
			t := time.UnixMilli(ts).In(time.Local)
			index[ts] = len(buckets)
			buckets = append(buckets, Bucket{
				TS:    ts,
				Label: padLabelMonthDay(int(t.Month()), t.Day()),
			})
		}
		for i := range rows {
			r := &rows[i]
			if bi, ok := index[StartOfDay(r.ts)]; ok {
				b := &buckets[bi]
				b.Cost += r.cost
				b.Tokens += r.tokens
				b.Requests++
			}
		}
	}

	// ---- 明细（倒序，最多 300 条）
	detail := make([]DetailRow, 0, minInt(300, len(rows)))
	for i := len(rows) - 1; i >= 0 && len(detail) < 300; i-- {
		r := &rows[i]
		t := time.UnixMilli(r.ts).In(time.Local)
		detail = append(detail, DetailRow{
			TS:         r.ts,
			Time:       pad2(t.Hour()) + ":" + pad2(t.Minute()) + ":" + pad2(t.Second()),
			Date:       padLabelMonthDay(int(t.Month()), t.Day()),
			AppType:    r.app,
			Model:      r.model,
			Input:      r.input,
			Output:     r.output,
			CacheRead:  r.cacheRead,
			CacheWrite: r.cacheWrite,
			Tokens:     r.tokens,
			Cost:       r.cost,
			Priced:     r.priced,
			TTFTMs:     r.ttftMs,
			Speed:      r.speed,
			LatencyMs:  r.latencyMs,
			Project:    r.project,
		})
	}

	models := make([]ModelStat, 0, len(byModel))
	for _, m := range byModel {
		models = append(models, *m)
	}
	sort.Slice(models, func(i, j int) bool {
		if models[i].Cost != models[j].Cost {
			return models[i].Cost > models[j].Cost
		}
		return models[i].Model < models[j].Model
	})
	apps := make([]AppStat, 0, len(byApp))
	for _, a := range byApp {
		apps = append(apps, *a)
	}
	sort.Slice(apps, func(i, j int) bool {
		if apps[i].Cost != apps[j].Cost {
			return apps[i].Cost > apps[j].Cost
		}
		return apps[i].AppType < apps[j].AppType
	})

	unpriced := make([]string, 0, len(unpricedSet))
	for m := range unpricedSet {
		unpriced = append(unpriced, m)
	}
	sort.Strings(unpriced)

	presetName := preset
	return Snapshot{
		GeneratedAt: time.Now().UnixMilli(),
		Range: RangeInfo{
			Preset: presetName,
			Start:  win.start,
			End:    win.end,
			Bucket: win.bucket,
		},
		Summary:        summary,
		Models:         models,
		Apps:           apps,
		Buckets:        buckets,
		Detail:         detail,
		UnpricedModels: unpriced,
		Sources: Sources{
			CodexFiles:     len(codexFiles),
			ClaudeFiles:    len(claudeFiles),
			CodexRequests:  len(codexEvents),
			ClaudeRequests: len(claudeEvents),
			Rows:           len(rows),
		},
	}
}

func pad2(v int) string {
	if v < 10 {
		return "0" + string(rune('0'+v))
	}
	// v 只可能是 0..59
	return string([]byte{byte('0' + v/10), byte('0' + v%10)})
}

func padLabelMonthDay(m, d int) string {
	// Rust format!("{}/{}", month, day)：月、日不补零
	itoa := func(n int) string {
		if n == 0 {
			return "0"
		}
		var b [8]byte
		i := len(b)
		for n > 0 {
			i--
			b[i] = byte('0' + n%10)
			n /= 10
		}
		return string(b[i:])
	}
	return itoa(m) + "/" + itoa(d)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
