package adapters

import (
	"context"
	"testing"
	"time"
)

// 验证照着 signer.py 实现的签名能被账号服务接受（getPuKey 无副作用）。
func TestLoomySignature(t *testing.T) {
	c := newLoomyAccountClient(newLoomyIdentity())
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	pukey, rcode, err := c.getPublicKey(ctx)
	if err != nil {
		t.Fatalf("getPuKey 失败（签名可能不对）：%v", err)
	}
	if len(pukey) < 100 {
		t.Fatalf("公钥长度异常：%d", len(pukey))
	}
	t.Logf("签名验证通过：公钥 %d 字符，rcode=%s", len(pukey), rcode)

	// 顺手验证 RSA 加密能跑通（用真公钥加密一个假密码）
	enc, err := loomyRSAEncrypt(pukey, "test-password-123")
	if err != nil {
		t.Fatalf("RSA 加密失败：%v", err)
	}
	t.Logf("RSA 加密通过：密文 %d 字符", len(enc))
}
