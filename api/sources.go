package api

// 统一 source 视图：把本机桥与 OpenAI 兼容 API 源放在同一个列表里给宿主，
// 宿主不必区分两类来源的 URL 规则；apiKey 只写不读。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/core"
)

type sourceMetaProvider interface {
	SourceMeta() (kind, label, vendor, baseurlHost, keyMask string, hasKey bool, enabled bool)
}

func sourceVendorOf(id string) string {
	switch id {
	case "doubao":
		return "豆包"
	case "loomy":
		return "讯飞"
	case "dumate":
		return "百度"
	case "trae":
		return "Trae"
	case "workbuddy":
		return "腾讯"
	}
	return ""
}

func registerSourceRoutes(mux *http.ServeMux, reg *core.Registry, mgr *openaiSourceManager) {
	// GET /api/sources：本机桥 + OpenAI 兼容源统一列表（不含密钥）
	mux.HandleFunc("GET /api/sources", func(w http.ResponseWriter, r *http.Request) {
		out := make([]map[string]any, 0)
		cools := reg.AllCooldowns()
		for _, b := range reg.Bridges() {
			id, _ := b["id"].(string)
			vendor := sourceVendorOf(id)
			kind := "bridge"
			baseurlHost, keyMask, hasKey := "", "", false
			enabled := b["enabled"] == true
			label, _ := b["label"].(string)
			if a, ok := reg.GetBridge(id); ok {
				if sm, ok := a.(sourceMetaProvider); ok {
					sk, sl, sv, sh, km, hk, en := sm.SourceMeta()
					kind, label, vendor, baseurlHost, keyMask, hasKey, enabled = sk, sl, sv, sh, km, hk, en
				}
			}
			models, _ := b["models"].(int)
			if models == 0 {
				models = len(reg.ModelsForBridge(r.Context(), id))
			}
			out = append(out, map[string]any{
				"id": id, "kind": kind, "label": label, "vendor": vendor,
				"ready": b["loggedIn"] == true, "enabled": enabled,
				"accounts": b["accounts"], "models": models,
				"cooldown":    len(cools[id]) > 0,
				"baseurlHost": baseurlHost, "hasKey": hasKey, "keyMask": keyMask,
			})
		}
		writeJSON(w, 200, map[string]any{"ok": true, "sources": out})
	})

	// POST /api/sources：创建 OpenAI 兼容源（本机桥由 hub 自身注册，不通过此接口创建）
	mux.HandleFunc("POST /api/sources", func(w http.ResponseWriter, r *http.Request) {
		const maxBody = 1 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求体过大或读取失败"})
			return
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(body, &raw) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		// 兼容 WaLingo 建议的 snake_case 字段
		alias := func(names ...string) string {
			for _, n := range names {
				if v, ok := raw[n]; ok {
					return string(v)
				}
			}
			return ""
		}
		payload := map[string]any{}
		for k, v := range raw {
			payload[k] = v
		}
		if v := alias("baseurl"); v != "" {
			payload["baseUrl"] = json.RawMessage(v)
		}
		if v := alias("apikey"); v != "" {
			payload["apiKey"] = json.RawMessage(v)
		}
		b, _ := json.Marshal(payload)
		var s adapters.OpenAICompatSource
		if json.Unmarshal(b, &s) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求字段格式不对"})
			return
		}
		s.Kind = "openai_compat"
		if err := adapters.OpenAICompatValidateSource(s); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.ID = adapters.OpenAICompatSanitizeID(s.ID, s.Label)
		s.BaseURL = strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
		for _, b := range reg.Bridges() {
			if b["id"] == s.ID {
				writeJSON(w, 409, map[string]any{"ok": false, "error": "source id 与已注册的本机桥冲突：" + s.ID})
				return
			}
		}
		list := mgr.read()
		for _, existing := range list {
			if existing.ID == s.ID {
				writeJSON(w, 409, map[string]any{"ok": false, "error": "source id 已存在：" + s.ID})
				return
			}
		}
		if len(s.Models) == 0 {
			// 静态列表为空时尝试从上游 /models 拉取一次
			discovered, derr := adapters.NewOpenAICompat(s).Models(r.Context())
			if derr != nil {
				writeJSON(w, 400, map[string]any{"ok": false, "error": "models 为空且自动拉取失败：" + derr.Error()})
				return
			}
			for _, m := range discovered {
				s.Models = append(s.Models, m.Raw)
			}
		}
		if len(s.Models) == 0 {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "models 至少一个"})
			return
		}
		list = append(list, s)
		if err := mgr.write(list); err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存 source 失败：" + err.Error()})
			return
		}
		reg.RegisterOrReplace(mgr.adapter(s))
		syncEnabledSources(reg, list)
		writeJSON(w, 200, map[string]any{"ok": true, "source": openaiSourcePublic(s)})
	})

	// PATCH /api/sources/{id}：更新 OpenAI 兼容源；空 apikey 不覆盖旧密钥
	mux.HandleFunc("PATCH /api/sources/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		list := mgr.read()
		idx := -1
		for i, s := range list {
			if s.ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "没有这个 source"})
			return
		}
		const maxBody = 1 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求体过大或读取失败"})
			return
		}
		var patch adapters.OpenAICompatSource
		if json.Unmarshal(body, &patch) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(body, &raw)
		cur := list[idx]
		if patch.Label != "" {
			cur.Label = patch.Label
		}
		if patch.Vendor != "" {
			cur.Vendor = patch.Vendor
		}
		if patch.BaseURL != "" {
			u, perr := url.Parse(strings.TrimSpace(patch.BaseURL))
			if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				writeJSON(w, 400, map[string]any{"ok": false, "error": "baseUrl 必须是 http(s) 地址"})
				return
			}
			cur.BaseURL = strings.TrimRight(strings.TrimSpace(patch.BaseURL), "/")
		}
		if patch.APIKey != "" {
			cur.APIKey = patch.APIKey
		}
		if len(patch.Models) > 0 {
			cur.Models = patch.Models
		}
		if patch.DefaultModel != "" {
			cur.DefaultModel = patch.DefaultModel
		}
		if patch.Enabled != nil {
			cur.Enabled = patch.Enabled
		}
		if patch.Capabilities != nil {
			cur.Capabilities = patch.Capabilities
		}
		if v, ok := raw["capabilities"]; ok && string(v) == "null" {
			cur.Capabilities = nil
		}
		if v, ok := raw["defaultThinkingEfforts"]; ok {
			if string(v) == "null" {
				cur.DefaultThinkingEfforts = nil
			} else {
				var efforts map[string]string
				if json.Unmarshal(v, &efforts) == nil {
					cur.DefaultThinkingEfforts = efforts
				}
			}
		}
		if patch.SupportsImages {
			cur.SupportsImages = true
		}
		if v, ok := raw["supportsImages"]; ok {
			var bv bool
			if json.Unmarshal(v, &bv) == nil {
				cur.SupportsImages = bv
			}
		}
		if len(patch.ImageModels) > 0 {
			cur.ImageModels = patch.ImageModels
		}
		if err := adapters.OpenAICompatValidateSource(cur); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		list[idx] = cur
		if err := mgr.write(list); err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存 source 失败：" + err.Error()})
			return
		}
		reg.RegisterOrReplace(mgr.adapter(cur))
		syncEnabledSources(reg, list)
		writeJSON(w, 200, map[string]any{"ok": true, "source": openaiSourcePublic(cur)})
	})

	mux.HandleFunc("DELETE /api/sources/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		list := mgr.read()
		out := make([]adapters.OpenAICompatSource, 0, len(list))
		found := false
		for _, s := range list {
			if s.ID == id {
				found = true
				continue
			}
			out = append(out, s)
		}
		if !found {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "没有这个 source"})
			return
		}
		if err := mgr.write(out); err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存 source 失败：" + err.Error()})
			return
		}
		reg.Unregister(id)
		syncEnabledSources(reg, out)
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	// POST /api/sources/{id}/test：探活（目录或最小对话），不回显密钥
	mux.HandleFunc("POST /api/sources/{id}/test", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		s, ok := findOpenAISource(mgr, id)
		if !ok {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "没有这个 source"})
			return
		}
		o := mgr.adapter(s)
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ms, err := o.Models(ctx)
		if err != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": redactForSource(err.Error(), s.APIKey)})
			return
		}
		model := s.DefaultModel
		if model == "" && len(ms) > 0 {
			model = ms[0].Raw
		}
		if model == "" {
			writeJSON(w, 200, map[string]any{"ok": false, "error": "没有可测试的模型"})
			return
		}
		msg := "目录可用（" + fmt.Sprintf("%d 个模型）", len(ms))
		_, cerr := o.Chat(ctx, adapters.ChatRequest{
			Model: model, Messages: []map[string]any{{"role": "user", "content": "ping"}},
		})
		if cerr != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": redactForSource(cerr.Error(), s.APIKey), "models": len(ms)})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "models": len(ms), "testedModel": model, "message": msg + "，对话可用"})
	})

	// POST /api/sources/discover：按 BaseURL+Key 拉取上游真实模型清单与能力（不落盘、不回显密钥）
	mux.HandleFunc("POST /api/sources/discover", func(w http.ResponseWriter, r *http.Request) {
		const maxBody = 1 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求体过大或读取失败"})
			return
		}
		var p struct {
			BaseURL string `json:"baseUrl"`
			APIKey  string `json:"apiKey"`
		}
		if json.Unmarshal(body, &p) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
		u, perr := url.Parse(base)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "baseUrl 必须是 http(s) 地址"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		metas, derr := adapters.FetchOpenAIModelMeta(ctx, base, strings.TrimSpace(p.APIKey))
		if derr != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": redactForSource(derr.Error(), p.APIKey)})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "models": metas})
	})

	// POST /api/sources/{id}/models：刷新该源的上游模型能力；源未设静态列表时同时写入清单
	mux.HandleFunc("POST /api/sources/{id}/models", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		list := mgr.read()
		idx := -1
		for i, s := range list {
			if s.ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "没有这个 source"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		cur := list[idx]
		metas, derr := adapters.FetchOpenAIModelMeta(ctx, cur.BaseURL, cur.APIKey)
		if derr != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": redactForSource(derr.Error(), cur.APIKey)})
			return
		}
		if len(cur.Models) == 0 {
			for _, m := range metas {
				cur.Models = append(cur.Models, m.ID)
			}
			list[idx] = cur
			_ = mgr.write(list)
		}
		o := mgr.adapter(cur)
		reg.RegisterOrReplace(o)
		models, merr := o.Models(ctx)
		if merr != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": merr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "models": metas, "source": openaiSourcePublic(cur),
			"bridges": reg.Bridges(), "resolved": models})
	})
}

