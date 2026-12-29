package api

// 把桥内部的账号/模型冷却状态透出给宿主与 OpenAI 兼容调用方：
//   - GET /api/cooldowns（全部桥）与 GET /api/bridges/{id}/cooldowns（单个桥）；
//   - GET /api/bridges/{id}/accounts 的每行附冷却字段；
//   - /v1/chat/completions 出错时带 Retry-After / X-Hub-* 响应头与 error 对象字段。
// 只暴露错误码、来源和恢复时间，不含凭据或上游原文。

import (
	"math"
	"net/http"
	"strings"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/core"
)

func registerCooldownRoutes(mux *http.ServeMux, reg *core.Registry) {
	mux.HandleFunc("GET /api/cooldowns", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "cooldowns": reg.AllCooldowns()})
	})
	mux.HandleFunc("GET /api/bridges/{id}/cooldowns", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		writeJSON(w, 200, map[string]any{"ok": true, "id": id, "cooldowns": reg.AccountCooldowns(id)})
	})
}

// accountCooldownFor 找某账号 id 对应的冷却（精确匹配，或 "<账号id>|<模型>" 前缀匹配取最长剩余）。
func accountCooldownFor(states map[string]adapters.CooldownState, accountID string) (adapters.CooldownState, bool) {
	if len(states) == 0 || accountID == "" {
		return adapters.CooldownState{}, false
	}
	best, found := states[accountID], false
	for k, st := range states {
		if !st.Active {
			continue
		}
		if k == accountID || strings.HasPrefix(k, accountID+"|") {
			if !found || st.RemainingMs > best.RemainingMs {
				best, found = st, true
			}
		}
	}
	return best, found
}

// applyCooldownToError 在错误响应上附冷却信息（响应头 + error 对象字段），让调用方能主动退避。
func applyCooldownToError(w http.ResponseWriter, errObj map[string]any, reg *core.Registry, bridge string) {
	if reg == nil || bridge == "" || errObj == nil {
		return
	}
	key, st := adapters.BestCooldown(reg.AccountCooldowns(bridge))
	if !st.Active {
		return
	}
	sec := int(math.Ceil(float64(st.RemainingMs) / 1000.0))
	if sec < 1 {
		sec = 1
	}
	w.Header().Set("Retry-After", itoa(int64(sec)))
	w.Header().Set("X-Hub-Retry-After-Ms", itoa(st.RemainingMs))
	w.Header().Set("X-Hub-Retry-At-Ms", itoa(st.RetryAtMs))
	if st.Code != "" {
		w.Header().Set("X-Hub-Cooldown-Code", st.Code)
	}
	if st.Source != "" {
		w.Header().Set("X-Hub-Cooldown-Source", st.Source)
	}
	if key != "" {
		w.Header().Set("X-Hub-Cooldown-Key", key)
	}
	errObj["retry_after_ms"] = st.RemainingMs
	errObj["retry_after_seconds"] = sec
	errObj["retry_at_ms"] = st.RetryAtMs
	if st.Code != "" {
		errObj["cooldown_code"] = st.Code
	}
	if st.Source != "" {
		errObj["cooldown_source"] = st.Source
	}
	if key != "" {
		errObj["cooldown_key"] = key
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
