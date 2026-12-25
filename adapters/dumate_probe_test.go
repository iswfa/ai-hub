package adapters

import (
	"context"
	"testing"
	"time"
)

// 验证照抄 dumate2api 的 AES-GCM 解密 + token 换取链路。
func TestDumateDecryptAndToken(t *testing.T) {
	cookie, name, err := dumateCookieFromClient()
	if err != nil {
		t.Fatalf("读本机登录态失败：%v", err)
	}
	t.Logf("Cookie 解密成功：%d 字符，账号 %q", len(cookie), name)

	d := NewDumate("")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if ok, msg := d.AutoCapture(ctx); !ok {
		t.Fatalf("换 token 失败：%s", msg)
	}
	d.mu.RLock()
	tokLen := len(d.token)
	d.mu.RUnlock()
	t.Logf("换 token 成功：token %d 字符（照抄 web-pool.js 的 token/get）", tokLen)
}
