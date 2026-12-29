package adapters

// 通用 OpenAI 兼容源的模型能力发现（对所有 OpenAI 源生效，不是某一家厂商特判）。
// 能力来源优先级：上游 /models 显式声明 > 已知公开模型家族的识图表（仅识图，不猜窗口）> 未知（保留手动开启）。
// 绝不硬编码/瞎编 context_window；窗口只取上游返回的数字，取不到就是 0（UI 显示「未知」）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type OpenAICompatModelMeta struct {
	ID               string   `json:"id"`
	Name             string   `json:"name,omitempty"`
	ContextWindow    int      `json:"contextWindow,omitempty"`
	MaxOutputTokens  int      `json:"maxOutputTokens,omitempty"`
	InputModalities  []string `json:"inputModalities,omitempty"`
	OutputModalities []string `json:"outputModalities,omitempty"`
	// ReasoningLevels / DefaultReasoningEffort 来自上游 effort.supported_levels 等声明；没有就为空。
	ReasoningLevels        []string `json:"reasoningLevels,omitempty"`
	DefaultReasoningEffort string   `json:"defaultReasoningEffort,omitempty"`
	// CapabilitySource: "upstream"=上游 /models 声明；"catalog"=公开模型家族识图表；"unknown"=上游未声明
	CapabilitySource string `json:"capabilitySource,omitempty"`
}

func metaInt(m map[string]json.RawMessage, keys ...string) int {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var v json.Number
		if err := json.Unmarshal(raw, &v); err == nil {
			if n, err := v.Int64(); err == nil && n > 0 && n < 1<<40 {
				return int(n)
			}
		}
	}
	return 0
}

func metaString(m map[string]json.RawMessage, keys ...string) string {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func metaBool(m map[string]json.RawMessage, keys ...string) bool {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var b bool
		if json.Unmarshal(raw, &b) == nil && b {
			return true
		}
	}
	return false
}

func metaStrings(m map[string]json.RawMessage, keys ...string) []string {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var arr []string
		if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
			return arr
		}
	}
	return nil
}

func metaMap(m map[string]json.RawMessage, keys ...string) map[string]json.RawMessage {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || len(raw) == 0 {
			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(raw, &sub) == nil && sub != nil {
			return sub
		}
	}
	return nil
}

func parseModelEntry(id string, m map[string]json.RawMessage) OpenAICompatModelMeta {
	name := metaString(m, "name", "display_name", "displayName", "title")
	cw := metaInt(m, "contextWindow", "context_window", "context_length", "max_input_tokens", "max_model_len")
	if cw == 0 {
		if lim := metaMap(m, "limit", "limits"); lim != nil {
			cw = metaInt(lim, "context", "contextWindow", "context_window", "input")
		}
	}
	out := metaInt(m, "maxOutputTokens", "max_output_tokens", "maxTokens", "max_tokens")
	if out == 0 {
		if lim := metaMap(m, "limit", "limits"); lim != nil {
			out = metaInt(lim, "output", "maxOutputTokens")
		}
		if out == 0 {
			if tp := metaMap(m, "top_provider"); tp != nil {
				out = metaInt(tp, "max_completion_tokens")
			}
		}
	}
	modal := metaStrings(m, "input_modalities", "inputModalities", "modalities", "supported_input_modalities")
	if len(modal) == 0 {
		for _, k := range []string{"capabilities", "media", "input"} {
			if sub := metaMap(m, k); sub != nil {
				modal = metaStrings(sub, "input_modalities", "inputModalities", "modalities")
				if len(modal) > 0 {
					break
				}
			}
		}
	}
	source := "unknown"
	if len(modal) > 0 {
		source = "upstream"
	} else if metaBool(m, "supports_vision", "supportsVision", "vision", "image_input", "supports_images", "supportsImages") ||
		hasVisionCapabilityFlag(m) {
		modal = []string{"text", "image"}
		source = "upstream"
	}
	var outputModal []string
	if sub := metaMap(m, "capabilities", "media"); sub != nil {
		outputModal = metaStrings(sub, "output_modalities", "outputModalities")
	}
	if len(outputModal) == 0 {
		outputModal = metaStrings(m, "output_modalities", "outputModalities")
	}
	var effortLevels []string
	defaultEffort := ""
	for _, k := range []string{"effort", "reasoning_effort", "reasoning"} {
		if sub := metaMap(m, k); sub != nil {
			effortLevels = metaStrings(sub, "supported_levels", "supportedLevels", "levels", "supported_efforts")
			defaultEffort = metaString(sub, "default_level", "defaultLevel", "default")
			if len(effortLevels) > 0 || defaultEffort != "" {
				break
			}
		}
	}
	if len(effortLevels) == 0 {
		effortLevels = metaStrings(m, "reasoning_levels", "reasoningLevels", "supported_efforts")
	}
	return OpenAICompatModelMeta{
		ID: id, Name: name, ContextWindow: cw, MaxOutputTokens: out,
		InputModalities: modal, OutputModalities: outputModal, CapabilitySource: source,
		ReasoningLevels: effortLevels, DefaultReasoningEffort: defaultEffort,
	}
}

