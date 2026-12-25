package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 可选能力：不是每个桥都有，注册表按类型断言探测。
// 有就抄、没有就明确显示"这个桥不支持"，不做假界面。

// QuotaProvider 能查额度/积分。
type QuotaProvider interface {
	// Quota 返回人话字段，键名尽量统一：
	//   balance（可用）、daily（每日赠送）、total（合计）、raw（原始对象）
	Quota(ctx context.Context) (map[string]any, error)
}

// CheckinProvider 能执行每日签到（幂等：已签到要能识别出来）。
type CheckinProvider interface {
	// Checkin 执行（或查询）今日签到。返回：
	//   {"state":"done"|"already"|"failed", "message":"...", "rewards":{...}}
	Checkin(ctx context.Context) (map[string]any, error)
}

// AccountQuotaProvider 能按号池里的单个账号查额度（有号池的桥实现它）。
// accountID 用 ListAccounts() 返回的 id。
type AccountQuotaProvider interface {
	QuotaAccount(ctx context.Context, accountID string) (map[string]any, error)
}

// AccountCheckinProvider 能按号池里的单个账号签到。
type AccountCheckinProvider interface {
	CheckinAccount(ctx context.Context, accountID string) (map[string]any, error)
}

// DrawProvider 能执行每日抽奖（搭子）。与签到相互独立；返回：
//
//	{"state":"done"|"already"|"skipped"|"unconfirmed"|"login_required"|"failed",
//	 "message":"...", "points":N, "prize":"..."}
type DrawProvider interface {
	DrawAccount(ctx context.Context, accountID string) (map[string]any, error)
}

// PointsQuery 是积分流水的查询参数（日期 YYYY-MM-DD，空 = 默认近 30 天）。
type PointsQuery struct {
	From  string
	To    string
	Page  int
	Limit int
}

// AccountPointsProvider 能按账号查积分流水（搭子 DSH 插件同款近 30 天明细）。
type AccountPointsProvider interface {
	PointsAccount(ctx context.Context, accountID string, q PointsQuery) (map[string]any, error)
}

// ActiveAccountSetter 能手动切换某个桥的"当前活跃账号"（切号）。
type ActiveAccountSetter interface {
	SetActiveAccount(accountID string) error
}

// numberValue 把 JSON 里的数字（float64 / 字符串 / json.Number）转成 float64。
func numberValue(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// numberPtr 同 numberValue，但缺失时返回 nil（把"没有"和"0 倍率"区分开）。
func numberPtr(v any) *float64 {
	if f, ok := numberValue(v); ok {
		return &f
	}
	return nil
}

// multiplierNameRe 匹配模型名里的倍率写法，如 "GLM-5.2（x0.79）" / "Model (x1.00)"。
var multiplierNameRe = regexp.MustCompile(`[（(]\s*[xX×]\s*(\d+(?:\.\d+)?)\s*[)）]`)

// multiplierFromText 从模型名里解析倍率；没有写就返回 nil（不编造）。
func multiplierFromText(name string) *float64 {
	m := multiplierNameRe.FindStringSubmatch(name)
	if len(m) != 2 {
		return nil
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil || f < 0 {
		return nil
	}
	return &f
}

// parseMultiplierValue 兼容数字与上游字符串写法（"x0.29" / "x0.29 credits" / 名称里的 "（x0.8）"）。
func parseMultiplierValue(v any) *float64 {
	if p := numberPtr(v); p != nil {
		return p
	}
	s, ok := v.(string)
	if !ok {
		return nil
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	t := strings.ToLower(s)
	t = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(t, "x"), "×"))
	t = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(t, "credits"), "credit"))
	if f, err := strconv.ParseFloat(t, 64); err == nil {
		return &f
	}
	return multiplierFromText(s)
}

var rateTextRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*x`)

// multiplierFromRateText 从客户端菜单 tag_list 文案里取倍率数值（例："限时优惠 0.05x" → 0.05）。
func multiplierFromRateText(text string) *float64 {
	m := rateTextRe.FindStringSubmatch(text)
	if len(m) != 2 {
		return nil
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil || f < 0 {
		return nil
	}
	return &f
}

// formatWaitDuration 把等待时间写成「N 秒 / N 分钟 / N 小时 M 分钟」。
func formatWaitDuration(d time.Duration) string {
	sec := int64(d / time.Second)
	if sec < 1 {
		sec = 1
	}
	if sec < 60 {
		return strconv.FormatInt(sec, 10) + " 秒"
	}
	min := (sec + 59) / 60
	if min < 60 {
		return strconv.FormatInt(min, 10) + " 分钟"
	}
	h, m := min/60, min%60
	if m == 0 {
		return strconv.FormatInt(h, 10) + " 小时"
	}
	return strconv.FormatInt(h, 10) + " 小时 " + strconv.FormatInt(m, 10) + " 分钟"
}

// jsonErrorCode 从上游 4xx body 里取 error.code（取不到返回空）。
func jsonErrorCode(body []byte) string {
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	if e, ok := doc["error"].(map[string]any); ok {
		if c, ok := e["code"].(string); ok {
			return strings.TrimSpace(c)
		}
	}
	return ""
}

// retryAfterMsFromHeader 取限流恢复时间（毫秒）：优先 Guard-Retry-After-Ms，其次 Retry-After 秒。
func retryAfterMsFromHeader(h http.Header) int64 {
	if h == nil {
		return 0
	}
	if v := strings.TrimSpace(h.Get("Guard-Retry-After-Ms")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return int64(f * 1000)
		}
	}
	return 0
}
