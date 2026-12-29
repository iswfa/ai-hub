// Package core 是"桥编排层"：注册、启停、探活、路由、聚合。
// 它只依赖 adapters.Adapter 接口，不关心某个桥是 Go/Node/Python 写的。
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"walingo-ai-hub/adapters"
)

// Registry 管理所有桥。
type Registry struct {
	mu       sync.RWMutex
	adapters []adapters.Adapter
	byID     map[string]adapters.Adapter
	order    []string // 用户排的桥优先级；未列出的按注册顺序排后面
	// 端口都动态分配：每个桥启动前先找一个空闲端口给它，绝不写死。

	policyMu        sync.RWMutex
	policy          RoutingPolicy
	sched           *RoutingScheduler
	rr              uint64
	dataDir         string
	accountSettings *adapters.AccountSettingsStore

	// 账号级模型设置是否生效（由 LoadRoutingPolicy 初始化）

	// 模型目录缓存：/v1/models 与 auto 路由共用，避免每次请求都打上游。
	modelsMu    sync.Mutex
	modelsCache map[string]modelCacheEntry
}

type modelCacheEntry struct {
	models []adapters.Model
	at     time.Time
	failAt time.Time
}

const (
	modelsTTL          = 5 * time.Minute
	modelsFailTTL      = 60 * time.Second
	modelsFetchTimeout = 2500 * time.Millisecond
)

func cloneModels(in []adapters.Model) []adapters.Model {
	if len(in) == 0 {
		return nil
	}
	out := make([]adapters.Model, len(in))
	copy(out, in)
	return out
}

// modelsFor 取某桥的模型目录（带 5 分钟缓存与 2.5 秒上游超时）。
func (r *Registry) modelsFor(ctx context.Context, a adapters.Adapter) []adapters.Model {
	id := a.Info().ID
	r.modelsMu.Lock()
	if r.modelsCache == nil {
		r.modelsCache = map[string]modelCacheEntry{}
	}
	ent := r.modelsCache[id]
	r.modelsMu.Unlock()
	now := time.Now()
	if len(ent.models) > 0 && now.Sub(ent.at) < modelsTTL {
		return cloneModels(ent.models)
	}
	if !ent.failAt.IsZero() && now.Sub(ent.failAt) < modelsFailTTL {
		return cloneModels(ent.models)
	}
	fctx, cancel := context.WithTimeout(ctx, modelsFetchTimeout)
	ms, err := a.Models(fctx)
	cancel()
	if err != nil || len(ms) == 0 {
		if err != nil {
			fmt.Fprintf(os.Stderr, "[hub] 桥 %s 模型目录拉取失败：%v\n", id, err)
		} else {
			fmt.Fprintf(os.Stderr, "[hub] 桥 %s 已登录但模型目录返回 0 个模型\n", id)
		}
		r.modelsMu.Lock()
		ent = r.modelsCache[id]
		ent.failAt = time.Now()
		r.modelsCache[id] = ent
		r.modelsMu.Unlock()
		return cloneModels(ent.models)
	}
	r.modelsMu.Lock()
	r.modelsCache[id] = modelCacheEntry{models: cloneModels(ms), at: time.Now()}
	r.modelsMu.Unlock()
	return cloneModels(ms)
}

func NewRegistry() *Registry {
	return &Registry{
		byID:   map[string]adapters.Adapter{},
		policy: defaultRoutingPolicy(), sched: newRoutingScheduler(),
	}
}

// LoadRoutingPolicy 从宿主 data 目录加载已保存的路由策略（若存在）。
func (r *Registry) LoadRoutingPolicy(dataDir string) {
	r.policyMu.Lock()
	r.dataDir = dataDir
	r.policy = loadRoutingPolicy(dataDir)
	r.accountSettings = adapters.NewAccountSettingsStore(dataDir)
	r.policyMu.Unlock()
}

// AccountSettings 返回账号级模型设置存储（供 API 读写）。
func (r *Registry) AccountSettings() *adapters.AccountSettingsStore {
	r.policyMu.RLock()
	defer r.policyMu.RUnlock()
	if r.accountSettings == nil {
		return adapters.NewAccountSettingsStore("")
	}
	return r.accountSettings
}

// errAccountModelNotAllowed 表示当前桥没有任何账号允许该模型，路由应跳过该桥。
var errAccountModelNotAllowed = errors.New("该桥没有账号允许此模型")

// RoutingPolicy 返回当前路由策略的副本。
func (r *Registry) RoutingPolicy() RoutingPolicy {
	r.policyMu.RLock()
	defer r.policyMu.RUnlock()
	out := r.policy
	out.EnabledBridges = append([]string(nil), out.EnabledBridges...)
	if out.Gates.MaxConcurrentPerBridge != nil {
		m := make(map[string]int, len(out.Gates.MaxConcurrentPerBridge))
		for k, v := range out.Gates.MaxConcurrentPerBridge {
			m[k] = v
		}
		out.Gates.MaxConcurrentPerBridge = m
	}
	return out
}

