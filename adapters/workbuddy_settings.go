package adapters

// WorkBuddy 设置：对齐 DSH workbuddy 插件的全部用户可选字段（只含真实影响调用的）：
//   - contextBudgets 是 modelId(不带桥前缀) → budget(tokens) 的 map；
//   - enabledModelIds：启用的模型；imageModelIds：生图模型；offModelIds：允许关思考的模型；
//   - defaultThinkingEfforts：modelId → 默认思考档位（minimal/low/medium/high/xhigh/max）。
//
// 语义（照 DSH 的 effectiveContextBudget / applyContextBudgets）：
//   - contextBudgets 是 modelId(不带桥前缀) → budget(tokens) 的 map；
//   - 用户选的预算只能 ≤ 原生 contextWindow（超过按原生算，不放大）；
//   - 删掉某个 key = 跟随原生窗口。
//
// 这是设置接口，不是 UI：接入方读写 contextBudgets 自己决定给用户什么选项。
// 存储位置是 hub 的 --data 目录（0600），不依赖 DSH 宿主设置服务。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type workbuddyBridgeSettings struct {
	ContextBudgets         map[string]int    `json:"contextBudgets,omitempty"`
	EnabledModelIDs        []string          `json:"enabledModelIds,omitempty"`
	ImageModelIDs          []string          `json:"imageModelIds,omitempty"`
	OffModelIDs            []string          `json:"offModelIds,omitempty"`
	DefaultThinkingEfforts map[string]string `json:"defaultThinkingEfforts,omitempty"`
}

func (w *WorkBuddy) settingsFilePath() string {
	return filepath.Join(w.dataDir, "workbuddy-settings.json")
}

func (w *WorkBuddy) loadSettingsLocked() {
	if w.settingsLoaded {
		return
	}
	w.settingsLoaded = true
	raw, err := os.ReadFile(w.settingsFilePath())
	if err != nil {
		return
	}
	// imageModelIds 的「未保存」与「显式保存空数组」语义不同：前者用文档默认预选，
	// 后者表示用户关闭了全部识图（照 DSH workbuddy：最终开关以保存列表为准）。
	var presence struct {
		ImageModelIDs json.RawMessage `json:"imageModelIds"`
	}
	if json.Unmarshal(raw, &presence) == nil && len(presence.ImageModelIDs) > 0 && string(presence.ImageModelIDs) != "null" {
		w.imageModelIDsSet = true
	}
	var s workbuddyBridgeSettings
	if json.Unmarshal(raw, &s) == nil {
		w.settings = s
	}
}

