package adapters

// 通用 OpenAI 兼容 API 源适配器：把用户自配的任意 OpenAI 协议端点（OpenAI / DeepSeek /
// OpenRouter / 自建 vLLM 等）变成与本地桥完全同构的「桥」，参与同一套路由、启用白名单、
// 排序、轮换、总/单桥闸门与冷却透出。对客户来说它们本质上没有区别。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// OpenAICompatSource 一条用户配置的 API 源（apiKey 只在内存与 0600 配置文件里，绝不出接口）。
type OpenAICompatSource struct {
	ID             string                    `json:"id"`                     // 桥 id，如 "openai-deepseek"
	Kind           string                    `json:"kind,omitempty"`         // 固定 "openai_compat"
	Label          string                    `json:"label"`                  // 显示名
	Vendor         string                    `json:"vendor,omitempty"`       // 厂商名（前端展示用）
	BaseURL        string                    `json:"baseUrl"`                // 如 "https://api.deepseek.com/v1"
	APIKey         string                    `json:"apiKey"`                 // Bearer token（可空，本机无鉴权端点）
	Models         []string                  `json:"models,omitempty"`       // 静态模型列表；为空则拉 /models
	DefaultModel   string                    `json:"defaultModel,omitempty"` // 默认模型（供 /api/sources/test）
	Enabled        *bool                     `json:"enabled,omitempty"`      // 是否参与自动路由；nil=true
	Capabilities   *OpenAICompatCapabilities `json:"capabilities,omitempty"`
	SupportsImages bool                      `json:"supportsImages,omitempty"` // 该源是否声明支持图片输入
	ImageModels    []string                  `json:"imageModels,omitempty"`    // 可选：只有列出的模型支持图片
	// DefaultThinkingEfforts 与 WorkBuddy 桥一致：modelId → 默认推理档位（"" / "*" 表示全源默认）。
	DefaultThinkingEfforts map[string]string `json:"defaultThinkingEfforts,omitempty"`
}

type OpenAICompatCapabilities struct {
	InputModalities      []string       `json:"inputModalities,omitempty"`
	Media                map[string]any `json:"media,omitempty"`
	ContextWindow        int            `json:"contextWindow,omitempty"`
	ContextBudget        int            `json:"contextBudget,omitempty"`
	ContextBudgetOptions []int          `json:"contextBudgetOptions,omitempty"`
}

func (s *OpenAICompatSource) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// SupportsImageModel 按保守声明判断某模型能否识图（默认只文本，显式声明后才支持）。
func (s *OpenAICompatSource) SupportsImageModel(model string) bool {
	allowed := s.SupportsImages
	if s.Capabilities != nil && len(s.Capabilities.InputModalities) > 0 {
		allowed = false
		for _, m := range s.Capabilities.InputModalities {
			if strings.EqualFold(m, "image") {
				allowed = true
				break
			}
		}
	}
	if len(s.ImageModels) > 0 {
		if !allowed {
			return false
		}
		for _, m := range s.ImageModels {
			if strings.EqualFold(m, model) {
				return true
			}
		}
		return false
	}
	return allowed
}

func OpenAICompatSanitizeID(raw, label string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		s = strings.ToLower(strings.TrimSpace(label))
		var b strings.Builder
		b.WriteString("openai-")
		lastDash := false
		for _, r := range s {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
				lastDash = false
			} else if !lastDash && b.Len() > 7 {
				b.WriteByte('-')
				lastDash = true
			}
		}
		out := strings.TrimRight(b.String(), "-")
		if out == "openai" {
			return "openai-source"
		}
		return out
	}
	// 用户显式指定了 id：只清理非法字符（允许 [a-z0-9_-]，不允许 /）
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return "openai-source"
	}
	return out
}