// SetRoutingPolicy 校验、规范化、持久化并启用宿主下发的路由策略。
func (r *Registry) SetRoutingPolicy(pol RoutingPolicy) error {
	normalizeRoutingPolicy(&pol)
	r.mu.RLock()
	known := make(map[string]bool, len(r.byID))
	for id := range r.byID {
		known[id] = true
	}
	r.mu.RUnlock()
	if err := validateRoutingPolicy(pol, known, true); err != nil {
		return err
	}
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	if err := saveRoutingPolicy(r.dataDir, pol); err != nil {
		return err
	}
	r.policy = pol
	return nil
}

// enabledSet 返回启用白名单（nil 表示不限制）。
func (r *Registry) enabledSet() map[string]bool {
	r.policyMu.RLock()
	defer r.policyMu.RUnlock()
	if len(r.policy.EnabledBridges) == 0 {
		return nil
	}
	out := make(map[string]bool, len(r.policy.EnabledBridges))
	for _, id := range r.policy.EnabledBridges {
		out[id] = true
	}
	return out
}

// IsBridgeEnabled 判断某桥是否被宿主启用（未设白名单时全部启用）。
func (r *Registry) IsBridgeEnabled(id string) bool {
	set := r.enabledSet()
	return set == nil || set[id]
}

// SchedulerStats 返回闸门占用快照。
func (r *Registry) SchedulerStats() map[string]any {
	r.policyMu.RLock()
	sched := r.sched
	r.policyMu.RUnlock()
	return sched.Stats()
}

// AcquireGlobalGate 获取全局请求槽位；满时按策略等待或返回 GateLimitError。
func (r *Registry) AcquireGlobalGate() (func(), error) {
	r.policyMu.RLock()
	gates, sched := r.policy.Gates, r.sched
	r.policyMu.RUnlock()
	release, retryMs := sched.Acquire("__global__", RoutingGates{
		MaxConcurrentGlobal: gates.MaxConcurrentGlobal,
		OnSaturated:         gates.OnSaturated,
		QueueTimeoutMs:      gates.QueueTimeoutMs,
	})
	if release == nil {
		return nil, &GateLimitError{Scope: "global", RetryAfterMs: retryMs}
	}
	return release, nil
}

// AcquireBridgeGate 获取单桥请求槽位；满时按策略等待或返回 GateLimitError。
func (r *Registry) AcquireBridgeGate(bridge string) (func(), error) {
	r.policyMu.RLock()
	gates, sched := r.policy.Gates, r.sched
	r.policyMu.RUnlock()
	release, retryMs := sched.Acquire(bridge, RoutingGates{
		MaxConcurrentPerBridge: gates.MaxConcurrentPerBridge,
		OnSaturated:            gates.OnSaturated,
		QueueTimeoutMs:         gates.QueueTimeoutMs,
	})
	if release == nil {
		return nil, &GateLimitError{Scope: "bridge", Bridge: bridge, RetryAfterMs: retryMs}
	}
	return release, nil
}

// SetOrder 设置桥的优先级顺序（前台排序的落点）；未在 ids 里的桥按原注册顺序排后面。
func (r *Registry) SetOrder(ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.order = append([]string(nil), ids...)
}

// Order 返回当前桥顺序。
func (r *Registry) Order() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

