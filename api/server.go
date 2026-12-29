// Package api 暴露组件的 HTTP 契约。宿主（WaLingo / Go+WebView2 应用）只认这一层。
package api

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/core"
)

//go:embed all:web
var webFS embed.FS

// Server 组装路由。shutdown 为 nil 时不提供 /api/shutdown。
func Server(reg *core.Registry, scan *core.Scan, shutdown func(), dataDir string) http.Handler {
	mux := http.NewServeMux()
	auto := newAutomation(reg, dataDir)
	auto.start(context.Background())
	reg.LoadRoutingPolicy(dataDir)
	registerRoutingRoutes(mux, reg)
	registerCooldownRoutes(mux, reg)
	sourceMgr := registerOpenAISourceRoutes(mux, reg, dataDir)
	registerSourceRoutes(mux, reg, sourceMgr)
	registerAccountSettingsRoutes(mux, reg)

	// ---- 管理面（宿主 UI 用）----
	// /health 兼容 doubao2api 的返回面：宿主（WaLingo server.js）读 ready/accounts/warnings
	// 桥优先级顺序（前台排序）：读写与持久化
	// 某桥的账号明细（卡内展开多号用）
	mux.HandleFunc("GET /api/bridges/{id}/accounts", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		accounts := reg.ListAccounts(id)
		cools := reg.AccountCooldowns(id)
		for _, acc := range accounts {
			aid, _ := acc["id"].(string)
			if st, ok := accountCooldownFor(cools, aid); ok {
				acc["cooldownRemainingMs"] = st.RemainingMs
				acc["retryAtMs"] = st.RetryAtMs
				if st.Code != "" {
					acc["cooldownCode"] = st.Code
				}
				if st.Source != "" {
					acc["cooldownSource"] = st.Source
				}
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": id, "accounts": accounts, "cooldowns": cools})
	})

	// 账号转移（批量导出/导入，仅支持实现了 AccountExporter/AccountImporter 的桥，目前是 trae）。
	// 导出文件与 DSH 插件同格式（JSON 数组，含 token）；响应就是数组本身，可直接存成文件。
	mux.HandleFunc("POST /api/bridges/{id}/accounts/export", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var p struct {
			IDs []string `json:"ids"`
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if strings.TrimSpace(string(body)) != "" {
			if json.Unmarshal(body, &p) != nil {
				writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
				return
			}
		}
		if len(p.IDs) == 0 {
			for _, part := range strings.Split(r.URL.Query().Get("ids"), ",") {
				if s := strings.TrimSpace(part); s != "" {
					p.IDs = append(p.IDs, s)
				}
			}
		}
		recs, err := reg.ExportAccounts(id, p.IDs)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, recs)
	})
	mux.HandleFunc("POST /api/bridges/{id}/accounts/import", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		const maxImport = 1 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, maxImport+1))
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "读请求失败"})
			return
		}
		if len(body) > maxImport {
			writeJSON(w, 413, map[string]any{"ok": false, "error": "账号文件太大（上限 1MB）"})
			return
		}
		res, err := reg.ImportAccounts(id, body)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "result": res})
	})

	// 号级排序（某桥内部账号顺序）
	mux.HandleFunc("POST /api/bridges/{id}/order", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var p struct {
			Order []string `json:"order"`
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "bad json"})
			return
		}
		ok := reg.SetAccountOrder(id, p.Order)
		writeJSON(w, 200, map[string]any{"ok": ok})
	})

	mux.HandleFunc("GET /api/order", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "order": reg.Order()})
	})
	mux.HandleFunc("POST /api/order", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Order []string `json:"order"`
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "bad json"})
			return
		}
		reg.SetOrder(p.Order)
		// 落盘到 data 目录（路径由宿主传入）
		if dataDir != "" {
			if b, e := json.MarshalIndent(map[string]any{"order": p.Order}, "", "  "); e == nil {
				_ = os.WriteFile(filepath.Join(dataDir, "bridge-order.json"), b, 0o644)
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true, "order": reg.Order()})
	})

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ready, accounts := 0, 0
		bres := reg.Bridges()
		blist := make([]map[string]any, 0, len(bres))
		for _, b := range bres {
			if b["loggedIn"] == true {
				ready++
				if a, ok := b["accounts"].(int); ok {
					accounts += a
				}
			}
			blist = append(blist, map[string]any{
				"id": b["id"], "label": b["label"], "hint": b["hint"],
				"loggedIn": b["loggedIn"] == true, "accounts": b["accounts"],
				"message": b["message"],
			})
		}
		writeJSON(w, 200, map[string]any{
			"ok": true, "service": "walingo-ai-hub",
			"ready": ready, "accounts": accounts, "warnings": []any{},
			"bridges": blist,
		})
	})
	mux.HandleFunc("GET /api/bridges", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "bridges": reg.Bridges()})
	})
	mux.HandleFunc("POST /api/bridges/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := reg.Start(r.Context(), id); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "bridges": reg.Bridges()})
	})
	mux.HandleFunc("POST /api/bridges/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := reg.Stop(id); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "bridges": reg.Bridges()})
	})
	mux.HandleFunc("POST /api/bridges/{id}/login", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		guide, err := reg.Login(r.Context(), id)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "guide": guide, "bridges": reg.Bridges()})
	})

	// 提交账号密码（仅支持此能力的桥；用于 session 过期后自动续期）
	mux.HandleFunc("POST /api/bridges/{id}/credentials", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var body struct {
			Phone    string `json:"phone"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		if err := reg.SetCredentials(r.Context(), id, body.Phone, body.Password); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "bridges": reg.Bridges()})
	})

	// ---- 扫描窗口：给用户一段时间逐个打开客户端，hub 反复尝试自动抓 ----
	mux.HandleFunc("POST /api/scan/start", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Seconds int `json:"seconds"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		scan.Start(body.Seconds)
		writeJSON(w, 200, map[string]any{"ok": true, "scan": scan.Status()})
	})
	mux.HandleFunc("GET /api/scan/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "scan": scan.Status()})
	})
	mux.HandleFunc("POST /api/scan/stop", func(w http.ResponseWriter, r *http.Request) {
		scan.Stop()
		writeJSON(w, 200, map[string]any{"ok": true, "scan": scan.Status()})
	})

	// ---- 额度与签到 ----
	mux.HandleFunc("GET /api/bridges/{id}/quota", func(w http.ResponseWriter, r *http.Request) {
		q, err := reg.Quota(r.Context(), r.PathValue("id"))
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "quota": q})
	})
	mux.HandleFunc("POST /api/bridges/{id}/checkin", func(w http.ResponseWriter, r *http.Request) {
		res, err := reg.Checkin(r.Context(), r.PathValue("id"))
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "result": res})
	})
	mux.HandleFunc("POST /api/checkin/all", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "results": reg.CheckinAll(r.Context())})
	})

	// ---- 按账号的积分 / 签到 / 抽奖（照 DSH 插件的逐账号能力）----
	mux.HandleFunc("GET /api/bridges/{id}/accounts/quotas", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		items, err := reg.AccountQuotas(r.Context(), id)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": id, "accounts": items})
	})
	mux.HandleFunc("GET /api/bridges/{id}/accounts/{aid}/quota", func(w http.ResponseWriter, r *http.Request) {
		aid := r.PathValue("aid")
		q, err := reg.QuotaAccount(r.Context(), r.PathValue("id"), aid)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "quota": q})
	})
	mux.HandleFunc("POST /api/bridges/{id}/accounts/checkin", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		results, err := reg.CheckinAllAccounts(r.Context(), id)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": id, "results": results})
	})
	mux.HandleFunc("POST /api/bridges/{id}/accounts/{aid}/checkin", func(w http.ResponseWriter, r *http.Request) {
		aid := r.PathValue("aid")
		res, err := reg.CheckinAccount(r.Context(), r.PathValue("id"), aid)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "result": res})
	})
	mux.HandleFunc("POST /api/checkin/accounts/all", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "results": reg.CheckinAllAccountsEverywhere(r.Context())})
	})
	mux.HandleFunc("POST /api/bridges/{id}/draw", func(w http.ResponseWriter, r *http.Request) {
		res, err := reg.Draw(r.Context(), r.PathValue("id"))
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "result": res})
	})
	mux.HandleFunc("POST /api/bridges/{id}/accounts/{aid}/draw", func(w http.ResponseWriter, r *http.Request) {
		aid := r.PathValue("aid")
		res, err := reg.DrawAccount(r.Context(), r.PathValue("id"), aid)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "result": res})
	})
	mux.HandleFunc("GET /api/bridges/{id}/accounts/{aid}/points", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		res, err := reg.PointsAccount(r.Context(), r.PathValue("id"), r.PathValue("aid"), adapters.PointsQuery{
			From: q.Get("from"), To: q.Get("to"), Page: page, Limit: limit,
		})
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "points": res})
	})
	mux.HandleFunc("POST /api/bridges/{id}/accounts/{aid}/active", func(w http.ResponseWriter, r *http.Request) {
		if err := reg.SetActiveAccount(r.PathValue("id"), r.PathValue("aid")); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	// ---- 桥设置（目前只有豆包实现：toolEmulation/enabledModelIds/projectId/projectName）----
	mux.HandleFunc("GET /api/bridges/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		settings, err := reg.BridgeSettings(id)
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "bridge": id, "settings": settings})
	})
	mux.HandleFunc("POST /api/bridges/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var patch map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&patch); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		settings, err := reg.UpdateBridgeSettings(id, patch)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "bridge": id, "settings": settings})
	})
	mux.HandleFunc("GET /api/bridges/{id}/stats", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		stats, err := reg.BridgeStats(id)
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "bridge": id, "stats": stats})
	})

	// ---- 自动签到 / 自动抽奖（默认关闭，宿主开关）----
	mux.HandleFunc("GET /api/automation", func(w http.ResponseWriter, r *http.Request) {
		cfg, st := auto.snapshot()
		writeJSON(w, 200, map[string]any{"ok": true, "config": cfg, "state": st})
	})
	mux.HandleFunc("POST /api/automation", func(w http.ResponseWriter, r *http.Request) {
		var patch struct {
			Checkin *AutomationTask `json:"checkin"`
			Draw    *AutomationTask `json:"draw"`
		}
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		cfg, st, err := auto.update(patch)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "config": cfg, "state": st})
	})
	mux.HandleFunc("POST /api/automation/run", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Task string `json:"task"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
			return
		}
		res, err := auto.runNow(r.Context(), p.Task)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "task": p.Task, "results": res})
	})

	// ---- 模型面（任何 OpenAI 客户端都能用）----
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		ms := reg.Models(r.Context())
		labels := map[string]string{}
		for _, b := range reg.Bridges() {
			if id, _ := b["id"].(string); id != "" {
				if lb, _ := b["label"].(string); lb != "" {
					labels[id] = lb
				}
			}
		}
		// 兼容 WaLingo：它读 m.doubao.name / m.doubao.context；并补归属桥名 bridgeLabel
		for _, m := range ms {
			name, _ := m["label"].(string)
			if name == "" {
				name, _ = m["raw"].(string)
			}
			ctx, _ := m["contextWindow"].(int)
			// 用户自选预算优先：接入方读 doubao.context 拿到就是生效值。
			if b, ok := m["contextBudget"].(int); ok && b > 0 {
				ctx = b
			}
			m["doubao"] = map[string]any{"name": name, "context": ctx}
			if bid, _ := m["bridge"].(string); bid != "" && labels[bid] != "" {
				m["bridgeLabel"] = labels[bid]
			}
		}
		/* 按用户排的桥顺序重排模型（前台 order 决定默认桥/默认模型） */
		order := reg.Order()
		if len(order) > 0 {
			sort.SliceStable(ms, func(i, j int) bool {
				bi, _ := ms[i]["bridge"].(string)
				bj, _ := ms[j]["bridge"].(string)
				ii, iok := indexOfStr(order, bi)
				jj, jok := indexOfStr(order, bj)
				if !iok {
					ii = 999
				}
				if !jok {
					jj = 999
				}
				return ii < jj
			})
		}
		writeJSON(w, 200, map[string]any{"object": "list", "data": ms})
	})

	// /v1/credits：宿主用它判断"登录态是否还有效"（查询额度、不生成内容、不烧额度）
	mux.HandleFunc("GET /v1/credits", func(w http.ResponseWriter, r *http.Request) {
		res := map[string]any{}
		bridges := reg.Bridges()
		var mu sync.Mutex
		var wg sync.WaitGroup
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		for _, b := range bridges {
			id, _ := b["id"].(string)
			if id == "" || b["loggedIn"] != true {
				continue
			}
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				q, err := reg.Quota(ctx, id)
				if err != nil {
					return
				}
				mu.Lock()
				res[id] = q
				mu.Unlock()
			}(id)
		}
		wg.Wait()
		anyOK := len(res) > 0
		if !anyOK {
			writeJSON(w, 502, map[string]any{"ok": false, "error": "没有可查询额度的桥"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "credits": res})
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		// 媒体请求带 base64 图片/文件，不能再按旧的 8MB 截断；单张图上限见 /v1/models 的 media 声明。
		const maxChatBody = 64 << 20
		startedChat := time.Now()
		requestID := newAPIRequestID()
		w.Header().Set("X-Request-Id", requestID)
		body, err := io.ReadAll(io.LimitReader(r.Body, maxChatBody+1))
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "读请求失败", "type": "invalid_request_error"}})
			logMediaRequest(requestID, "", "", false, "", adapters.NewMediaReceipt(requestID), "parse", "invalid_request_error", "读请求失败", time.Since(startedChat))
			return
		}
		if len(body) > maxChatBody {
			msg := "请求体太大（媒体请求上限 64MB，请压缩图片或减少媒体数量）"
			writeJSON(w, 413, map[string]any{"error": map[string]any{
				"code": "media_too_large", "message": msg, "type": "invalid_request_error",
				"media": adapters.NewMediaReceipt(requestID),
			}})
			logMediaRequest(requestID, "", "", false, "", adapters.NewMediaReceipt(requestID), "parse", "media_too_large", msg, time.Since(startedChat))
			return
		}
		var req adapters.ChatRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, 400, map[string]any{"error": map[string]any{
				"code": "invalid_media_part", "message": "请求不是合法 JSON", "type": "invalid_request_error",
				"media": adapters.NewMediaReceipt(requestID),
			}})
			logMediaRequest(requestID, "", "", false, "", adapters.NewMediaReceipt(requestID), "parse", "invalid_media_part", "请求不是合法 JSON", time.Since(startedChat))
			return
		}
		out, receipt, err := reg.ChatWithMedia(r.Context(), req, requestID)
		bridge := modelBridgePrefix(req.Model)
		if err != nil {
			var ambig *core.AmbiguousModelError
			if errors.As(err, &ambig) {
				writeJSON(w, 400, map[string]any{"error": map[string]any{
					"code": "ambiguous_model", "message": ambig.Error(),
					"type": "invalid_request_error", "candidates": ambig.Candidates,
				}})
				return
			}
			var ge *core.GateLimitError
			if errors.As(err, &ge) {
				writeGateLimitResponse(w, ge)
				logMediaRequest(requestID, bridge, req.Model, req.Stream, req.MediaPolicy, receipt, "gate", "hub_gate_saturated", ge.Error(), time.Since(startedChat))
				return
			}
			var me *adapters.MediaError
			if errors.As(err, &me) {
				status := me.HTTPStatus
				if status == 0 {
					if me.Type == "upstream_error" {
						status = 502
					} else {
						status = 400
					}
				}
				if me.Adapter != "" {
					bridge = me.Adapter
				}
				resp := mediaErrorResponse(me, receipt)
				if errObj, ok := resp["error"].(map[string]any); ok {
					applyCooldownToError(w, errObj, reg, bridge)
				}
				writeJSON(w, status, resp)
				logMediaRequest(requestID, bridge, req.Model, req.Stream, req.MediaPolicy, receipt, me.Stage, me.Code, me.Message, time.Since(startedChat))
				return
			}
			fallbackErr := map[string]any{"message": err.Error(), "type": "upstream_error"}
			applyCooldownToError(w, fallbackErr, reg, bridge)
			writeJSON(w, 502, map[string]any{"error": fallbackErr})
			logMediaRequest(requestID, bridge, req.Model, req.Stream, req.MediaPolicy, receipt, "provider", "upstream_error", err.Error(), time.Since(startedChat))
			return
		}
		elapsed := time.Since(startedChat)
		w.Header().Set("X-Hub-Duration-Ms", strconv.FormatInt(elapsed.Milliseconds(), 10))
		var parsedUsage struct {
			Usage struct {
				CompletionTokens float64 `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(out, &parsedUsage) == nil && parsedUsage.Usage.CompletionTokens > 0 && elapsed > 0 {
			tps := parsedUsage.Usage.CompletionTokens / elapsed.Seconds()
			w.Header().Set("X-Hub-Tokens-Per-Second", strconv.FormatFloat(tps, 'f', 1, 64))
		}
		out = injectMediaReceipt(out, receipt)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.Write(out)
		logMediaRequest(requestID, bridge, req.Model, req.Stream, req.MediaPolicy, receipt, "", "", "", elapsed)
	})

	// OpenAI 兼容生图端点（对齐 DSH doubao-plus 的 /v1/images/generations；目前只有豆包支持）。
	mux.HandleFunc("POST /v1/images/generations", func(w http.ResponseWriter, r *http.Request) {
		const maxImageBody = 4 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, maxImageBody+1))
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "读请求失败", "type": "invalid_request_error"}})
			return
		}
		if len(body) > maxImageBody {
			writeJSON(w, 413, map[string]any{"error": map[string]any{"message": "请求体太大", "type": "invalid_request_error"}})
			return
		}
		var req adapters.ImageRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "请求不是合法 JSON", "type": "invalid_request_error"}})
			return
		}
		if strings.TrimSpace(req.Prompt) == "" {
			writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "prompt 不能为空", "type": "invalid_request_error"}})
			return
		}
		out, err := reg.GenerateImage(r.Context(), req)
		if err != nil {
			writeJSON(w, 502, map[string]any{"error": map[string]any{"message": err.Error(), "type": "upstream_error"}})
			return
		}
		writeJSON(w, 200, out)
	})

	// ---- UI（照抄 AI 面板样式的前端）----
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServer(http.FS(sub)))

	// ---- 优雅关停：宿主退出前调它，桥才会被停干净 ----
	if shutdown != nil {
		mux.HandleFunc("POST /api/shutdown", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]any{"ok": true})
			go shutdown()
		})
	}

	return withCORS(mux)
}

// withCORS 允许宿主前端（可能不同 origin）调本地接口；只监听 127.0.0.1，所以放开本地即可。
func withCORS(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Expose-Headers", "X-Hub-Duration-Ms, X-Hub-Tokens-Per-Second")
		origin := r.Header.Get("Origin")
		if origin != "" && (strings.HasPrefix(origin, "http://127.0.0.1") || strings.HasPrefix(origin, "http://localhost") || strings.HasPrefix(origin, "file://")) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func indexOfStr(a []string, s string) (int, bool) {
	for i, x := range a {
		if x == s {
			return i, true
		}
	}
	return 0, false
}
