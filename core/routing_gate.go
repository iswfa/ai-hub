package core

import "fmt"

// GateLimitError 表示宿主下发的闸门满了（全局或单桥并发上限），API 层映射为 429 + Retry-After。
type GateLimitError struct {
	Scope        string // global / bridge
	Bridge       string
	RetryAfterMs int64
	Message      string
}

func (e *GateLimitError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("路由闸门已满（%s），请 %.1f 秒后重试", e.Scope, float64(e.RetryAfterMs)/1000)
}