func OpenAICompatValidateSource(s OpenAICompatSource) error {
	if strings.TrimSpace(s.BaseURL) == "" {
		return fmt.Errorf("baseUrl 不能为空")
	}
	u, err := url.Parse(strings.TrimSpace(s.BaseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("baseUrl 必须是 http(s) 地址")
	}
	if strings.TrimSpace(s.Label) == "" && strings.TrimSpace(s.ID) == "" {
		return fmt.Errorf("请给 API 源起个名字（label）")
	}
	return nil
}

type openaiCompatCool struct {
	until  time.Time
	code   string
	source string
}

type OpenAICompat struct {
	mu          sync.RWMutex
	src         OpenAICompatSource
	client      *http.Client
	cool        map[string]openaiCompatCool // key = 桥 id
	models      []Model
	modelsAt    time.Time
	modelMeta   map[string]OpenAICompatModelMeta // 上游 /models 真实声明
	tokenFields map[string]string                // key = baseUrl|model -> "max_tokens" | "max_completion_tokens"
	// OnSettingsChange 由宿主配置管理器注入，使 /api/bridges/{id}/settings 的修改持久化到 openai-sources.json
	OnSettingsChange func(OpenAICompatSource) error
}

func NewOpenAICompat(src OpenAICompatSource) *OpenAICompat {
	src.BaseURL = strings.TrimRight(strings.TrimSpace(src.BaseURL), "/")
	return &OpenAICompat{src: src, client: &http.Client{Timeout: 120 * time.Second}, tokenFields: map[string]string{}}
}

func (o *OpenAICompat) Info() Info {
	o.mu.RLock()
	defer o.mu.RUnlock()
	label := o.src.Label
	if label == "" {
		label = o.src.ID
	}
	return Info{ID: o.src.ID, Label: label, Hint: "OpenAI 协议 API 源（宿主自配）"}
}

func (o *OpenAICompat) Start(ctx context.Context, port int) error { return nil }
func (o *OpenAICompat) Stop() error                               { return nil }

func (o *OpenAICompat) State() State {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return State{
		Running: true, LoggedIn: true, Accounts: 0, // openai_compat 没有账号池
		Message: "已就绪 · " + o.src.BaseURL,
	}
}

func (o *OpenAICompat) AutoCapture(ctx context.Context) (bool, string) {
	return true, "OpenAI 协议 API 源已就绪"
}

// ListAccounts 返回空列表：openai_compat 是单个 API 端点，没有账号池，
// 这样宿主统一调用 /api/bridges/{id}/accounts 与 /accounts/quotas 时得到干净的 [] 而不是假账号。
func (o *OpenAICompat) ListAccounts() []map[string]any {
	return []map[string]any{}
}

// SourceMeta 给 /api/sources 统一列表用；永不返回明文 apiKey。
func (o *OpenAICompat) SourceMeta() (kind, label, vendor, baseurlHost, keyMask string, hasKey bool, enabled bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	kind = "openai_compat"
	label, vendor = o.src.Label, o.src.Vendor
	if u, err := url.Parse(o.src.BaseURL); err == nil {
		baseurlHost = u.Host
	}
	key := o.src.APIKey
	hasKey = key != ""
	if hasKey {
		if len(key) > 8 {
			keyMask = key[:4] + "***" + key[len(key)-4:]
		} else {
			keyMask = "***"
		}
	}
	enabled = o.src.IsEnabled()
	return
}

// SourceVendor 给 /v1/models 的 vendor 字段使用。
func (o *OpenAICompat) SourceVendor() string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.src.Vendor
}

// SourceKind 供 /v1/models 与 /api/sources 识别来源类别（不靠 id 前缀猜测）。
func (o *OpenAICompat) SourceKind() string { return "openai_compat" }

// Settings / UpdateSettings：让 OpenAI 源与本机桥共用 /api/bridges/{id}/settings；永不回显 apiKey。
func (o *OpenAICompat) Settings() map[string]any {
	o.mu.RLock()
	defer o.mu.RUnlock()
	s := o.src
	return map[string]any{
		"kind": "openai_compat", "id": s.ID, "label": s.Label, "vendor": s.Vendor,
		"baseUrl": s.BaseURL, "models": s.Models, "defaultModel": s.DefaultModel,
		"enabled": s.IsEnabled(), "supportsImages": s.SupportsImages,
		"imageModels": s.ImageModels, "capabilities": s.Capabilities,
		"defaultThinkingEfforts": s.DefaultThinkingEfforts,
		"hasApiKey":              s.APIKey != "", "hasKey": s.APIKey != "",
	}
}

