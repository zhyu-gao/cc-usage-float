package scanner

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	sameFlushSlackMs = int64(100)
	headBytes        = 512
)

// ParsedFile 是单个 Codex rollout 文件的解析结果。
type ParsedFile struct {
	Path     string
	ThreadID *string
	ParentID *string
	Events   []Event
}

// nextLine 流式读取下一行（单行长度不受 64KB 限制；短行零拷贝直接引用 bufio 缓冲，长行才拼接复用缓冲）。
// 返回 ok=false 表示无数据可读；当最后一行无换行符时返回 (line, true, io.EOF)。
func nextLine(r *bufio.Reader, buf *[]byte) (line string, ok bool, err error) {
	*buf = (*buf)[:0]
	for {
		part, rerr := r.ReadSlice('\n')
		if errors.Is(rerr, bufio.ErrBufferFull) {
			*buf = append(*buf, part...)
			continue
		}
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return "", false, rerr
		}
		if len(*buf) == 0 {
			end := len(part)
			for end > 0 && (part[end-1] == '\n' || part[end-1] == '\r') {
				end--
			}
			return string(part[:end]), true, rerr
		}
		*buf = append(*buf, part...)
		return trimLineEnd(*buf), true, rerr
	}
}

// ---------------------------------------------------------------- 指纹与计数

var counterKeys = [...]string{
	"input_tokens",
	"cached_input_tokens",
	"cache_read_input_tokens",
	"output_tokens",
	"reasoning_output_tokens",
	"total_tokens",
}

func counterKeysPresent(obj map[string]any) bool {
	if obj == nil {
		return false
	}
	for _, k := range counterKeys {
		if _, ok := obj[k]; ok {
			return true
		}
	}
	return false
}

func parseCumulative(v any) (Usage, bool) {
	obj, ok := asMap(v)
	if !ok || !counterKeysPresent(obj) {
		return Usage{}, false
	}
	var cached int64
	if _, exists := obj["cached_input_tokens"]; exists {
		cached = numAt(obj, "cached_input_tokens")
	} else {
		cached = numAt(obj, "cache_read_input_tokens")
	}
	return Usage{
		Input:      numAt(obj, "input_tokens"),
		Cached:     cached,
		CacheWrite: numAt(obj, "cache_write_input_tokens"),
		Output:     numAt(obj, "output_tokens"),
	}, true
}

func countersSig(v any) (string, bool) {
	obj, ok := asMap(v)
	if !ok {
		return "", false
	}
	cached := numAt(obj, "cached_input_tokens")
	if cached == 0 {
		cached = numAt(obj, "cache_read_input_tokens")
	}
	return fmt.Sprintf("%d/%d/%d", numAt(obj, "input_tokens"), cached, numAt(obj, "output_tokens")), true
}

func parseTokenSignature(info map[string]any) (string, bool) {
	total, hasTotal := countersSig(info["total_token_usage"])
	last, hasLast := countersSig(info["last_token_usage"])
	if !hasTotal && !hasLast {
		return "", false
	}
	if !hasTotal {
		total = "-"
	}
	if !hasLast {
		last = "-"
	}
	return total + "|" + last, true
}

func isZeroUsage(c Usage) bool {
	return c.Input == 0 && c.Cached == 0 && c.CacheWrite == 0 && c.Output == 0
}

func computeDelta(prev *Usage, cur Usage) Usage {
	if prev == nil {
		return cur
	}
	subMax0 := func(a, b int64) int64 {
		d := a - b
		if d < 0 {
			return 0
		}
		return d
	}
	return Usage{
		Input:      subMax0(cur.Input, prev.Input),
		Cached:     subMax0(cur.Cached, prev.Cached),
		CacheWrite: subMax0(cur.CacheWrite, prev.CacheWrite),
		Output:     subMax0(cur.Output, prev.Output),
	}
}

func updateHighWater(hw *Usage, cur Usage) {
	if cur.Input > hw.Input {
		hw.Input = cur.Input
	}
	if cur.Cached > hw.Cached {
		hw.Cached = cur.Cached
	}
	if cur.CacheWrite > hw.CacheWrite {
		hw.CacheWrite = cur.CacheWrite
	}
	if cur.Output > hw.Output {
		hw.Output = cur.Output
	}
}

