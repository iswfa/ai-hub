package api

// 宿主可编排的路由/闸门契约（v1）——给未来任意宿主、任意新桥一套统一声明。
// 设计要点：
//   - 不写死桥列表：GET /api/routing 的 bridges 是运行时发现的能力集合；
//   - 不写死并发阈值：所有闸门默认 0（不限），由宿主按用户规模下发；
//   - 只声明 hub 真正强制的语义：global/per_bridge 闸门、enabled 白名单、rotation 模式、
//     排序（/api/order、/api/bridges/{id}/order）、冷却查询；账号级并发归各桥自管；
//   - 未知桥 id 一律 400，防止宿主拼错桥名却静默失效。

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"walingo-ai-hub/core"
)

func registerRoutingRoutes(mux *http.ServeMux, reg *core.Registry) {
	mux.HandleFunc("GET /api/routing", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, routingDeclaration(reg))
	})
	mux.HandleFunc("GET /api/routing/capabilities", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "schemaVersion": 1, "capabilities": routingCapabilities(reg)})
	})
	mux.HandleFunc("PUT /api/routing", func(w http.ResponseWriter, r *http.Request) {
		updateRouting(w, r, reg, "")
	})
	mux.HandleFunc("PATCH /api/routing", func(w http.ResponseWriter, r *http.Request) {
		updateRouting(w, r, reg, "")
	})
	mux.HandleFunc("GET /api/routing/enabled", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"ok": true, "enabledBridges": reg.RoutingPolicy().EnabledBridges,
			"enabledSources": reg.RoutingPolicy().EnabledBridges,
		})
	})
	mux.HandleFunc("PUT /api/routing/enabled", func(w http.ResponseWriter, r *http.Request) {
		updateRouting(w, r, reg, "enabled")
	})
	mux.HandleFunc("GET /api/routing/rotation", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "rotation": reg.RoutingPolicy().Rotation})
	})
	mux.HandleFunc("PUT /api/routing/rotation", func(w http.ResponseWriter, r *http.Request) {
		updateRouting(w, r, reg, "rotation")
	})
	mux.HandleFunc("GET /api/routing/gates", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "gates": reg.RoutingPolicy().Gates, "inFlight": reg.SchedulerStats()})
	})
	mux.HandleFunc("PUT /api/routing/gates", func(w http.ResponseWriter, r *http.Request) {
		updateRouting(w, r, reg, "gates")
	})
}

func updateRouting(w http.ResponseWriter, r *http.Request, reg *core.Registry, section string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "读请求失败"})
		return
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求不是合法 JSON"})
		return
	}
	pol := reg.RoutingPolicy()
	if section == "" && len(raw) == 0 {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "空策略：至少给一个字段"})
		return
	}
	applySection := func(name string) {
		v, ok := raw[name]
		if !ok {
			return
		}
		switch name {
		case "enabledBridges":
			var list []string
			if string(v) == "null" || string(v) == "" {
				list = nil
			} else if json.Unmarshal(v, &list) != nil {
				panic(badField("enabledBridges 必须是字符串数组或 null"))
			}
			pol.EnabledBridges = list
		case "enabledSources": // enabledBridges 的别名（语义扩大为"所有 source id"）
			var list []string
			if string(v) == "null" || string(v) == "" {
				list = nil
			} else if json.Unmarshal(v, &list) != nil {
				panic(badField("enabledSources 必须是字符串数组或 null"))
			}
			pol.EnabledBridges = list
		case "rotation":
			var fields map[string]json.RawMessage
			if json.Unmarshal(v, &fields) != nil {
				panic(badField("rotation 必须是对象"))
			}
			for k, fv := range fields {
				switch k {
				case "mode":
					var s string
					if json.Unmarshal(fv, &s) != nil {
						panic(badField("rotation.mode 必须是字符串"))
					}
					pol.Rotation.Mode = s
				case "maxBridgeFallback":
					var n int
					if json.Unmarshal(fv, &n) != nil {
						panic(badField("rotation.maxBridgeFallback 必须是整数"))
					}
					pol.Rotation.MaxBridgeFallback = n
				default:
					panic(badField("rotation 不支持字段 " + k))
				}
			}
		case "gates":
			var fields map[string]json.RawMessage
			if json.Unmarshal(v, &fields) != nil {
				panic(badField("gates 必须是对象"))
			}
			for k, fv := range fields {
				switch k {
				case "maxConcurrentGlobal", "queueTimeoutMs":
					var n int
					if json.Unmarshal(fv, &n) != nil {
						panic(badField("gates." + k + " 必须是整数"))
					}
					if k == "maxConcurrentGlobal" {
						pol.Gates.MaxConcurrentGlobal = n
					} else {
						pol.Gates.QueueTimeoutMs = n
					}
				case "onSaturated":
					var s string
					if json.Unmarshal(fv, &s) != nil {
						panic(badField("gates.onSaturated 必须是字符串"))
					}
					pol.Gates.OnSaturated = s
				case "maxConcurrentPerBridge":
					if string(fv) == "null" {
						pol.Gates.MaxConcurrentPerBridge = nil
						continue
					}
					var m map[string]int
					if json.Unmarshal(fv, &m) != nil {
						panic(badField("gates.maxConcurrentPerBridge 必须是 {桥id: 整数}"))
					}
					if pol.Gates.MaxConcurrentPerBridge == nil {
						pol.Gates.MaxConcurrentPerBridge = map[string]int{}
					}
					for bid, n := range m {
						if n <= 0 {
							delete(pol.Gates.MaxConcurrentPerBridge, bid)
						} else {
							pol.Gates.MaxConcurrentPerBridge[bid] = n
						}
					}
				default:
					panic(badField("gates 不支持字段 " + k))
				}
			}
		default:
			panic(badField("策略不支持字段 " + name))
		}
	}
	defer func() {
		if rec := recover(); rec != nil {
			if be, ok := rec.(badField); ok {
				writeJSON(w, 400, map[string]any{"ok": false, "error": string(be)})
				return
			}
			panic(rec)
		}
	}()
	if section == "" {
		for k := range raw {
			applySection(k)
		}
	} else {
		// 子路由既接受 {"enabledBridges":[...]} / {"gates":{...}} 外壳，
		// 也接受直接给该段的字段（如 PUT /api/routing/gates 的 {"maxConcurrentGlobal":3}）。
		key := section
		if key == "enabled" {
			key = "enabledBridges"
		}
		if _, ok := raw[key]; !ok {
			if key == "enabledBridges" {
				if v, hasAlias := raw["enabledSources"]; hasAlias {
					raw[key] = v
				} else if v, hasAlias := raw["bridges"]; hasAlias {
					raw[key] = v
				} else {
					raw[key] = json.RawMessage("null") // 显式清空白名单
				}
			} else {
				inner, _ := json.Marshal(raw)
				raw[key] = inner
			}
		}
		applySection(key)
	}
	if err := reg.SetRoutingPolicy(pol); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, routingDeclaration(reg))
}