func (o *OpenAICompat) UpdateSettings(patch map[string]any) error {
	o.mu.Lock()
	cur := o.src
	if v, ok := patch["label"].(string); ok && strings.TrimSpace(v) != "" {
		cur.Label = strings.TrimSpace(v)
	}
	if v, ok := patch["vendor"].(string); ok && strings.TrimSpace(v) != "" {
		cur.Vendor = strings.TrimSpace(v)
	}
	if v, ok := patch["baseUrl"].(string); ok && strings.TrimSpace(v) != "" {
		u, err := url.Parse(strings.TrimSpace(v))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			o.mu.Unlock()
			return fmt.Errorf("baseUrl 必须是 http(s) 地址")
		}
		cur.BaseURL = strings.TrimRight(strings.TrimSpace(v), "/")
	}
	if v, ok := patch["apiKey"].(string); ok && strings.TrimSpace(v) != "" {
		cur.APIKey = strings.TrimSpace(v)
	}
	if v, ok := patch["enabled"].(bool); ok {
		cur.Enabled = &v
	}
	if v, ok := patch["supportsImages"].(bool); ok {
		cur.SupportsImages = v
	}
	if v, ok := patch["defaultModel"].(string); ok && strings.TrimSpace(v) != "" {
		cur.DefaultModel = strings.TrimSpace(v)
	}
	if stringsToSlice(patch["models"]) != nil {
		cur.Models = stringsToSlice(patch["models"])
	}
	if v, ok := patch["imageModels"].([]any); ok {
		cur.ImageModels = anyToStrings(v)
	}
	if v, has := patch["capabilities"]; has {
		if v == nil {
			cur.Capabilities = nil
		} else if m, ok := v.(map[string]any); ok {
			b, _ := json.Marshal(m)
			var cap OpenAICompatCapabilities
			if json.Unmarshal(b, &cap) == nil {
				cur.Capabilities = &cap
			}
		}
	}
	if v, has := patch["defaultThinkingEfforts"]; has {
		if v == nil {
			cur.DefaultThinkingEfforts = nil
		} else if m, ok := v.(map[string]any); ok {
			out := map[string]string{}
			for k, x := range m {
				if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
					out[strings.TrimSpace(k)] = strings.TrimSpace(s)
				}
			}
			cur.DefaultThinkingEfforts = out
		} else if m, ok := v.(map[string]string); ok {
			cur.DefaultThinkingEfforts = m
		}
	}
	if err := OpenAICompatValidateSource(cur); err != nil {
		o.mu.Unlock()
		return err
	}
	saver := o.OnSettingsChange
	o.mu.Unlock()
	if saver != nil {
		if err := saver(cur); err != nil {
			return err
		}
	}
	o.mu.Lock()
	o.src = cur
	o.models, o.modelsAt = nil, time.Time{}
	o.mu.Unlock()
	return nil
}

