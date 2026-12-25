package adapters

import (
	"context"
	"testing"
	"time"
)

// 端到端：解密 → 换 token → gateway 真对话。
func TestDumateChat(t *testing.T) {
	d := NewDumate("")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if ok, msg := d.AutoCapture(ctx); !ok {
		t.Fatalf("登录态失败：%s", msg)
	}
	out, err := d.Chat(ctx, ChatRequest{
		Model:    "dm-auto-model/text.L0",
		Messages: []map[string]any{{"role": "user", "content": "只回答两个字：收到"}},
	})
	if err != nil {
		t.Fatalf("对话失败：%v", err)
	}
	s := string(out)
	if len(s) > 300 {
		s = s[:300]
	}
	t.Logf("搭子回复：%s", s)
}