func (w *WorkBuddy) saveSettingsLocked() error {
	raw, err := json.MarshalIndent(w.settings, "", "  ")
	if err != nil {
		return err
	}
	path := w.settingsFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// Settings 实现 adapters.SettingsProvider。
func (w *WorkBuddy) Settings() map[string]any {
	w.settingsMu.Lock()
	w.loadSettingsLocked()
	budgets := make(map[string]int, len(w.settings.ContextBudgets))
	for k, v := range w.settings.ContextBudgets {
		budgets[k] = v
	}
	efforts := make(map[string]string, len(w.settings.DefaultThinkingEfforts))
	for k, v := range w.settings.DefaultThinkingEfforts {
		efforts[k] = v
	}
	enabled := append([]string(nil), w.settings.EnabledModelIDs...)
	if enabled == nil {
		enabled = []string{}
	}
	images := append([]string(nil), w.settings.ImageModelIDs...)
	if images == nil {
		images = []string{}
	}
	off := append([]string(nil), w.settings.OffModelIDs...)
	if off == nil {
		off = []string{}
	}
	w.settingsMu.Unlock()
	return map[string]any{
		"contextBudgets":         budgets,
		"enabledModelIds":        enabled,
		"imageModelIds":          images,
		"offModelIds":            off,
		"defaultThinkingEfforts": efforts,
	}
}

// UpdateSettings 实现 adapters.SettingsProvider；只接受白名单字段。
func (w *WorkBuddy) UpdateSettings(patch map[string]any) error {
	w.settingsMu.Lock()
	defer w.settingsMu.Unlock()
	w.loadSettingsLocked()
	for k, v := range patch {
		switch k {
		case "contextBudgets":
			budgets, err := parseContextBudgets(v)
			if err != nil {
				return fmt.Errorf("contextBudgets %w", err)
			}
			w.settings.ContextBudgets = budgets
		case "enabledModelIds":
			ids, err := parseStringListSetting(v)
			if err != nil {
				return fmt.Errorf("enabledModelIds %w", err)
			}
			w.settings.EnabledModelIDs = ids
		case "imageModelIds":
			ids, err := parseStringListSetting(v)
			if err != nil {
				return fmt.Errorf("imageModelIds %w", err)
			}
			w.settings.ImageModelIDs = ids
			w.imageModelIDsSet = true
		case "offModelIds":
			ids, err := parseStringListSetting(v)
			if err != nil {
				return fmt.Errorf("offModelIds %w", err)
			}
			w.settings.OffModelIDs = ids
		case "defaultThinkingEfforts":
			efforts, err := parseThinkingEfforts(v)
			if err != nil {
				return fmt.Errorf("defaultThinkingEfforts %w", err)
			}
			w.settings.DefaultThinkingEfforts = efforts
		default:
			return fmt.Errorf("未知设置项：%s", k)
		}
	}
	return w.saveSettingsLocked()
}

// parseThinkingEfforts 解析 modelId → effort；只认 DSH 的 6 档；空串=删掉 key（跟随上游默认）。
func parseThinkingEfforts(v any) (map[string]string, error) {
	valid := map[string]bool{"minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	out := map[string]string{}
	switch t := v.(type) {
	case nil:
		return out, nil
	case map[string]any:
		for k, val := range t {
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("模型 %s 的档位必须是字符串", k)
			}
			s = strings.ToLower(strings.TrimSpace(s))
			if s == "" {
				continue
			}
			if !valid[s] {
				return nil, fmt.Errorf("模型 %s 的档位 %q 非法", k, s)
			}
			out[strings.TrimSpace(k)] = s
		}
	case map[string]string:
		for k, s := range t {
			s = strings.ToLower(strings.TrimSpace(s))
			if s == "" {
				continue
			}
			if !valid[s] {
				return nil, fmt.Errorf("模型 %s 的档位 %q 非法", k, s)
			}
			out[strings.TrimSpace(k)] = s
		}
	default:
		return nil, fmt.Errorf("必须是 modelId→effort 的对象")
	}
	return out, nil
}

// parseContextBudgets 解析 modelId → budget；budget<=0 表示删掉该 key（跟随原生）。
func parseContextBudgets(v any) (map[string]int, error) {
	out := map[string]int{}
	switch t := v.(type) {
	case nil:
		return out, nil
	case map[string]any:
		for k, val := range t {
			n, ok := numberValue(val)
			if !ok || n < 0 {
				return nil, fmt.Errorf("模型 %s 的预算必须是非负数字", k)
			}
			if n > 0 {
				out[strings.TrimSpace(k)] = int(n)
			}
		}
	case map[string]int:
		for k, n := range t {
			if n > 0 {
				out[strings.TrimSpace(k)] = n
			}
		}
	default:
		return nil, fmt.Errorf("必须是 modelId→budget 的对象")
	}
	return out, nil
}

// effectiveContextBudget 照 DSH：saved 缺省=原生；saved 超过原生按原生（只缩不放）。
func effectiveContextBudget(native int, saved int) int {
	if native <= 0 {
		return saved
	}
	if saved <= 0 {
		return native
	}
	if saved > native {
		return native
	}
	return saved
}

// contextBudgetFor 返回某模型用户选的预算（model id 不带桥前缀）；0=未设置。
func (w *WorkBuddy) contextBudgetFor(rawID string) int {
	w.settingsMu.Lock()
	w.loadSettingsLocked()
	b := w.settings.ContextBudgets[rawID]
	w.settingsMu.Unlock()
	return b
}

// defaultThinkingEffortFor 返回某模型用户选的默认思考档位；""=未设置（跟随上游）。
func (w *WorkBuddy) defaultThinkingEffortFor(rawID string) string {
	w.settingsMu.Lock()
	w.loadSettingsLocked()
	e := w.settings.DefaultThinkingEfforts[rawID]
	w.settingsMu.Unlock()
	return e
}

// enabledModelIDSet 返回启用模型集合；nil=未设置（全部启用）。
func (w *WorkBuddy) enabledModelIDSet() map[string]bool {
	w.settingsMu.Lock()
	w.loadSettingsLocked()
	ids := append([]string(nil), w.settings.EnabledModelIDs...)
	w.settingsMu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	set := make(map[string]bool, len(ids)*2)
	for _, id := range ids {
		set[id] = true
		set["workbuddy/"+id] = true
	}
	return set
}

// offModelAllowed 返回用户是否允许某模型关闭思考（DSH offModelIds + 拒绝名单）。
func (w *WorkBuddy) offModelAllowed(rawID string) bool {
	// 拒绝名单：这些模型即使勾选也允许不了（照 DSH REFUSES_OFF_MODEL_IDS）。
	if wbRefusesOff(rawID) {
		return false
	}
	w.settingsMu.Lock()
	w.loadSettingsLocked()
	off := append([]string(nil), w.settings.OffModelIDs...)
	w.settingsMu.Unlock()
	for _, id := range off {
		if id == rawID {
			return true
		}
	}
	return false
}

// wbRefusesOff 照 DSH REFUSES_OFF_MODEL_IDS：这些模型实测拒绝 reasoning_effort:"off"。
func wbRefusesOff(id string) bool {
	switch id {
	case "deepseek-v4.1-flash", "deepseek-v4.1-flash-sg", "deepseek-v4-pro",
		"primary-model", "gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra",
		"gpt-5.6-luna", "gemini-3.5-flash":
		return true
	}
	return false
}