func findOpenAISource(mgr *openaiSourceManager, id string) (adapters.OpenAICompatSource, bool) {
	for _, s := range mgr.read() {
		if s.ID == id {
			return s, true
		}
	}
	return adapters.OpenAICompatSource{}, false
}

func redactForSource(msg, key string) string {
	if key == "" || len(key) < 6 {
		return msg
	}
	return strings.ReplaceAll(msg, key, "***")
}

// syncEnabledSources 把 source 自身的 enabled 标志同步进路由白名单（enabledBridges / enabledSources 同义）。
func syncEnabledSources(reg *core.Registry, list []adapters.OpenAICompatSource) {
	pol := reg.RoutingPolicy()
	if len(pol.EnabledBridges) == 0 {
		// 白名单未启用：若有来源被显式关闭，则建立白名单（含所有已登录本机桥 + 启用的 openai 源）
		anyDisabled := false
		for _, s := range list {
			if !s.IsEnabled() {
				anyDisabled = true
				break
			}
		}
		if !anyDisabled {
			return
		}
		seen := map[string]bool{}
		for _, b := range reg.Bridges() {
			if b["loggedIn"] == true {
				if _, ok := seen[b["id"].(string)]; !ok {
					seen[b["id"].(string)] = true
					pol.EnabledBridges = append(pol.EnabledBridges, b["id"].(string))
				}
			}
		}
		for _, s := range list {
			if s.IsEnabled() && !seen[s.ID] {
				seen[s.ID] = true
				pol.EnabledBridges = append(pol.EnabledBridges, s.ID)
			}
		}
	} else {
		set := map[string]bool{}
		for _, id := range pol.EnabledBridges {
			set[id] = true
		}
		for _, s := range list {
			if s.IsEnabled() {
				if !set[s.ID] {
					set[s.ID] = true
					pol.EnabledBridges = append(pol.EnabledBridges, s.ID)
				}
			} else {
				delete(set, s.ID)
			}
		}
		pol.EnabledBridges = nil
		for id := range set {
			pol.EnabledBridges = append(pol.EnabledBridges, id)
		}
	}
	_ = reg.SetRoutingPolicy(pol)
}
