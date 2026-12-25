package adapters

import (
	"testing"
)

// TestTraeDecryptLocal 只读验证：能解出本机真实 Trae 登录态（无安装则跳过）。
func TestTraeDecryptLocal(t *testing.T) {
	creds := traeReadCredentials()
	if len(creds) == 0 {
		t.Skip("本机没有 Trae 登录态，跳过")
	}
	for _, c := range creds {
		if c.AccessToken == "" {
			t.Fatalf("解出的凭据 token 为空: edition=%s", c.Edition)
		}
		t.Logf("edition=%s region=%q user=%q name=%q host=%q tokenLen=%d expiresAtMs=%d",
			c.Edition, c.UserRegion, c.UserID, c.AccountName, c.Host, len(c.AccessToken), c.ExpiresAtMs)
	}
	// CN 应排在最前
	if traeRegionRank(creds[0]) != 0 {
		t.Logf("警告：首个凭据不是 CN（rank=%d）", traeRegionRank(creds[0]))
	}
}