type badField string

func routingCapabilities(reg *core.Registry) map[string]any {
	bridges := make([]map[string]any, 0)
	for _, b := range reg.Bridges() {
		id, _ := b["id"].(string)
		bridges = append(bridges, map[string]any{
			"id": id, "label": b["label"], "loggedIn": b["loggedIn"],
			"enabled": b["enabled"], "accounts": b["accounts"],
			"supportsAccountOrder":         true, // /api/bridges/{id}/order 统一入口
			"supportsAccountSwitch":        b["supportsAccountSwitch"] == true,
			"supportsCooldown":             b["supportsCooldown"] == true,
			"supportsAccountModelSettings": b["supportsAccountModelSettings"] == true,
			"supportsAccountImportExport":  id == "trae",
			"sourceType": func() string {
				if strings.HasPrefix(id, "openai-") {
					return "openai-compat"
				}
				return "local-app"
			}(),
		})
	}
	return map[string]any{
		"schemaVersion": 1,
		"bridges":       bridges, // 开放集合：新增桥自动出现，宿主不要写死
		"enforcedGates": []string{"global", "per_bridge"},
		"delegatedGates": []string{
			"per_account（由各桥自己的号池/冷却管理；hub 不预置死值）",
		},
		"rotationModes": []string{"ordered", "sticky", "round_robin", "random"},
		"onSaturated":   []string{"wait", "fail"},
		"endpoints": map[string]string{
			"discovery":       "GET /api/routing（含 capabilities/策略/顺序/冷却/闸门占用）",
			"subsetEnable":    "GET / PUT /api/routing/enabled（白名单，null 或 [] 表示全部）",
			"bridgeOrder":     "GET / POST /api/order（桥优先级顺序）",
			"accountOrder":    "POST /api/bridges/{id}/order（桥内账号顺序）",
			"activeAccount":   "POST /api/bridges/{id}/accounts/{aid}/active（固定首选账号）",
			"rotation":        "GET / PUT /api/routing/rotation",
			"gates":           "GET / PUT /api/routing/gates",
			"cooldowns":       "GET /api/cooldowns, GET /api/bridges/{id}/cooldowns",
			"bridgeLifecycle": "POST /api/bridges/{id}/start | stop | login",
		},
		"semantics": map[string]string{
			"subset":               "只启用宿主列出的桥；未列出的桥不出现在 /v1/models、不参与 auto 路由；显式指定未启用桥返回错误",
			"order":                "决定尝试顺序，不是排除；只有 sticky 模式或 maxBridgeFallback 才限制尝试数量",
			"rotation.ordered":     "按 /api/order 顺序逐桥尝试；每桥内部按自己的号池/账号顺序与冷却轮号",
			"rotation.sticky":      "只试第一个匹配的桥（指定桥时只试该桥），失败不换桥",
			"rotation.round_robin": "auto 路由每轮从下一个桥开始；失败仍按序继续",
			"rotation.random":      "auto 路由每次随机打乱候选 source 顺序；允许连续选中同一个；显式指定 source/model 不随机",
			"gates":                "0=不限；满时 wait 排队（最多 queueTimeoutMs）或 fail 立即 429 + Retry-After",
			"cooldowns":            "桥内部限流/风控冷却，通过 /api/cooldowns 与 /v1 错误头/字段透出，调用方据此退避",
		},
	}
}

func routingDeclaration(reg *core.Registry) map[string]any {
	return map[string]any{
		"ok": true, "schemaVersion": 1,
		"capabilities":   routingCapabilities(reg),
		"policy":         reg.RoutingPolicy(),
		"enabledSources": reg.RoutingPolicy().EnabledBridges,
		"order":          reg.Order(),
		"gateInFlight":   reg.SchedulerStats(),
		"cooldowns":      reg.AllCooldowns(),
	}
}

// writeGateLimitResponse 把 hub 闸门满的 429 响应写清楚（Retry-After + error 字段）。
func writeGateLimitResponse(w http.ResponseWriter, ge *core.GateLimitError) {
	w.Header().Set("Retry-After", "1")
	w.Header().Set("X-Hub-Gate-Scope", ge.Scope)
	if ge.Bridge != "" {
		w.Header().Set("X-Hub-Gate-Bridge", ge.Bridge)
	}
	writeJSON(w, 429, map[string]any{"error": map[string]any{
		"code": "hub_gate_saturated", "message": ge.Error(), "type": "rate_limit_error",
		"retry_after_seconds": 1, "gate_scope": ge.Scope, "bridge": ge.Bridge,
	}})
}
