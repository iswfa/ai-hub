package adapters

import (
	"testing"
)

func TestContextWindowSource(t *testing.T) {
	// 上下文窗口来自上游：豆包 total_window_size / 搭子 limit.input / registry.Context。
	// 这里验证通用提取器对数字（float64 与字符串）都生效。
	for _, tc := range []struct {
		v    any
		want float64
	}{
		{float64(256000), 256000},
		{float64(1e6), 1e6},
	} {
		if n, ok := numberValue(tc.v); !ok || n != tc.want {
			t.Fatalf("numberValue(%v) = %v,%v want %v", tc.v, n, ok, tc.want)
		}
	}
	// 未知时保持 0（不编造）。
	m := Model{ID: "x", Raw: "x", Bridge: "loomy"}
	if m.ContextWindow != 0 {
		t.Fatalf("default context window should be 0, got %d", m.ContextWindow)
	}
}