// ---------------------------------------------------------------- 行分类与计时推算

func headField(seg, key string) (string, bool) {
	marker := `"` + key + `":"`
	at := strings.Index(seg, marker)
	if at < 0 {
		return "", false
	}
	rest := seg[at+len(marker):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

type lineKindType int

const (
	lkBoundary lineKindType = iota
	lkToolOutput
	lkModelOutput
	lkTurnReset
	lkUsageRecord
	lkOutputItemStarted
)

type classifiedLine struct {
	ms      int64
	kind    lineKindType
	started int64
}

func classifyLine(line string) (classifiedLine, bool) {
	head := truncateHead(line, headBytes)
	envelope, payload := head, ""
	if idx := strings.Index(head, `"payload":{`); idx >= 0 {
		envelope = head[:idx]
		payload = head[idx:]
	}
	ty, ok := headField(envelope, "type")
	if !ok {
		return classifiedLine{}, false
	}

	var kind lineKindType
	var started int64

	switch ty {
	case "turn_context":
		kind = lkBoundary
	case "token_usage_record":
		kind = lkUsageRecord
	case "response_item":
		itemType, ok := headField(payload, "type")
		if !ok {
			return classifiedLine{}, false
		}
		if itemType == "message" {
			role, _ := headField(payload, "role")
			if role == "assistant" {
				kind = lkModelOutput
			} else {
				kind = lkBoundary
			}
		} else if itemType == "reasoning" || strings.HasSuffix(itemType, "_call") {
			kind = lkModelOutput
		} else if strings.HasSuffix(itemType, "_output") {
			kind = lkToolOutput
		} else {
			return classifiedLine{}, false
		}
	case "event_msg":
		sub, ok := headField(payload, "type")
		if !ok {
			return classifiedLine{}, false
		}
		if sub == "task_started" || sub == "turn_aborted" {
			kind = lkTurnReset
		} else if sub == "item_completed" {
			itemAt := strings.Index(payload, `"item":{`)
			if itemAt < 0 {
				return classifiedLine{}, false
			}
			itemType, ok := headField(payload[itemAt:], "type")
			if !ok || (itemType != "Reasoning" && itemType != "AgentMessage") {
				return classifiedLine{}, false
			}
			v, ok := decodeObject(line)
			if !ok {
				return classifiedLine{}, false
			}
			p, ok := asMap(v["payload"])
			if !ok {
				return classifiedLine{}, false
			}
			started, ok = asI64(p["started_at_ms"])
			if !ok {
				return classifiedLine{}, false
			}
			kind = lkOutputItemStarted
		} else {
			return classifiedLine{}, false
		}
	default:
		return classifiedLine{}, false
	}

	tsStr, ok := headField(envelope, "timestamp")
	if !ok {
		return classifiedLine{}, false
	}
	ms, ok := ParseTSMs(tsStr)
	if !ok {
		return classifiedLine{}, false
	}
	return classifiedLine{ms: ms, kind: kind, started: started}, true
}

type requestTimer struct {
	lastBoundaryMs               optInt
	lastTokenCountMs             optInt
	requestStartMs               optInt
	lastModelOutputMs            optInt
	toolOutputAfterModelOutputMs optInt
	usageRecordMs                optInt
	usageRecordUsage             Usage
	usageRecordOk                bool
	firstOutputMs                optInt
}

func (t *requestTimer) observe(line string) {
	cl, ok := classifyLine(line)
	if !ok {
		return
	}
	ms := cl.ms
	switch cl.kind {
	case lkBoundary:
		t.lastBoundaryMs = maxOptInt(t.lastBoundaryMs, someInt(ms))
	case lkToolOutput:
		t.lastBoundaryMs = maxOptInt(t.lastBoundaryMs, someInt(ms))
		if t.lastModelOutputMs.ok {
			t.toolOutputAfterModelOutputMs = someInt(ms)
		}
	case lkModelOutput:
		// 旧布局会把上一次响应的输出项补写在它的 token_count 之后，忽略
		if !t.requestStartMs.ok && t.lastTokenCountMs.ok && ms-t.lastTokenCountMs.v <= sameFlushSlackMs {
			return
		}
		if !t.requestStartMs.ok {
			t.requestStartMs = t.lastBoundaryMs
		}
		t.lastModelOutputMs = someInt(ms)
		t.toolOutputAfterModelOutputMs = optInt{}
	case lkUsageRecord:
		t.usageRecordOk = false
		t.usageRecordMs = optInt{}
		if v, ok := decodeObject(line); ok {
			if p, ok := asMap(v["payload"]); ok {
				if u, ok := parseCumulative(p["usage"]); ok {
					t.usageRecordMs = someInt(ms)
					t.usageRecordUsage = u
					t.usageRecordOk = true
				}
			}
		}
	case lkTurnReset:
		t.lastBoundaryMs = maxOptInt(t.lastBoundaryMs, someInt(ms))
		t.requestStartMs = optInt{}
		t.lastModelOutputMs = optInt{}
		t.toolOutputAfterModelOutputMs = optInt{}
		t.firstOutputMs = optInt{}
	case lkOutputItemStarted:
		if !t.firstOutputMs.ok || cl.started < t.firstOutputMs.v {
			t.firstOutputMs = someInt(cl.started)
		}
	}
}

func (t *requestTimer) finishRequest(tokenCountMS optInt, last *Usage) *Timing {
	startMS := t.requestStartMs
	if !startMS.ok {
		startMS = t.lastBoundaryMs
	}
	firstOutputMS := t.firstOutputMs

	recordEndMS := optInt{}
	if t.usageRecordOk {
		matches := last == nil || (t.usageRecordUsage.Input == last.Input && t.usageRecordUsage.Cached == last.Cached && t.usageRecordUsage.Output == last.Output)
		if matches {
			recordEndMS = t.usageRecordMs
		}
	}

	waitedForTools := false
	if t.toolOutputAfterModelOutputMs.ok {
		if tokenCountMS.ok {
			waitedForTools = tokenCountMS.v-t.toolOutputAfterModelOutputMs.v <= sameFlushSlackMs
		} else {
			waitedForTools = true
		}
	}

	endMS := recordEndMS
	if !endMS.ok {
		if waitedForTools {
			endMS = t.lastModelOutputMs
		} else {
			endMS = tokenCountMS
		}
	}

	t.lastBoundaryMs = maxOptInt(t.lastBoundaryMs, tokenCountMS)
	t.lastTokenCountMs = tokenCountMS
	t.requestStartMs = optInt{}
	t.lastModelOutputMs = optInt{}
	t.toolOutputAfterModelOutputMs = optInt{}
	t.usageRecordOk = false
	t.usageRecordMs = optInt{}
	t.firstOutputMs = optInt{}

	if !startMS.ok || !endMS.ok {
		return nil
	}
	latencyMs := endMS.v - startMS.v
	if latencyMs <= 0 || latencyMs > 6*3600*1000 {
		return nil
	}
	var ttftPtr *int64
	if firstOutputMS.ok {
		ttft := firstOutputMS.v - startMS.v
		if ttft > 0 && ttft <= latencyMs {
			v := ttft
			ttftPtr = &v
		}
	}
	return &Timing{LatencyMs: latencyMs, FirstTokenMs: ttftPtr}
}

// ---------------------------------------------------------------- 单文件解析

type pendingUsage struct {
	usage Usage
	ts    optInt
	model string
	ok    bool
}

func ParseCodexFile(path string) (*ParsedFile, bool) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64*1024)
	buf := make([]byte, 0, 64*1024)

	events := make([]Event, 0, 64)
	recordEvents := make([]Event, 0)

	model := ""
	var highWater *Usage
	prevSig := ""
	hasPrevSig := false
	sigBySource := make(map[string]string)
	var pending pendingUsage
	var threadID, parentID *string
	metaSeen := false
	timer := &requestTimer{}

lineLoop:
	for {
		line, ok, rerr := nextLine(reader, &buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, false
		}
		if !ok {
			break
		}
		if len(line) >= 8 {
			timer.observe(line)

			// 短路预过滤，避免对超大工具输出/正文行做多轮全串扫描
			if strings.Contains(line, `"event_msg"`) {
				if !strings.Contains(line, `"token_count"`) && !strings.Contains(line, `"thread_settings_applied"`) {
					continue lineLoop
				}
			} else if !strings.Contains(line, `"turn_context"`) && !strings.Contains(line, `"session_meta"`) && !strings.Contains(line, `"token_usage_record"`) {
				continue lineLoop
			}

			{
				if value, ok := decodeObject(line); ok {
					ty, _ := asString(value["type"])
					switch ty {
					case "session_meta":
						if !metaSeen {
							metaSeen = true
							payload, _ := asMap(value["payload"])
							// id / thread_id / threadId 链式存在性查找后再取字符串
							tidRaw, _ := firstExisting(payload, "id", "thread_id", "threadId")
							if s, ok := asString(tidRaw); ok {
								threadID = &s
							}
							var forkedFrom, spawnedFrom string
							var hasForked, hasSpawned bool
							if s, ok := asString(payload["forked_from_id"]); ok {
								forkedFrom, hasForked = s, true
							}
							if src, ok := asMap(payload["source"]); ok {
								if sub, ok := asMap(src["subagent"]); ok {
									if sp, ok := asMap(sub["thread_spawn"]); ok {
										if s, ok := asString(sp["parent_thread_id"]); ok {
											spawnedFrom, hasSpawned = s, true
										}
									}
								}
							}
							switch {
							case hasForked && hasSpawned && forkedFrom != spawnedFrom:
								parentID = nil
							case hasForked:
								s := forkedFrom
								parentID = &s
							case hasSpawned:
								s := spawnedFrom
								parentID = &s
							default:
								parentID = nil
							}
						}
					case "turn_context":
						payload, _ := asMap(value["payload"])
						var mStr string
						var found bool
						if s, ok := asString(payload["model"]); ok {
							mStr, found = s, true
						} else if info, ok := asMap(payload["info"]); ok {
							if s, ok := asString(info["model"]); ok {
								mStr, found = s, true
							}
						}
						if found && strings.TrimSpace(mStr) != "" {
							model = NormalizeModel(mStr)
						}
					case "event_msg":
						payload, ok := asMap(value["payload"])
						if !ok {
							continue lineLoop
						}
						sub, _ := asString(payload["type"])
						if sub == "thread_settings_applied" {
							if ts, ok := asMap(payload["thread_settings"]); ok {
								if m, ok := asString(ts["model"]); ok && strings.TrimSpace(m) != "" {
									model = NormalizeModel(m)
								}
							}
							continue lineLoop
						}
						if sub != "token_count" {
							continue lineLoop
						}
						info, ok := asMap(payload["info"])
						if !ok {
							continue lineLoop
						}
						signature, ok := parseTokenSignature(info)
						if !ok {
							continue lineLoop
						}
						// model -> model_name -> payload.model：按 key 存在性链取首个，再转字符串
						infoModelRaw, foundInfoModel := firstExisting(info, "model", "model_name")
						if !foundInfoModel {
							infoModelRaw = payload["model"]
						}
						if m, ok := asString(infoModelRaw); ok && strings.TrimSpace(m) != "" {
							model = NormalizeModel(m)
						}

						total, hasTotal := parseCumulative(info["total_token_usage"])
						last, hasLast := parseCumulative(info["last_token_usage"])

						if pending.ok {
							pu := pending
							pending = pendingUsage{}
							covered := hasLast && last.Input == pu.usage.Input && last.Cached == pu.usage.Cached && last.Output == pu.usage.Output
							if !covered && hasLast && isZeroUsage(last) && !isZeroUsage(pu.usage) {
								var tsPtr *int64
								if pu.ts.ok {
									v := pu.ts.v
									tsPtr = &v
								}
								recordEvents = append(recordEvents, Event{
									Sig:   fmt.Sprintf("rec:%d/%d/%d", pu.usage.Input, pu.usage.Cached, pu.usage.Output),
									Delta: pu.usage,
									Model: pu.model,
									TS:    tsPtr,
								})
							}
						}

						if !hasTotal && !hasLast {
							continue lineLoop
						}

						source := ""
						if rl, ok := asMap(payload["rate_limits"]); ok {
							if s, ok := asString(rl["limit_id"]); ok {
								source = s
							}
						}
						sigSrc, hasSigSrc := sigBySource[source]
						duplicate := hasTotal && ((hasSigSrc && sigSrc == signature) || (hasPrevSig && prevSig == signature))
						if hasTotal {
							sigBySource[source] = signature
						}
						prevSig = signature
						hasPrevSig = true

						var delta Usage
						switch {
						case duplicate:
							delta = Usage{}
						case hasLast:
							delta = last
						case hasTotal:
							delta = computeDelta(highWater, total)
						default:
							delta = Usage{}
						}
						if hasTotal {
							if highWater == nil {
								hw := total
								highWater = &hw
							} else {
								updateHighWater(highWater, total)
							}
						}

						if delta.Cached > delta.Input {
							delta.Cached = delta.Input
						}
						if delta.CacheWrite > delta.Input-delta.Cached {
							delta.CacheWrite = delta.Input - delta.Cached
						}

						zero := isZeroUsage(delta)
						var tsPtr *int64
						tsOpt := optInt{}
						if tsStr, ok := asString(value["timestamp"]); ok {
							if ms, ok := ParseTSMs(tsStr); ok {
								tsOpt = someInt(ms)
								v := ms
								tsPtr = &v
							}
						}
						var timing *Timing
						if !zero {
							timing = timer.finishRequest(tsOpt, func() *Usage {
								if hasLast {
									l := last
									return &l
								}
								return nil
							}())
							events = append(events, Event{
								Sig:    signature,
								Delta:  delta,
								Model:  model,
								TS:     tsPtr,
								Timing: timing,
							})
						}
					case "token_usage_record":
						payload, ok := asMap(value["payload"])
						if !ok {
							continue lineLoop
						}
						usage, ok := parseCumulative(payload["usage"])
						if !ok || isZeroUsage(usage) {
							continue lineLoop
						}
						pending = pendingUsage{usage: usage, model: model, ok: true}
						if tsStr, ok := asString(value["timestamp"]); ok {
							if ms, ok := ParseTSMs(tsStr); ok {
								pending.ts = someInt(ms)
							}
						}
					}
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
	}

	events = append(events, recordEvents...)
	return &ParsedFile{
		Path:     path,
		ThreadID: threadID,
		ParentID: parentID,
		Events:   events,
	}, true
}

// ---------------------------------------------------------------- fork 重放剔除

func matchingReplayPrefix(child []Event, parentSigs []string) int {
	offset := 0
	matched := 0
	for _, ev := range child {
		found := -1
		for j := offset; j < len(parentSigs); j++ {
			if parentSigs[j] == ev.Sig {
				found = j
				break
			}
		}
		if found < 0 {
			break
		}
		offset = found + 1
		matched++
	}
	return matched
}

// ResolveForkedEvents 按 fork 关系剔除子会话重放父会话的历史事件前缀。
func ResolveForkedEvents(parsed []ParsedFile) []Event {
	byThread := make(map[string]int)
	for i, p := range parsed {
		if p.ThreadID != nil {
			key := strings.ToLower(*p.ThreadID)
			if _, exists := byThread[key]; !exists {
				byThread[key] = i
			}
		}
	}

	resolved := make(map[int][]Event)
	resolving := make(map[int]bool)

	var resolve func(i int) []Event
	resolve = func(i int) []Event {
		if v, ok := resolved[i]; ok {
			return v
		}
		if resolving[i] {
			return append([]Event(nil), parsed[i].Events...)
		}
		resolving[i] = true

		events := append([]Event(nil), parsed[i].Events...)
		if parsed[i].ParentID != nil {
			if pi, ok := byThread[strings.ToLower(*parsed[i].ParentID)]; ok && pi != i {
				parentEvents := resolve(pi)
				parentSigs := make([]string, len(parentEvents))
				for j, e := range parentEvents {
					parentSigs[j] = e.Sig
				}
				prefix := matchingReplayPrefix(events, parentSigs)
				if prefix > 0 {
					events = events[prefix:]
				}
			}
		}
		delete(resolving, i)
		resolved[i] = events
		return events
	}

	all := make([]Event, 0)
	for i := range parsed {
		all = append(all, resolve(i)...)
	}
	return all
}