func anyToStrings(v []any) []string {
	out := []string{}
	for _, x := range v {
		if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func stringsToSlice(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		return anyToStrings(t)
	}
	return nil
}

// Stats 让 /api/bridges/{id}/stats 对 OpenAI 源也返回真实信息。
func (o *OpenAICompat) Stats() map[string]any {
	o.mu.RLock()
	defer o.mu.RUnlock()
	host := ""
	if u, err := url.Parse(o.src.BaseURL); err == nil {
		host = u.Host
	}
	return map[string]any{
		"kind": "openai_compat", "baseUrlHost": host,
		"models": len(o.models), "hasApiKey": o.src.APIKey != "",
		"cooldown": len(o.cool) > 0,
	}
}

// Quota：OpenAI 协议源没有统一额度查询接口，如实声明不支持（不编造余额）。
func (o *OpenAICompat) Quota(ctx context.Context) (map[string]any, error) {
	return map[string]any{"supported": false, "message": "OpenAI 协议 API 源没有统一额度查询接口"}, nil
}

// QuotaAccount：openai_compat 无账号池。
func (o *OpenAICompat) QuotaAccount(ctx context.Context, accountID string) (map[string]any, error) {
	return nil, fmt.Errorf("OpenAI 协议 API 源没有账号池")
}

func (o *OpenAICompat) Login(ctx context.Context) (map[string]any, error) {
	return map[string]any{"mode": "config", "message": "OpenAI 协议源由宿主通过 /api/openai-sources 配置"}, nil
}

func (o *OpenAICompat) MediaCapabilities(model string) MediaCapabilities {
	o.mu.RLock()
	meta, hasMeta := o.modelMeta[model]
	src := o.src
	o.mu.RUnlock()
	allowed := false
	if hasMeta && len(meta.InputModalities) > 0 {
		for _, m := range meta.InputModalities {
			if strings.EqualFold(m, "image") {
				allowed = true
				break
			}
		}
	} else {
		allowed = src.SupportsImageModel(model)
	}
	if !allowed {
		return MediaCapabilities{}
	}
	return MediaCapabilities{
		SupportsImages: true, SupportsHistoryImages: true,
		SupportsFiles: true, FileTextFallback: true,
		MaxImages: 20, MaxImageBytes: 8 << 20,
	}
}

func (o *OpenAICompat) authedReq(ctx context.Context, method, path string, body any) (*http.Request, error) {
	o.mu.RLock()
	base, key := o.src.BaseURL, o.src.APIKey
	o.mu.RUnlock()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return req, nil
}

func (o *OpenAICompat) Models(ctx context.Context) ([]Model, error) {
	o.mu.RLock()
	src := o.src
	cached, cachedAt := o.models, o.modelsAt
	o.mu.RUnlock()
	if time.Since(cachedAt) < 5*time.Minute && len(cached) > 0 {
		return append([]Model(nil), cached...), nil
	}
	/* 真实能力来自上游 /models（DeepSeek 等会返回 context_window / input_modalities）；
	   静态 models 只决定"用哪几个模型"，不代替上游声明的能力，更不硬编码窗口大小。 */
	metas, metaErr := FetchOpenAIModelMeta(ctx, src.BaseURL, src.APIKey)
	metaByID := map[string]OpenAICompatModelMeta{}
	for _, m := range metas {
		metaByID[m.ID] = m
	}
	var names []string
	if len(src.Models) > 0 {
		names = append([]string(nil), src.Models...)
	} else if metaErr == nil {
		for _, m := range metas {
			if id := strings.TrimSpace(m.ID); id != "" {
				names = append(names, id)
			}
		}
	} else {
		req, err := o.authedReq(ctx, http.MethodGet, "/models", nil)
		if err != nil {
			return nil, err
		}
		resp, err := o.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("OpenAI 源目录请求失败：%w", err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("OpenAI 源目录 HTTP %d：%s", resp.StatusCode, truncate(redactKey(string(raw), src.APIKey), 160))
		}
		var doc struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return nil, fmt.Errorf("OpenAI 源目录不是合法 JSON")
		}
		for _, m := range doc.Data {
			if id := strings.TrimSpace(m.ID); id != "" {
				names = append(names, id)
			}
		}
	}
	seen := map[string]bool{}
	newMeta := map[string]OpenAICompatModelMeta{}
	out := make([]Model, 0, len(names))
	for _, raw := range names {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		meta, hasMeta := metaByID[raw]
		if hasMeta {
			newMeta[raw] = meta
		}
		var modalities []string
		if hasMeta && len(meta.InputModalities) > 0 {
			modalities = append([]string(nil), meta.InputModalities...)
		} else {
			caps := o.MediaCapabilities(raw)
			if caps.SupportsImages {
				modalities = []string{"text", "image"}
			}
		}
		label := raw
		if hasMeta && meta.Name != "" {
			label = meta.Name
		}
		ctxWin := capWindowOf(src)
		if hasMeta && meta.ContextWindow > 0 {
			ctxWin = meta.ContextWindow
		}
		capSrc := "unknown"
		if hasMeta && meta.CapabilitySource != "" {
			capSrc = meta.CapabilitySource
		} else if !hasMeta && (src.SupportsImages || (src.Capabilities != nil && len(src.Capabilities.InputModalities) > 0)) {
			capSrc = "manual"
		}
		out = append(out, Model{
			ID: src.ID + "/" + raw, Raw: raw, Bridge: src.ID,
			Label: label, InputModalities: modalities,
			ContextWindow:        ctxWin,
			ContextBudget:        capBudgetOf(src),
			ContextBudgetOptions: capBudgetOptionsOf(src),
			CapabilitySource:     capSrc,
			ReasoningLevels:      meta.ReasoningLevels,
		})
		if hasMeta && len(meta.ReasoningLevels) > 0 {
			out[len(out)-1].Reasoning = &ModelReasoning{
				SupportedEfforts: meta.ReasoningLevels,
				DefaultEffort:    meta.DefaultReasoningEffort,
			}
		}
	}
	o.mu.Lock()
	o.models, o.modelsAt = out, time.Now()
	if len(newMeta) > 0 {
		o.modelMeta = newMeta
	}
	o.mu.Unlock()
	return append([]Model(nil), out...), nil
}