// ordered 按用户顺序 + 启用白名单返回适配器；round_robin 模式下每轮从下一个桥开始。
func (r *Registry) ordered() []adapters.Adapter {
	r.mu.RLock()
	all := append([]adapters.Adapter(nil), r.adapters...)
	order := append([]string(nil), r.order...)
	r.mu.RUnlock()
	r.policyMu.RLock()
	var enabled map[string]bool
	mode := r.policy.Rotation.Mode
	if len(r.policy.EnabledBridges) > 0 {
		enabled = map[string]bool{}
		for _, id := range r.policy.EnabledBridges {
			enabled[id] = true
		}
	}
	cursor := r.rr
	if mode == "round_robin" {
		r.rr++
	}
	r.policyMu.RUnlock()
	if enabled != nil {
		filtered := make([]adapters.Adapter, 0, len(all))
		for _, a := range all {
			if enabled[a.Info().ID] {
				filtered = append(filtered, a)
			}
		}
		all = filtered
	}
	if len(order) == 0 {
		if mode == "random" && len(all) > 1 {
			rand.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		}
		return all
	}
	out := make([]adapters.Adapter, 0, len(all))
	seen := map[string]bool{}
	for _, id := range order {
		if a, ok := r.byID[id]; ok && !seen[id] && (enabled == nil || enabled[id]) {
			out = append(out, a)
			seen[id] = true
		}
	}
	for _, a := range all {
		if !seen[a.Info().ID] {
			out = append(out, a)
		}
	}
	if mode == "round_robin" && len(out) > 1 {
		start := int(cursor % uint64(len(out)))
		out = append(out[start:], out[:start]...)
	}
	if mode == "random" && len(out) > 1 {
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	return out
}

// Register 注册一个桥适配器。
func (r *Registry) Register(a adapters.Adapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := a.Info().ID
	r.byID[id] = a
	r.adapters = append(r.adapters, a)
}

// RegisterOrReplace 注册或原地替换一个桥（用于宿主动态增删 OpenAI 协议 API 源）。
func (r *Registry) RegisterOrReplace(a adapters.Adapter) {
	id := a.Info().ID
	r.mu.Lock()
	if _, ok := r.byID[id]; ok {
		for i, old := range r.adapters {
			if old.Info().ID == id {
				r.adapters[i] = a
				break
			}
		}
		r.byID[id] = a
		r.mu.Unlock()
	} else {
		r.adapters = append(r.adapters, a)
		r.byID[id] = a
		r.mu.Unlock()
	}
	r.modelsMu.Lock()
	delete(r.modelsCache, id)
	r.modelsMu.Unlock()
}

// Unregister 移除一个桥（并清理其模型缓存与顺序项）。
func (r *Registry) Unregister(id string) {
	r.mu.Lock()
	delete(r.byID, id)
	out := make([]adapters.Adapter, 0, len(r.adapters))
	for _, a := range r.adapters {
		if a.Info().ID != id {
			out = append(out, a)
		}
	}
	r.adapters = out
	order := make([]string, 0, len(r.order))
	for _, x := range r.order {
		if x != id {
			order = append(order, x)
		}
	}
	r.order = order
	r.mu.Unlock()
	r.modelsMu.Lock()
	delete(r.modelsCache, id)
	r.modelsMu.Unlock()
	r.policyMu.Lock()
	if r.policy.Gates.MaxConcurrentPerBridge != nil {
		delete(r.policy.Gates.MaxConcurrentPerBridge, id)
	}
	if len(r.policy.EnabledBridges) > 0 {
		kept := make([]string, 0, len(r.policy.EnabledBridges))
		for _, x := range r.policy.EnabledBridges {
			if x != id {
				kept = append(kept, x)
			}
		}
		r.policy.EnabledBridges = kept
		_ = saveRoutingPolicy(r.dataDir, r.policy)
	}
	r.policyMu.Unlock()
}

// Bridges 返回所有桥的 id/静态信息/状态（给宿主 UI 用）。
func (r *Registry) Bridges() []map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]map[string]any, 0, len(r.adapters))
	for _, a := range r.adapters {
		info, st := a.Info(), a.State()
		_, hasQuota := a.(adapters.QuotaProvider)
		_, hasCheckin := a.(adapters.CheckinProvider)
		_, hasAccountQuota := a.(adapters.AccountQuotaProvider)
		_, hasAccountCheckin := a.(adapters.AccountCheckinProvider)
		_, hasDraw := a.(adapters.DrawProvider)
		_, hasPoints := a.(adapters.AccountPointsProvider)
		_, hasSwitch := a.(adapters.ActiveAccountSetter)
		_, hasAccLister := a.(adapters.AccountLister)
		_, hasPin := a.(adapters.AccountPinSetter)
		supportsAccModelSettings := hasAccLister && hasPin
		_, hasCooldown := a.(adapters.CooldownProvider)
		out = append(out, map[string]any{
			"id": info.ID, "label": info.Label, "hint": info.Hint,
			"running": st.Running, "loggedIn": st.LoggedIn, "port": st.Port,
			"accounts": st.Accounts, "quota": st.Quota, "message": st.Message,
			"enabled":       r.IsBridgeEnabled(info.ID),
			"supportsQuota": hasQuota, "supportsCheckin": hasCheckin,
			"supportsAccountQuota": hasAccountQuota, "supportsAccountCheckin": hasAccountCheckin,
			"supportsDraw":   hasDraw,
			"supportsPoints": hasPoints, "supportsAccountSwitch": hasSwitch,
			"supportsAccountModelSettings": supportsAccModelSettings,
			"supportsCooldown":             hasCooldown,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["id"].(string) < out[j]["id"].(string) })
	return out
}

// get 取适配器。
func (r *Registry) get(id string) (adapters.Adapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.byID[id]
	return a, ok
}

// GetBridge 按 id 取适配器（供 API 层查询能力/元数据）。
func (r *Registry) GetBridge(id string) (adapters.Adapter, bool) { return r.get(id) }

// ModelsForBridge 返回单个桥的模型列表（供 /api/sources 统计模型数）。
func (r *Registry) ModelsForBridge(ctx context.Context, id string) []adapters.Model {
	a, ok := r.get(id)
	if !ok || !a.State().LoggedIn {
		return nil
	}
	return r.modelsFor(ctx, a)
}

// Start 启动某个桥：先找一个空闲端口，再交给适配器。
func (r *Registry) Start(ctx context.Context, id string) error {
	a, ok := r.get(id)
	if !ok {
		return fmt.Errorf("没有这个桥：%s", id)
	}
	if a.State().Running {
		return nil
	}
	port, err := freePort()
	if err != nil {
		return fmt.Errorf("找不到空闲端口：%w", err)
	}
	return a.Start(ctx, port)
}

// Stop 停某个桥。
func (r *Registry) Stop(id string) error {
	a, ok := r.get(id)
	if !ok {
		return fmt.Errorf("没有这个桥：%s", id)
	}
	return a.Stop()
}

// Login 触发某个桥的登录引导。
func (r *Registry) Login(ctx context.Context, id string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	if !a.State().Running {
		if err := r.Start(ctx, id); err != nil {
			return nil, err
		}
	}
	return a.Login(ctx)
}

