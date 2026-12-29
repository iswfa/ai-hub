package core

import "fmt"

// AmbiguousModelError 表示裸模型名在多个 source 里都有，必须显式带 sourceId/ 前缀。
type AmbiguousModelError struct {
	Model      string
	Candidates []string
}

func (e *AmbiguousModelError) Error() string {
	return fmt.Sprintf("模型 %q 在多个 source 中重复，请显式指定 sourceId/%s；候选：%v", e.Model, e.Model, e.Candidates)
}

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
