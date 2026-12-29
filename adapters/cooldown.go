package adapters

// 冷却状态统一出口：把各桥内部已有的限流/风控冷却（原本只用于自己内部跳过账号）
// 暴露给宿主与调用方，便于调用 hub 的组件主动退避、换模型或排队，而不是盲目重试。

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// CooldownState 一条冷却记录（不含凭据/token，只包含错误码、来源与恢复时间）。
type CooldownState struct {
	Active      bool   `json:"active"`
	Code        string `json:"code,omitempty"`
	Source      string `json:"source,omitempty"`
	RemainingMs int64  `json:"remainingMs"`
	RetryAtMs   int64  `json:"retryAtMs"`
}

// CooldownProvider 可选接口：返回当前所有处于冷却中的条目。
// key 形如 "trae-0"（账号）或 "搭子账号|模型" / "Loomy会话|路径"（账号+模型）。
type CooldownProvider interface {
	Cooldowns() map[string]CooldownState
}

var traeCooldownCodeRe = regexp.MustCompile(`\b(?:code["':=\s]+)?(4011|4017|3004|4008|1005|1001|HTTP_429|429)\b`)

var traeResetStampRe = regexp.MustCompile(`(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2}):(\d{2})\s*UTC\s*([+-])(\d{1,2})(?::?(\d{2}))?`)
var traeResetZHRe = regexp.MustCompile(`将在?\s*` + traeResetStampRe.String() + `[\s\S]*?重置`)
var traeResetENRe = regexp.MustCompile(`(?i)(?:reset|resets|refresh|refreshes|renew|renews)\s+(?:at|on)\s+` + traeResetStampRe.String())

// traeUpstreamResetAt 从 Trae 上游限流/额度消息里解析明确给出的重置时间（epoch ms）；
// 没有可解析时间就返回 0，由本地指数退避兜底，绝不编造恢复时间。
func traeUpstreamResetAt(msg string) int64 {
	if strings.TrimSpace(msg) == "" {
		return 0
	}
	m := traeResetZHRe.FindStringSubmatch(msg)
	if m == nil {
		m = traeResetENRe.FindStringSubmatch(msg)
	}
	if m == nil {
		return 0
	}
	// 前缀组：m[0]=整体，ZH 的 "将" 不是捕获组；捕获组从 m[1] 起。
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	second, _ := strconv.Atoi(m[6])
	sign := m[7]
	offH, _ := strconv.Atoi(m[8])
	offM := 0
	if m[9] != "" {
		offM, _ = strconv.Atoi(m[9])
	}
	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59 || offH > 14 || offM > 59 {
		return 0
	}
	utc := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	if utc.Year() != year || int(utc.Month()) != month || utc.Day() != day || utc.Hour() != hour || utc.Minute() != minute {
		return 0
	}
	off := offH*60 + offM
	if sign == "-" {
		off = -off
	}
	return utc.UnixMilli() - int64(off)*60*1000
}

// traeCooldownCode 从错误文本里只抽取上游错误码，不把整条可能带敏感信息的文本透出。
func traeCooldownCode(msg string) string {
	if m := traeCooldownCodeRe.FindStringSubmatch(msg); len(m) > 1 {
		return m[1]
	}
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "rate limit") || strings.Contains(lower, "access_rejected"):
		return "rate_limited"
	case strings.Contains(lower, "quota"):
		return "out_of_credit"
	case strings.Contains(lower, "401") || strings.Contains(lower, "unauthorized"):
		return "auth"
	}
	return "upstream_error"
}

func cooldownFromUntil(until time.Time, code, source string) CooldownState {
	rem := time.Until(until).Milliseconds()
	if rem <= 0 {
		return CooldownState{}
	}
	return CooldownState{
		Active: true, Code: code, Source: source,
		RemainingMs: rem, RetryAtMs: until.UnixMilli(),
	}
}

func (t *Trae) Cooldowns() map[string]CooldownState {
	t.poolMu.Lock()
	defer t.poolMu.Unlock()
	if len(t.pool) == 0 {
		return nil
	}
	out := make(map[string]CooldownState, len(t.pool))
	for idx, e := range t.pool {
		until := traePoolRetryAt(e)
		source := e.source
		if source == "" {
			source = "local-exponential-backoff"
		}
		st := cooldownFromUntil(until, traeCooldownCode(e.lastErr), source)
		if st.Active {
			out[fmt.Sprintf("trae-%d", idx)] = st
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (d *DoubaoNative) Cooldowns() map[string]CooldownState {
	d.coolMu.Lock()
	defer d.coolMu.Unlock()
	if len(d.cool) == 0 {
		return nil
	}
	out := make(map[string]CooldownState, len(d.cool))
	for id, c := range d.cool {
		st := cooldownFromUntil(c.until, c.code, "local-backoff")
		if st.Active {
			out[id] = st
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (d *Dumate) Cooldowns() map[string]CooldownState {
	d.coolMu.Lock()
	defer d.coolMu.Unlock()
	if len(d.cool) == 0 {
		return nil
	}
	out := make(map[string]CooldownState, len(d.cool))
	for key, c := range d.cool {
		st := cooldownFromUntil(c.until, c.code, "retry-after-or-local")
		if st.Active {
			out[strings.ReplaceAll(key, "\x00", "|")] = st
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (l *Loomy) Cooldowns() map[string]CooldownState {
	l.coolMu.Lock()
	defer l.coolMu.Unlock()
	if len(l.cool) == 0 {
		return nil
	}
	out := make(map[string]CooldownState, len(l.cool))
	for key, c := range l.cool {
		st := cooldownFromUntil(c.until, c.code, "retry-after-or-local")
		if st.Active {
			out[strings.ReplaceAll(key, "\x00", "|")] = st
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// BestCooldown 从一组冷却记录里挑剩余时间最长的一条（用于 /v1/chat/completions 的错误响应）。
func BestCooldown(states map[string]CooldownState) (string, CooldownState) {
	bestKey, best := "", CooldownState{}
	for k, st := range states {
		if st.Active && st.RemainingMs > best.RemainingMs {
			bestKey, best = k, st
		}
	}
	return bestKey, best
}