// FetchOpenAIModelMeta 见 openai_compat_meta.go：通用解析任意 OpenAI 兼容上游的 /models。

func capWindowOf(s OpenAICompatSource) int {
	if s.Capabilities == nil {
		return 0
	}
	return s.Capabilities.ContextWindow
}
func capBudgetOf(s OpenAICompatSource) int {
	if s.Capabilities == nil {
		return 0
	}
	return s.Capabilities.ContextBudget
}
func capBudgetOptionsOf(s OpenAICompatSource) []int {
	if s.Capabilities == nil {
		return nil
	}
	return s.Capabilities.ContextBudgetOptions
}

func openaiErrMessage(raw []byte) string {
	var j map[string]any
	if json.Unmarshal(raw, &j) != nil {
		return string(raw)
	}
	if e, ok := j["error"].(map[string]any); ok {
		if s, ok := e["message"].(string); ok && s != "" {
			return s
		}
	}
	if s, ok := j["message"].(string); ok {
		return s
	}
	return string(raw)
}

func openaiWantsCompletionTokens(status int, raw []byte) bool {
	if status != 400 {
		return false
	}
	m := openaiErrMessage(raw)
	return strings.Contains(strings.ToLower(m), "max_tokens") && strings.Contains(m, "max_completion_tokens")
}

func openaiRejectsTemperature(status int, raw []byte) bool {
	if status != 400 {
		return false
	}
	m := strings.ToLower(openaiErrMessage(raw))
	return strings.Contains(m, "temperature") && (strings.Contains(m, "unsupported") || strings.Contains(m, "does not support") || strings.Contains(m, "only the default"))
}

