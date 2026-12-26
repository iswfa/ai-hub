package adapters

// Trae 设置：对齐 DSH trae 插件的「模型管理」（只含影响调用的字段）：
//   - enabledModelIds：启用的模型（空=全部）；imageModelIds：允许识图的模型（未保存用上游 multimodal 默认）。
// 存储位置是 hub 的 --data 目录（0600），不依赖 DSH 宿主设置服务。
// 设置接口同时让宿主（WaLingo 等）的模型配置弹窗能勾选/保存模型。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type traeBridgeSettings struct {
	EnabledModelIDs []string       `json:"enabledModelIds,omitempty"`
	ImageModelIDs   []string       `json:"imageModelIds,omitempty"`
	ContextBudgets  map[string]int `json:"contextBudgets,omitempty"`
}

func (t *Trae) settingsFilePath() string {
	return filepath.Join(t.dataDir, "trae-settings.json")
}

func (t *Trae) loadSettingsLocked() {
	if t.settingsLoaded {
		return
	}
	t.settingsLoaded = true
	raw, err := os.ReadFile(t.settingsFilePath())
	if err != nil {
		return
	}
	// imageModelIds 的「未保存」与「显式保存空数组」语义不同：前者用上游 multimodal 默认，
	// 后者表示用户关闭了全部识图。
	var presence struct {
		ImageModelIDs json.RawMessage `json:"imageModelIds"`
	}
	if json.Unmarshal(raw, &presence) == nil && len(presence.ImageModelIDs) > 0 && string(presence.ImageModelIDs) != "null" {
		t.imageModelIDsSet = true
	}
	var s traeBridgeSettings
	if json.Unmarshal(raw, &s) == nil {
		t.settings = s
	}
}

func (t *Trae) saveSettingsLocked() error {
	raw, err := json.MarshalIndent(t.settings, "", "  ")
	if err != nil {
		return err
	}
	path := t.settingsFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// Settings 实现 adapters.SettingsProvider。
func (t *Trae) Settings() map[string]any {
	t.settingsMu.Lock()
	t.loadSettingsLocked()
	enabled := append([]string(nil), t.settings.EnabledModelIDs...)
	if enabled == nil {
		enabled = []string{}
	}
	images := append([]string(nil), t.settings.ImageModelIDs...)
	if images == nil {
		images = []string{}
	}
	budgets := make(map[string]int, len(t.settings.ContextBudgets))
	for k, v := range t.settings.ContextBudgets {
		budgets[k] = v
	}
	t.settingsMu.Unlock()
	return map[string]any{
		"enabledModelIds": enabled,
		"imageModelIds":   images,
		"contextBudgets":  budgets,
	}
}

// UpdateSettings 实现 adapters.SettingsProvider；只接受白名单字段。
func (t *Trae) UpdateSettings(patch map[string]any) error {
	t.settingsMu.Lock()
	defer t.settingsMu.Unlock()
	t.loadSettingsLocked()
	for k, v := range patch {
		switch k {
		case "enabledModelIds":
			ids, err := parseStringListSetting(v)
			if err != nil {
				return fmt.Errorf("enabledModelIds %w", err)
			}
			t.settings.EnabledModelIDs = ids
		case "imageModelIds":
			ids, err := parseStringListSetting(v)
			if err != nil {
				return fmt.Errorf("imageModelIds %w", err)
			}
			t.settings.ImageModelIDs = ids
			t.imageModelIDsSet = true
		case "contextBudgets":
			budgets, err := parseContextBudgets(v)
			if err != nil {
				return fmt.Errorf("contextBudgets %w", err)
			}
			t.settings.ContextBudgets = budgets
		default:
			return fmt.Errorf("未知设置项：%s", k)
		}
	}
	return t.saveSettingsLocked()
}

// contextBudgetFor 返回某模型保存的上下文预算；0=未设置。
func (t *Trae) contextBudgetFor(rawID string) int {
	t.settingsMu.Lock()
	t.loadSettingsLocked()
	b := t.settings.ContextBudgets[rawID]
	t.settingsMu.Unlock()
	return b
}

// enabledModelIDSet 返回启用模型集合；nil=未设置（全部启用）。
func (t *Trae) enabledModelIDSet() map[string]bool {
	t.settingsMu.Lock()
	t.loadSettingsLocked()
	ids := append([]string(nil), t.settings.EnabledModelIDs...)
	t.settingsMu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	set := make(map[string]bool, len(ids)*2)
	for _, id := range ids {
		id = strings.TrimPrefix(id, "trae/")
		set[id] = true
		set["trae/"+id] = true
	}
	return set
}

// imageAllowed 返回某模型是否允许识图：保存过 imageModelIds 时以保存列表为准，否则用上游 multimodal。
func (t *Trae) imageAllowed(rawID string, upstreamMultimodal bool) bool {
	t.settingsMu.Lock()
	t.loadSettingsLocked()
	set := t.imageModelIDsSet
	ids := append([]string(nil), t.settings.ImageModelIDs...)
	t.settingsMu.Unlock()
	if !set {
		return upstreamMultimodal
	}
	for _, id := range ids {
		if id == rawID || id == "trae/"+rawID {
			return true
		}
	}
	return false
}
