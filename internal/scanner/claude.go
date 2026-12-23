package scanner

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ParseClaudeFile 解析 Claude Code 会话日志：每条带 usage 的 assistant 消息为一次请求，
// 按 message.id（缺失时退 uuid / 时间戳组合）去重，并区分 1 小时缓存写入。
func ParseClaudeFile(path string) []Event {
	file, err := os.Open(path)
	if err != nil {
		return []Event{}
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64*1024)
	buf := make([]byte, 0, 64*1024)
	events := make([]Event, 0)
	seen := make(map[string]struct{})

	for {
		line, ok, rerr := nextLine(reader, &buf)
		if !ok {
			break
		}
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			break
		}
		if len(line) >= 10 && strings.Contains(line, `"usage"`) {
			if v, ok := decodeObject(line); ok {
				if ty, _ := asString(v["type"]); ty == "assistant" {
					if msg, ok := asMap(v["message"]); ok {
						if u, ok := asMap(msg["usage"]); ok {
							model, _ := asString(msg["model"])
							if model != "<synthetic>" {
								input := numAt(u, "input_tokens")
								output := numAt(u, "output_tokens")
								cacheRead := numAt(u, "cache_read_input_tokens")
								cacheWrite := numAt(u, "cache_creation_input_tokens")
								if input+output+cacheRead+cacheWrite != 0 {
									timestamp, _ := asString(v["timestamp"])
									dedupeKey := ""
									if id, ok := asString(msg["id"]); ok {
										dedupeKey = id
									} else if id, ok := asString(v["uuid"]); ok {
										dedupeKey = id
									} else {
										dedupeKey = fmt.Sprintf("%s:%d:%d", timestamp, input, output)
									}
									if _, exists := seen[dedupeKey]; !exists {
										seen[dedupeKey] = struct{}{}
										oneHour := int64(0)
										if cc, ok := asMap(u["cache_creation"]); ok {
											oneHour = numI64(cc, "ephemeral_1h_input_tokens")
										}
										if oneHour > cacheWrite {
											oneHour = cacheWrite
										}
										var tsPtr *int64
										if ms, ok := ParseTSMs(timestamp); ok {
											tsPtr = &ms
										}
										var projectPtr *string
										if cwd, ok := asString(v["cwd"]); ok {
											projectPtr = &cwd
										}
										events = append(events, Event{
											Sig: dedupeKey,
											Delta: Usage{
												Input:      input,
												Cached:     cacheRead,
												CacheWrite: cacheWrite,
												Output:     output,
											},
											CacheWrite1h: oneHour,
											Model:        NormalizeModel(model),
											TS:           tsPtr,
											Project:      projectPtr,
										})
									}
								}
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
	return events
}
