package api

// 账号级模型/识图模型设置接口：
// GET/POST /api/bridges/{id}/accounts/{aid}/settings
// 空列表 = 继承桥级/上游默认；非空 = 只允许列出的模型；保存后立即生效并持久化。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/core"
)

func registerAccountSettingsRoutes(mux *http.ServeMux, reg *core.Registry) {
	mux.HandleFunc("GET /api/bridges/{id}/accounts/{aid}/settings", func(w http.ResponseWriter, r *http.Request) {
		id, aid := r.PathValue("id"), r.PathValue("aid")
		if _, ok := accountExists(reg, id, aid); !ok {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "没有这个账号"})
			return
		}
		st := reg.AccountSettings().Get(id, aid)
		writeJSON(w, 200, map[string]any{"ok": true, "bridge": id, "account": aid, "settings": st})
	})
	mux.HandleFunc("POST /api/bridges/{id}/accounts/{aid}/settings", func(w http.ResponseWriter, r *http.Request) {
		id, aid := r.PathValue("id"), r.PathValue("aid")
		acc, ok := accountExists(reg, id, aid)
		if !ok {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "没有这个账号"})
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
		if err != nil || len(body) > 256<<10 {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求体过大或读取失败"})
			return
		}
		var req struct {
			EnabledModelIDs []string `json:"enabledModelIds"`
			ImageModelIDs   []string `json:"imageModelIds"`
			// 兼容 PATCH 语义：只传其中一个字段时另一个不动
			Partial bool `json:"-"`
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(body, &raw) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		cur := reg.AccountSettings().Get(id, aid)
		req.EnabledModelIDs, req.ImageModelIDs = cur.EnabledModelIDs, cur.ImageModelIDs
		if v, ok := raw["enabledModelIds"]; ok {
			if json.Unmarshal(v, &req.EnabledModelIDs) != nil {
				writeJSON(w, 400, map[string]any{"ok": false, "error": "enabledModelIds 必须是字符串数组"})
				return
			}
		}
		if v, ok := raw["imageModelIds"]; ok {
			if json.Unmarshal(v, &req.ImageModelIDs) != nil {
				writeJSON(w, 400, map[string]any{"ok": false, "error": "imageModelIds 必须是字符串数组"})
				return
			}
		}
		// 校验未知模型 id（明确报错，不静默忽略）
		known := map[string]bool{}
		for _, m := range reg.ModelsForBridge(r.Context(), id) {
			known[strings.ToLower(m.Raw)] = true
			known[strings.ToLower(m.ID)] = true
		}
		if len(known) > 0 {
			check := func(list []string) string {
				for _, x := range list {
					x = strings.TrimSpace(x)
					if x == "" {
						continue
					}
					rawID := x
					if i := strings.IndexByte(x, '/'); i >= 0 {
						rawID = x[i+1:]
					}
					if !known[strings.ToLower(x)] && !known[strings.ToLower(rawID)] {
						return x
					}
				}
				return ""
			}
			if bad := check(req.EnabledModelIDs); bad != "" {
				writeJSON(w, 400, map[string]any{"ok": false, "error": "未知模型 id：" + bad})
				return
			}
			if bad := check(req.ImageModelIDs); bad != "" {
				writeJSON(w, 400, map[string]any{"ok": false, "error": "未知识图模型 id：" + bad})
				return
			}
		}
		// 账号级 imageModelIds 必须是 enabledModelIds 的子集（或后者为空=继承）
		if len(req.EnabledModelIDs) > 0 && len(req.ImageModelIDs) > 0 {
			allowed := map[string]bool{}
			for _, x := range req.EnabledModelIDs {
				allowed[strings.ToLower(lastSegment(x))] = true
			}
			for _, x := range req.ImageModelIDs {
				if !allowed[strings.ToLower(lastSegment(x))] {
					writeJSON(w, 400, map[string]any{"ok": false, "error": "识图模型 " + x + " 不在该账号的 enabledModelIds 中"})
					return
				}
			}
		}
		st := adapters.AccountModelSettings{
			EnabledModelIDs: normalizeModelIDs(req.EnabledModelIDs),
			ImageModelIDs:   normalizeModelIDs(req.ImageModelIDs),
		}
		if err := reg.AccountSettings().Set(id, aid, st); err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存账号设置失败：" + err.Error()})
			return
		}
		_ = acc
		writeJSON(w, 200, map[string]any{"ok": true, "bridge": id, "account": aid, "settings": st})
	})
}

func accountExists(reg *core.Registry, bridgeID, accountID string) (map[string]any, bool) {
	for _, acc := range reg.ListAccounts(bridgeID) {
		id, _ := acc["id"].(string)
		name, _ := acc["name"].(string)
		if strings.EqualFold(id, accountID) || (name != "" && strings.EqualFold(name, accountID)) {
			return acc, true
		}
	}
	return nil, false
}

func lastSegment(s string) string {
	if i := strings.IndexByte(s, '/'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func normalizeModelIDs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, x := range in {
		x = strings.TrimSpace(x)
		if x == "" || seen[x] {
			continue
		}
		seen[x] = true
		out = append(out, x)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var _ = fmt.Sprint