// SetCredentials 给桥提交账号密码（只有实现该能力的桥才支持，用于自动续期）。
func (r *Registry) SetCredentials(ctx context.Context, id, phone, password string) error {
	a, ok := r.get(id)
	if !ok {
		return fmt.Errorf("没有这个桥：%s", id)
	}
	type credSetter interface {
		SetCredentials(ctx context.Context, phone, password string) error
	}
	s, ok := a.(credSetter)
	if !ok {
		return fmt.Errorf("%s 不支持用账号密码登录", id)
	}
	return s.SetCredentials(ctx, phone, password)
}

// BridgeSettings 读取桥的可编辑设置（仅实现了 adapters.SettingsProvider 的桥）。
func (r *Registry) BridgeSettings(id string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("找不到桥 %s", id)
	}
	p, ok := a.(adapters.SettingsProvider)
	if !ok {
		return nil, fmt.Errorf("桥 %s 不支持设置", id)
	}
	return p.Settings(), nil
}

// UpdateBridgeSettings 更新桥设置；未知字段/类型错误由实现方拒绝。
func (r *Registry) UpdateBridgeSettings(id string, patch map[string]any) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("找不到桥 %s", id)
	}
	p, ok := a.(adapters.SettingsProvider)
	if !ok {
		return nil, fmt.Errorf("桥 %s 不支持设置", id)
	}
	if err := p.UpdateSettings(patch); err != nil {
		return nil, err
	}
	// enabledModelIds 会影响 /v1/models：清掉该桥的模型缓存，保存后立刻生效。
	r.modelsMu.Lock()
	if r.modelsCache != nil {
		delete(r.modelsCache, id)
	}
	r.modelsMu.Unlock()
	return p.Settings(), nil
}

// BridgeStats 读取桥的进程内统计（仅实现了 adapters.StatsProvider 的桥）。
func (r *Registry) BridgeStats(id string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("找不到桥 %s", id)
	}
	p, ok := a.(adapters.StatsProvider)
	if !ok {
		return nil, fmt.Errorf("桥 %s 不支持统计", id)
	}
	return p.Stats(), nil
}

// Models 聚合所有已登录桥的模型（id 带桥前缀，便于路由）。
func sourceKindVendorOf(a adapters.Adapter) (kind, vendor string) {
	id := a.Info().ID
	if s, ok := a.(interface{ SourceKind() string }); ok && s.SourceKind() == "openai_compat" {
		kind = "openai_compat"
		if s, ok := a.(interface{ SourceVendor() string }); ok {
			vendor = s.SourceVendor()
		}
		return
	}
	if strings.HasPrefix(id, "openai-") {
		kind = "openai_compat"
		return
	}
	kind = "bridge"
	switch id {
	case "doubao":
		vendor = "豆包"
	case "loomy":
		vendor = "讯飞"
	case "dumate":
		vendor = "百度"
	case "trae":
		vendor = "Trae"
	case "workbuddy":
		vendor = "腾讯"
	}
	return
}

// localBridgeCapabilitySource 给本机桥如实标注能力来源：
// 宿主手工勾选过 imageModelIds 且命中该模型 → manual；否则来自客户端/上游目录 → upstream。
func localBridgeCapabilitySource(a adapters.Adapter, rawModel string) string {
	sp, ok := a.(adapters.SettingsProvider)
	if !ok {
		return "upstream"
	}
	ids, _ := sp.Settings()["imageModelIds"].([]string)
	if len(ids) == 0 {
		if anyIDs, ok := sp.Settings()["imageModelIds"].([]any); ok {
			for _, x := range anyIDs {
				if s, ok := x.(string); ok {
					ids = append(ids, s)
				}
			}
		}
	}
	for _, x := range ids {
		if x = strings.TrimPrefix(strings.TrimSpace(x), a.Info().ID+"/"); strings.EqualFold(x, rawModel) {
			return "manual"
		}
	}
	return "upstream"
}