func hasVisionCapabilityFlag(m map[string]json.RawMessage) bool {
	if sub := metaMap(m, "capabilities", "media", "features"); sub != nil {
		if metaBool(sub, "vision", "image", "image_input", "supports_vision", "supportsVision", "supports_images") {
			return true
		}
	}
	return false
}

// knownVisionModel 只对公开文档明确支持图片输入的模型家族给出识图能力（不猜上下文窗口）。
// 仅在上游 /models 没有声明 modalities 时兜底；上游一旦声明，一律以上游为准。
func knownVisionModel(id string) bool {
	s := strings.ToLower(id)
	patterns := []string{
		"gpt-4o", "gpt-4.1", "gpt-4-turbo", "gpt-5", "gpt-5.1", "gpt-5.2",
		"claude-3", "claude-sonnet", "claude-opus", "claude-haiku",
		"gemini-", "qwen-vl", "qwen2-vl", "qwen2.5-vl", "qwen3-vl", "qvq-",
		"doubao-vision", "doubao-1.5-vision", "doubao-1.6-vision", "doubao-seed",
		"glm-4v", "glm-4.1v", "glm-4.5v", "step-1v", "internvl", "llava", "pixtral",
		"deepseek-vl", "deepseek-v4.1-flash", "deepseek-flash",
	}
	for _, p := range patterns {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// FetchOpenAIModelMeta 按通用 OpenAI /models 协议拉真实清单与能力；兼容 data 数组与 models 映射两种格式。
// BaseURL+Key 只用于请求，绝不回显；上游没给窗口就留 0（不猜）。
func FetchOpenAIModelMeta(ctx context.Context, base, key string) ([]OpenAICompatModelMeta, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, fmt.Errorf("baseUrl 不能为空")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	cl := &http.Client{Timeout: 20 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("上游 /models HTTP %d：%s", resp.StatusCode, truncate(redactKey(string(raw), key), 160))
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("上游 /models 不是合法 JSON")
	}
	type row struct {
		id string
		m  map[string]json.RawMessage
	}
	var rows []row
	if dataRaw, ok := doc["data"]; ok {
		var arr []json.RawMessage
		if json.Unmarshal(dataRaw, &arr) != nil {
			return nil, fmt.Errorf("上游 /models data 不是数组")
		}
		for _, r := range arr {
			var m map[string]json.RawMessage
			if json.Unmarshal(r, &m) != nil || m == nil {
				continue
			}
			id := strings.TrimSpace(metaString(m, "id", "name"))
			if id != "" {
				rows = append(rows, row{id: id, m: m})
			}
		}
	} else if modelsRaw, ok := doc["models"]; ok {
		var mp map[string]json.RawMessage
		if json.Unmarshal(modelsRaw, &mp) != nil || mp == nil {
			return nil, fmt.Errorf("上游 /models models 不是对象")
		}
		for key, r := range mp {
			var m map[string]json.RawMessage
			if json.Unmarshal(r, &m) != nil || m == nil {
				continue // 跳过非模型元数据
			}
			id := strings.TrimSpace(key)
			if id == "" {
				id = strings.TrimSpace(metaString(m, "id"))
			}
			if id != "" {
				rows = append(rows, row{id: id, m: m})
			}
		}
	} else {
		return nil, fmt.Errorf("上游 /models 既没有 data 数组也没有 models 映射")
	}
	out := make([]OpenAICompatModelMeta, 0, len(rows))
	seen := map[string]bool{}
	for _, r := range rows {
		if seen[r.id] {
			continue
		}
		seen[r.id] = true
		info := parseModelEntry(r.id, r.m)
		if info.CapabilitySource == "unknown" && len(info.InputModalities) == 0 && knownVisionModel(r.id) {
			info.InputModalities = []string{"text", "image"}
			info.CapabilitySource = "catalog"
		}
		out = append(out, info)
	}
	return out, nil
}
