package adapters

// 豆包进程内会话统计（DSH StatsView 的轻量版）：请求数、错误数、token 估算累计、
// 总耗时、最近一次耗时与平均 completion TPS。仅内存，不持久化，不保存任何内容/凭据。

import (
	"encoding/json"
	"time"
)

type doubaoStats struct {
	StartedAt        int64
	Requests         int64
	Errors           int64
	PromptTokens     int64
	CompletionTokens int64
	TotalDurationMs  int64
	LastDurationMs   int64
	LastUsedAt       int64
}

func (d *DoubaoNative) recordChat(duration time.Duration, out []byte, err error) {
	var usage struct {
		Usage struct {
			PromptTokens     float64 `json:"prompt_tokens"`
			CompletionTokens float64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if len(out) > 0 {
		_ = json.Unmarshal(out, &usage)
	}
	now := time.Now()
	d.statsMu.Lock()
	defer d.statsMu.Unlock()
	if d.stats.StartedAt == 0 {
		d.stats.StartedAt = now.Unix()
	}
	d.stats.Requests++
	if err != nil {
		d.stats.Errors++
	}
	ms := duration.Milliseconds()
	d.stats.LastDurationMs = ms
	d.stats.TotalDurationMs += ms
	d.stats.LastUsedAt = now.Unix()
	if usage.Usage.PromptTokens > 0 {
		d.stats.PromptTokens += int64(usage.Usage.PromptTokens)
	}
	if usage.Usage.CompletionTokens > 0 {
		d.stats.CompletionTokens += int64(usage.Usage.CompletionTokens)
	}
}

// Stats 实现 adapters.StatsProvider。
func (d *DoubaoNative) Stats() map[string]any {
	d.statsMu.Lock()
	s := d.stats
	d.statsMu.Unlock()
	avgTPS := 0.0
	if s.TotalDurationMs > 0 {
		avgTPS = float64(s.CompletionTokens) / (float64(s.TotalDurationMs) / 1000.0)
	}
	return map[string]any{
		"startedAt":        s.StartedAt,
		"requests":         s.Requests,
		"errors":           s.Errors,
		"promptTokens":     s.PromptTokens,
		"completionTokens": s.CompletionTokens,
		"totalTokens":      s.PromptTokens + s.CompletionTokens,
		"totalDurationMs":  s.TotalDurationMs,
		"lastDurationMs":   s.LastDurationMs,
		"lastUsedAt":       s.LastUsedAt,
		"avgTps":           avgTPS,
		"estimatedTokens":  true,
	}
}