func (r *Registry) Models(ctx context.Context) []map[string]any {
	r.mu.RLock()
	list := append([]adapters.Adapter(nil), r.adapters...)
	r.mu.RUnlock()
	enabled := r.enabledSet()
	if enabled != nil {
		filtered := make([]adapters.Adapter, 0, len(list))
		for _, a := range list {
			if enabled[a.Info().ID] {
				filtered = append(filtered, a)
			}
		}
		list = filtered
	}
	labels := map[string]string{}
	for _, a := range list {
		inf := a.Info()
		labels[inf.ID] = inf.Label
	}
	per := make([][]adapters.Model, len(list))
	var wg sync.WaitGroup
	for i, a := range list {
		if !a.State().LoggedIn {
			continue
		}
		wg.Add(1)
		go func(i int, a adapters.Adapter) {
			defer wg.Done()
			per[i] = r.modelsFor(ctx, a)
		}(i, a)
	}
	wg.Wait()
	out := []map[string]any{}
	for i := range list {
		for _, m := range per[i] {
			entry := map[string]any{
				"id": m.ID, "object": "model", "owned_by": m.Bridge,
				"raw": m.Raw, "bridge": m.Bridge, "label": m.Label,
				"bridgeLabel": labels[m.Bridge],
			}
			entry["sourceId"] = m.Bridge
			entry["sourceLabel"] = labels[m.Bridge]
			if kind, vendor := sourceKindVendorOf(list[i]); true {
				if kind != "" {
					entry["sourceKind"] = kind
				}
				if vendor != "" {
					entry["vendor"] = vendor
				}
			}
			if m.CapabilitySource != "" {
				entry["capabilitySource"] = m.CapabilitySource
			} else {
				entry["capabilitySource"] = localBridgeCapabilitySource(list[i], m.Raw)
			}
			if m.CreditMultiplier != nil {
				entry["creditMultiplier"] = *m.CreditMultiplier
			}
			if m.CreditRateText != "" {
				entry["creditRateText"] = m.CreditRateText
			}
			if len(m.ReasoningLevels) > 0 {
				entry["reasoningLevels"] = m.ReasoningLevels
			}
			if m.Reasoning != nil {
				entry["reasoning"] = m.Reasoning
			}
			entry["contextWindow"] = m.ContextWindow
			if m.ContextBudget > 0 {
				entry["contextBudget"] = m.ContextBudget
			}
			if m.MaxContextWindow > 0 {
				entry["maxContextWindow"] = m.MaxContextWindow
			}
			if len(m.ContextBudgetOptions) > 0 {
				entry["contextBudgetOptions"] = m.ContextBudgetOptions
			}
			// 媒体能力以适配器实测声明为准（不是上游 metadata）：media 对象 + 推导的 inputModalities。
			caps := list[i].MediaCapabilities(m.Raw)
			entry["media"] = caps
			entry["inputModalities"] = adapters.MediaInputModalities(caps)
			if m.CapabilitySource != "" {
				entry["capabilitySource"] = m.CapabilitySource
			}
			out = append(out, entry)
		}
	}
	return out
}

// GenerateImage 路由到支持生图的已登录桥（目前只有豆包）；model 可带桥前缀。
func (r *Registry) GenerateImage(ctx context.Context, req adapters.ImageRequest) (map[string]any, error) {
	bridgeID, _ := splitModel(req.Model)
	for _, a := range r.ordered() {
		id := a.Info().ID
		if bridgeID != "" && id != bridgeID {
			continue
		}
		if !a.State().LoggedIn {
			continue
		}
		p, ok := a.(adapters.ImageProvider)
		if !ok {
			continue
		}
		one := req
		if bridgeID != "" {
			one.Model = strings.TrimPrefix(req.Model, bridgeID+"/")
		}
		return p.GenerateImage(ctx, one)
	}
	if bridgeID != "" {
		return nil, fmt.Errorf("桥 %s 不支持生图或未登录", bridgeID)
	}
	return nil, fmt.Errorf("没有已登录且支持生图的桥")
}

// Chat 按用户排序的桥优先级路由；某桥失败（号池耗尽/上游拒绝）自动切下一桥。
// model 形如 "loomy/spark-x" 时只走指定桥；"auto" 或无前缀按 order 逐桥尝试。
// 这是不带媒体回执的兼容入口；/v1/chat/completions 走 ChatWithMedia。
func (r *Registry) Chat(ctx context.Context, req adapters.ChatRequest) ([]byte, error) {
	out, _, err := r.ChatWithMedia(ctx, req, newMediaRequestID())
	return out, err
}

