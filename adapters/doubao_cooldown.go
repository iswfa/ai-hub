package adapters

// 豆包 429 / 风控（710022004）的本地账号冷却：与 Dumate/Loomy 的冷却同一个思路，
// 但保留豆包自己的错误码语义。DSH 的风险熔断是浏览器链路的；这里只做 hub 桌面端链路
// 真正需要的"别再重复打同一风控账号"，不引入浏览器身份/relay。

import (
	"errors"
	"strings"
	"time"

	"walingo-ai-hub/doubaolib/doubao"
)

type doubaoCooldown struct {
	until time.Time
	code  string
}

const (
	doubaoRiskCooldown = time.Hour
	doubaoRateCooldown = 5 * time.Minute
)

func doubaoErrorCooldown(err error) (time.Duration, string, bool) {
	if err == nil {
		return 0, "", false
	}
	var de *doubao.Error
	if errors.As(err, &de) && de.Code == 710022004 {
		return doubaoRiskCooldown, "710022004", true
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "710022004") {
		return doubaoRiskCooldown, "710022004", true
	}
	if strings.Contains(msg, "429") || strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many requests") || strings.Contains(msg, "限流") {
		return doubaoRateCooldown, "HTTP_429", true
	}
	return 0, "", false
}

func (d *DoubaoNative) cooldownRemaining(accountID string) (time.Duration, string) {
	if accountID == "" {
		return 0, ""
	}
	d.coolMu.Lock()
	defer d.coolMu.Unlock()
	if d.cool == nil {
		return 0, ""
	}
	c, ok := d.cool[accountID]
	if !ok {
		return 0, ""
	}
	if rem := time.Until(c.until); rem > 0 {
		return rem, c.code
	}
	delete(d.cool, accountID)
	return 0, ""
}

func (d *DoubaoNative) noteCooldown(accountID, code string, dur time.Duration) {
	if accountID == "" || dur <= 0 {
		return
	}
	d.coolMu.Lock()
	if d.cool == nil {
		d.cool = map[string]doubaoCooldown{}
	}
	d.cool[accountID] = doubaoCooldown{until: time.Now().Add(dur), code: code}
	d.coolMu.Unlock()
}

func (d *DoubaoNative) clearCooldown(accountID string) {
	d.coolMu.Lock()
	delete(d.cool, accountID)
	d.coolMu.Unlock()
}