// Chat 转发 OpenAI 协议对话，并兼容不同网关的参数差异：
// 默认发 max_tokens；只有上游 400 明确提示改用 max_completion_tokens 时才换字段重发一次，
// 并按 baseUrl|model 记住结果（避免每次都撞 400，也不破坏 DeepSeek/Kimi/Ollama 等旧网关）。
// 同样兼容拒绝 temperature 的新模型（去掉后重发一次）。
func (o *OpenAICompat) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	o.mu.RLock()
	src := o.src
	fieldKey := src.BaseURL + "|" + req.Model
	field := o.tokenFields[fieldKey]
	o.mu.RUnlock()
	if field == "" {
		field = "max_tokens"
	}
	body := map[string]any{
		"model": req.Model, "messages": req.Messages, "stream": false,
	}
	hasMax := req.MaxTokens != nil
	hasTemp := req.Temperature != nil
	if hasTemp {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if hasMax {
		body[field] = *req.MaxTokens
	}
	if len(req.Tools) > 0 {
		body["tools"] = req.Tools
	}
	if req.ToolChoice != nil {
		body["tool_choice"] = req.ToolChoice
	}
	if req.ReasoningEffort != "" {
		body["reasoning_effort"] = req.ReasoningEffort
	} else if len(src.DefaultThinkingEfforts) > 0 {
		effort := src.DefaultThinkingEfforts[req.Model]
		if effort == "" {
			effort = src.DefaultThinkingEfforts["*"]
		}
		if effort != "" {
			body["reasoning_effort"] = effort
		}
	}
	sendOnce := func() (int, []byte, http.Header, error) {
		httpReq, err := o.authedReq(ctx, http.MethodPost, "/chat/completions", body)
		if err != nil {
			return 0, nil, nil, err
		}
		resp, err := o.client.Do(httpReq)
		if err != nil {
			return 0, nil, nil, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		return resp.StatusCode, raw, resp.Header, nil
	}
	status, raw, header, err := sendOnce()
	if err != nil {
		o.noteCooldown(src.ID, 60*time.Second, "HTTP_502", "retry-after-or-local")
		return nil, fmt.Errorf("OpenAI 源对话请求失败：%w", err)
	}
	if status >= 400 && hasMax && field == "max_tokens" && openaiWantsCompletionTokens(status, raw) {
		field = "max_completion_tokens"
		o.mu.Lock()
		o.tokenFields[fieldKey] = field
		o.mu.Unlock()
		delete(body, "max_tokens")
		body[field] = *req.MaxTokens
		status, raw, header, err = sendOnce()
		if err != nil {
			o.noteCooldown(src.ID, 60*time.Second, "HTTP_502", "retry-after-or-local")
			return nil, fmt.Errorf("OpenAI 源对话请求失败：%w", err)
		}
	}
	if status >= 400 && hasTemp && openaiRejectsTemperature(status, raw) {
		hasTemp = false
		delete(body, "temperature")
		status, raw, header, err = sendOnce()
		if err != nil {
			o.noteCooldown(src.ID, 60*time.Second, "HTTP_502", "retry-after-or-local")
			return nil, fmt.Errorf("OpenAI 源对话请求失败：%w", err)
		}
	}
	if status >= 400 {
		msg := truncate(redactKey(strings.TrimSpace(openaiErrMessage(raw)), src.APIKey), 300)
		code := fmt.Sprintf("HTTP_%d", status)
		var j map[string]any
		if json.Unmarshal(raw, &j) == nil {
			if e, ok := j["error"].(map[string]any); ok {
				if c, ok := e["code"].(string); ok && c != "" {
					code = c
				}
			}
		}
		var dur time.Duration
		source := "local-backoff"
		switch {
		case status == 429:
			dur = 60 * time.Second
			if ms := retryAfterMsFromHeader(header); ms > 0 {
				dur = time.Duration(ms) * time.Millisecond
				source = "retry-after"
			}
		case status == 402:
			dur = 30 * time.Minute
		case status == 401 || status == 403:
			dur = 30 * time.Minute
		case status >= 500:
			dur = time.Minute
			source = "retry-after-or-local"
		}
		if dur > 0 {
			o.noteCooldown(src.ID, dur, code, source)
		}
		return nil, fmt.Errorf("OpenAI 源 HTTP %d（%s）：%s", status, code, msg)
	}
	o.clearCooldown(src.ID)
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil && obj != nil {
		if mb, err := json.Marshal(req.Model); err == nil {
			obj["model"] = mb
			if b, err := json.Marshal(obj); err == nil {
				return b, nil
			}
		}
	}
	return raw, nil
}

func redactKey(s, key string) string {
	if key == "" || len(key) < 6 {
		return s
	}
	return strings.ReplaceAll(s, key, "***")
}

func (o *OpenAICompat) noteCooldown(id string, d time.Duration, code, source string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cool == nil {
		o.cool = map[string]openaiCompatCool{}
	}
	o.cool[id] = openaiCompatCool{until: time.Now().Add(d), code: code, source: source}
}

func (o *OpenAICompat) clearCooldown(id string) {
	o.mu.Lock()
	delete(o.cool, id)
	o.mu.Unlock()
}

func (o *OpenAICompat) Cooldowns() map[string]CooldownState {
	o.mu.RLock()
	defer o.mu.RUnlock()
	out := make(map[string]CooldownState, len(o.cool))
	for id, c := range o.cool {
		if st := cooldownFromUntil(c.until, c.code, c.source); st.Active {
			out[id] = st
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