// ChatWithMedia 是带媒体统一处理的对话入口：
// 宿主消息里的 image_url / file 分块按「路由到的桥 + 模型」的真实能力校验后交给适配器，
// 返回统一 media 回执（收到的、送达的、文本兜底的、被丢弃的、错误）。
func (r *Registry) ChatWithMedia(ctx context.Context, req adapters.ChatRequest, requestID string) ([]byte, adapters.MediaReceipt, error) {
	receipt := adapters.NewMediaReceipt(requestID)
	releaseGlobal, gerr := r.AcquireGlobalGate()
	if gerr != nil {
		return nil, receipt, gerr
	}
	defer releaseGlobal()
	r.policyMu.RLock()
	rotation := r.policy.Rotation
	r.policyMu.RUnlock()
	bridgeID, raw := splitModel(req.Model)
	list := r.ordered()

	// 裸桥名（如 "workbuddy"）：按前缀规则 splitModel 不拆它，这里显式认成 "bridge/"
	if bridgeID == "" {
		for _, a := range list {
			if a.Info().ID == req.Model {
				bridgeID, raw = req.Model, ""
				break
			}
		}
	}

	// 指定桥：只走它（不跨桥）；auto/空 解析为该桥的真实模型
	if bridgeID != "" {
		if !r.IsBridgeEnabled(bridgeID) {
			return nil, receipt, fmt.Errorf("桥 %s 未被宿主启用", bridgeID)
		}
		for _, a := range list {
			if a.Info().ID == bridgeID {
				if !a.State().LoggedIn {
					return nil, receipt, fmt.Errorf("桥 %s 还没登录", bridgeID)
				}
				model := raw
				if model == "" || model == "auto" {
					ms := r.modelsFor(ctx, a)
					if len(ms) > 0 {
						model = ms[0].Raw
					} else {
						model = "auto"
					}
				}
				releaseBridge, berr := r.AcquireBridgeGate(bridgeID)
				if berr != nil {
					return nil, receipt, berr
				}
				defer releaseBridge()
				return r.chatOne(ctx, a, model, req, requestID)
			}
		}
		return nil, receipt, fmt.Errorf("找不到桥 %s", bridgeID)
	}

	// 无指定：按用户顺序逐桥尝试（每桥内部自己轮号；号用完返回 error → 下一桥）
	want := raw
	if want == "" || want == "auto" {
		want = ""
	}
	// 裸模型名在多个 source 中重复时返回明确歧义错误与候选，不让宿主/用户猜
	if want != "" && rotation.Mode != "sticky" {
		var candidates []string
		for _, a := range list {
			if !a.State().LoggedIn {
				continue
			}
			for _, m := range r.modelsFor(ctx, a) {
				if m.Raw == want {
					candidates = append(candidates, a.Info().ID)
					break
				}
			}
		}
		if len(candidates) > 1 {
			return nil, receipt, &AmbiguousModelError{Model: want, Candidates: candidates}
		}
	}
	var lastErr error
	lastReceipt := receipt
	tried := 0
	for _, a := range list {
		if rotation.MaxBridgeFallback > 0 && tried >= rotation.MaxBridgeFallback {
			break
		}
		if !a.State().LoggedIn {
			continue
		}
		// want 为空时直接用该桥默认模型；否则确认该桥有没有这个模型
		model := want
		if model != "" {
			ms := r.modelsFor(ctx, a)
			found := false
			for _, m := range ms {
				if m.Raw == want {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		} else {
			ms := r.modelsFor(ctx, a)
			if len(ms) > 0 {
				model = ms[0].Raw
			} else {
				model = "auto"
			}
		}
		tried++
		releaseBridge, berr := r.AcquireBridgeGate(a.Info().ID)
		if berr != nil {
			return nil, receipt, berr
		}
		out, rc, err := r.chatOne(ctx, a, model, req, requestID)
		releaseBridge()
		if err == nil {
			return out, rc, nil
		}
		lastErr = fmt.Errorf("桥 %s: %w", a.Info().ID, err)
		lastReceipt = rc
		// 媒体类错误（能力不匹配/超限/上传失败）不再换桥重试：换了桥也可能重复上传或掩盖原因。
		var me *adapters.MediaError
		if errors.As(err, &me) {
			return nil, rc, err
		}
		if rotation.Mode == "sticky" {
			break
		}
	}
	if lastErr != nil {
		return nil, lastReceipt, fmt.Errorf("所有桥均失败（试了 %d 个）：%w", tried, lastErr)
	}
	return nil, lastReceipt, fmt.Errorf("找不到可用桥处理模型 %q（都没登录或没有该模型）", req.Model)
}

// chatOne 对单个桥 + 单个模型做媒体处理并转发。
func (r *Registry) chatOne(ctx context.Context, a adapters.Adapter, model string, req adapters.ChatRequest, requestID string) ([]byte, adapters.MediaReceipt, error) {
	hasMedia := messagesHaveMedia(req.Messages)
	if hasMedia {
		// 预热模型目录缓存：搭子/WorkBuddy 的「每模型能不能识图」来自目录元数据。
		_ = r.modelsFor(ctx, a)
	}
	caps := a.MediaCapabilities(model)
	msgs, receipt, merr := prepareMedia(req.Messages, caps, req.MediaPolicy, requestID, a.Info().ID)
	if merr != nil {
		return nil, receipt, merr
	}
	one := req
	one.Model = model
	one.Messages = msgs
	restore, aerr := r.applyAccountModelSettings(a, model, hasMedia)
	if aerr != nil {
		return nil, receipt, aerr
	}
	defer restore()
	out, err := a.Chat(ctx, one)
	if err != nil {
		if hasMedia || receipt.Received.Images+receipt.Received.Files > 0 {
			return nil, receipt, mediaAdapterError(err, &receipt, a.Info().ID)
		}
		return nil, receipt, err
	}
	return out, receipt, nil
}

// applyAccountModelSettings 按账号级设置挑选可用账号：
// activeAccount 优先；它不允许该模型时按池内顺序找第一个允许的账号，并在本次调用后恢复原 active。
func (r *Registry) applyAccountModelSettings(a adapters.Adapter, model string, hasMedia bool) (func(), error) {
	noop := func() {}
	store := r.AccountSettings()
	lister, ok1 := a.(adapters.AccountLister)
	setter, ok2 := a.(adapters.AccountPinSetter)
	if !ok1 || !ok2 || store == nil {
		return noop, nil
	}
	bridge := a.Info().ID
	accounts := lister.ListAccounts()
	if len(accounts) == 0 {
		return noop, nil
	}
	activeID, eligible := "", []string{}
	for _, acc := range accounts {
		id, _ := acc["id"].(string)
		if id == "" || acc["enabled"] == false {
			continue
		}
		if acc["active"] == true && activeID == "" {
			activeID = id
		}
		if store.Allows(bridge, id, model, hasMedia) {
			eligible = append(eligible, id)
		}
	}
	if len(eligible) == 0 {
		return noop, fmt.Errorf("%w：%s/%s", errAccountModelNotAllowed, bridge, model)
	}
	if activeID != "" && store.Allows(bridge, activeID, model, hasMedia) {
		return noop, nil
	}
	chosen := eligible[0]
	if err := setter.SetActiveAccount(chosen); err != nil {
		return noop, err
	}
	return func() {
		if activeID != "" {
			_ = setter.SetActiveAccount(activeID)
		}
	}, nil
}

// ListAccounts 返回某桥的账号明细（可选接口；不支持的桥返回 nil）。
func (r *Registry) ListAccounts(id string) []map[string]any {
	r.mu.RLock()
	a := r.byID[id]
	r.mu.RUnlock()
	if a == nil {
		return nil
	}
	if l, ok := a.(adapters.AccountLister); ok {
		return l.ListAccounts()
	}
	return []map[string]any{}
}

// AccountCooldowns 返回某桥当前所有冷却条目（账号或账号+模型粒度），供宿主/调用方退避。
func (r *Registry) AccountCooldowns(id string) map[string]adapters.CooldownState {
	r.mu.RLock()
	a := r.byID[id]
	r.mu.RUnlock()
	if a == nil {
		return nil
	}
	if p, ok := a.(adapters.CooldownProvider); ok {
		return p.Cooldowns()
	}
	return nil
}

// AllCooldowns 返回全部桥的当前冷却（按桥 id 分组，只含活跃条目）。
func (r *Registry) AllCooldowns() map[string]map[string]adapters.CooldownState {
	r.mu.RLock()
	ids := make([]string, 0, len(r.byID))
	for id := range r.byID {
		ids = append(ids, id)
	}
	r.mu.RUnlock()
	out := map[string]map[string]adapters.CooldownState{}
	for _, id := range ids {
		if st := r.AccountCooldowns(id); len(st) > 0 {
			out[id] = st
		}
	}
	return out
}

// ExportAccounts 导出某桥的账号转移记录（仅支持 AccountExporter 的桥）。
func (r *Registry) ExportAccounts(id string, ids []string) ([]map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	e, ok := a.(adapters.AccountExporter)
	if !ok {
		return nil, fmt.Errorf("%s 不支持导出账号", id)
	}
	return e.ExportAccounts(ids)
}

// ImportAccounts 导入账号转移文件（仅支持 AccountImporter 的桥）。
func (r *Registry) ImportAccounts(id string, data []byte) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	im, ok := a.(adapters.AccountImporter)
	if !ok {
		return nil, fmt.Errorf("%s 不支持导入账号", id)
	}
	return im.ImportAccounts(data)
}

// SetAccountOrder 把号级顺序转给支持它的桥（如豆包号池）。
func (r *Registry) SetAccountOrder(bridgeID string, ids []string) bool {
	r.mu.RLock()
	a := r.byID[bridgeID]
	r.mu.RUnlock()
	if a == nil {
		return false
	}
	if s, ok := a.(adapters.AccountOrderSetter); ok {
		s.SetAccountOrder(ids)
		return true
	}
	return false
}

// Shutdown 停掉所有桥（退出时调用）。
func (r *Registry) Shutdown() {
	r.mu.RLock()
	list := append([]adapters.Adapter(nil), r.adapters...)
	r.mu.RUnlock()
	for _, a := range list {
		_ = a.Stop()
	}
}

// PointsAccount 按账号查积分流水（搭子支持；from/to 为 YYYY-MM-DD）。
func (r *Registry) PointsAccount(ctx context.Context, id, accountID string, q adapters.PointsQuery) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	p, ok := a.(adapters.AccountPointsProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持查积分流水", id)
	}
	return p.PointsAccount(ctx, accountID, q)
}

// SetActiveAccount 切换某桥的当前活跃账号（号池桥支持）。
func (r *Registry) SetActiveAccount(id, accountID string) error {
	a, ok := r.get(id)
	if !ok {
		return fmt.Errorf("没有这个桥：%s", id)
	}
	s, ok := a.(adapters.ActiveAccountSetter)
	if !ok {
		return fmt.Errorf("%s 不支持切换账号", id)
	}
	return s.SetActiveAccount(accountID)
}

// splitModel 拆 "bridge/raw" → ("bridge","raw")；无前缀返回 ("", 原名)。
func splitModel(m string) (string, string) {
	if i := strings.Index(m, "/"); i > 0 {
		return m[:i], m[i+1:]
	}
	return "", m
}

// freePort 让系统分配一个空闲端口再释放，返回端口号。
// 桥启动前用它，避免多个桥/别的软件抢端口。
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// JSON 便于调试打印。
func (r *Registry) JSON() string {
	b, _ := json.MarshalIndent(r.Bridges(), "", "  ")
	return string(b)
}

// Quota 查某个桥的额度（只有实现 QuotaProvider 的桥支持）。
func (r *Registry) Quota(ctx context.Context, id string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	q, ok := a.(adapters.QuotaProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持查额度", id)
	}
	return q.Quota(ctx)
}

// Checkin 让某个桥签到（只有实现 CheckinProvider 的桥支持）。
func (r *Registry) Checkin(ctx context.Context, id string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	c, ok := a.(adapters.CheckinProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持签到", id)
	}
	return c.Checkin(ctx)
}

// CheckinAll 对所有支持签到的桥逐个签到（并发，单个失败不影响其它）。
func (r *Registry) CheckinAll(ctx context.Context) map[string]any {
	r.mu.RLock()
	list := append([]adapters.Adapter(nil), r.adapters...)
	r.mu.RUnlock()
	out := map[string]any{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, a := range list {
		c, ok := a.(adapters.CheckinProvider)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(id string, c adapters.CheckinProvider) {
			defer wg.Done()
			res, err := c.Checkin(ctx)
			if err != nil {
				res = map[string]any{"state": "failed", "message": err.Error()}
			}
			mu.Lock()
			out[id] = res
			mu.Unlock()
		}(a.Info().ID, c)
	}
	wg.Wait()
	return out
}

// QuotaAccount 按账号查额度（支持号池的桥）。
func (r *Registry) QuotaAccount(ctx context.Context, id, accountID string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	p, ok := a.(adapters.AccountQuotaProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持按账号查额度", id)
	}
	return p.QuotaAccount(ctx, accountID)
}

// AccountQuotas 查某桥所有账号的额度（并发，单个失败不影响其它）。
func (r *Registry) AccountQuotas(ctx context.Context, id string) ([]map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	p, ok := a.(adapters.AccountQuotaProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持按账号查额度", id)
	}
	lister, ok := a.(adapters.AccountLister)
	if !ok {
		return nil, fmt.Errorf("%s 没有账号列表", id)
	}
	accounts := lister.ListAccounts()
	out := make([]map[string]any, len(accounts))
	// 先填账号信息，失败项也保留账号行（宿主能看到哪一行读失败）。
	for i, acct := range accounts {
		out[i] = map[string]any{"account": acct}
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, acct := range accounts {
		accountID, _ := acct["id"].(string)
		if accountID == "" {
			out[i]["error"] = "账号没有 id"
			continue
		}
		wg.Add(1)
		go func(i int, accountID string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			q, err := p.QuotaAccount(ctx, accountID)
			if err != nil {
				out[i]["error"] = err.Error()
				return
			}
			out[i]["quota"] = q
		}(i, accountID)
	}
	wg.Wait()
	return out, nil
}

// CheckinAccount 按账号签到（支持号池的桥）。
func (r *Registry) CheckinAccount(ctx context.Context, id, accountID string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	p, ok := a.(adapters.AccountCheckinProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持按账号签到", id)
	}
	return p.CheckinAccount(ctx, accountID)
}

// CheckinAllAccounts 给某桥的所有账号签到（并发，单个失败不影响其它）。
func (r *Registry) CheckinAllAccounts(ctx context.Context, id string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	p, ok := a.(adapters.AccountCheckinProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持按账号签到", id)
	}
	lister, ok := a.(adapters.AccountLister)
	if !ok {
		return nil, fmt.Errorf("%s 没有账号列表", id)
	}
	accounts := lister.ListAccounts()
	out := map[string]any{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, acct := range accounts {
		accountID, _ := acct["id"].(string)
		if accountID == "" {
			continue
		}
		wg.Add(1)
		go func(accountID string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := p.CheckinAccount(ctx, accountID)
			if err != nil {
				res = map[string]any{"state": "failed", "message": err.Error()}
			}
			mu.Lock()
			out[accountID] = res
			mu.Unlock()
		}(accountID)
	}
	wg.Wait()
	return out, nil
}

// CheckinAllAccountsEverywhere 给所有桥的所有账号签到。
func (r *Registry) CheckinAllAccountsEverywhere(ctx context.Context) map[string]any {
	return r.CheckinAllAccountsFiltered(ctx, nil)
}

// CheckinAllAccountsFiltered 给指定桥（bridges 为空 = 所有桥）的全部账号签到。
func (r *Registry) CheckinAllAccountsFiltered(ctx context.Context, bridges []string) map[string]any {
	r.mu.RLock()
	list := append([]adapters.Adapter(nil), r.adapters...)
	r.mu.RUnlock()
	out := map[string]any{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, a := range list {
		id := a.Info().ID
		if _, ok := a.(adapters.AccountCheckinProvider); !ok {
			continue
		}
		if len(bridges) > 0 {
			allow := false
			for _, b := range bridges {
				if b == id {
					allow = true
					break
				}
			}
			if !allow {
				continue
			}
		}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			res, err := r.CheckinAllAccounts(ctx, id)
			if err != nil {
				res = map[string]any{"error": err.Error()}
			}
			mu.Lock()
			out[id] = res
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return out
}

// DrawAccount 按账号抽奖（搭子）。
func (r *Registry) DrawAccount(ctx context.Context, id, accountID string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	p, ok := a.(adapters.DrawProvider)
	if !ok {
		return nil, fmt.Errorf("%s 不支持抽奖", id)
	}
	return p.DrawAccount(ctx, accountID)
}

// Draw 用当前活跃账号抽奖（单账号接口的兼容入口）。
func (r *Registry) Draw(ctx context.Context, id string) (map[string]any, error) {
	a, ok := r.get(id)
	if !ok {
		return nil, fmt.Errorf("没有这个桥：%s", id)
	}
	type activeDrawer interface {
		Draw(ctx context.Context) (map[string]any, error)
	}
	p, ok := a.(activeDrawer)
	if !ok {
		return nil, fmt.Errorf("%s 不支持抽奖", id)
	}
	return p.Draw(ctx)
}
